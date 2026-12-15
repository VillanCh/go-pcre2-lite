// Package pcre2lite implements the byte API shared by both PCRE2 backends.
package pcre2lite

import (
	"bytes"
	"unsafe"
)

// Regexp is a compiled pattern. It is safe for concurrent use by multiple
// goroutines. Call Close to release backend resources. Native
// expressions also have a finalizer.
type Regexp struct {
	backend
	pattern    string
	utf        bool
	groupCount int // number of groups including group 0

	// Small name tables need neither a hash table nor a reverse map.
	smallNumbers   [4]uint16
	nameToNumber   map[string]int
	duplicateNames map[string][]int
	numberToName   map[int]string
	orderedNames   []string
}

// CalloutBlock is the mutable zero-width match state exposed by an explicit
// PCRE2 callout. Subject and capture offsets are valid only until the callback
// returns. Returning zero continues matching; a positive value rejects the
// current path and lets PCRE2 backtrack.
type CalloutBlock struct {
	Number          int
	CaptureTop      int
	CurrentPosition int
	Subject         []byte
	offsets         []nativeSize
}

// Capture returns the current byte span for group number. The boolean is false
// when the group is unset or outside the compiled pattern's capture range.
func (b *CalloutBlock) Capture(number int) (Span, bool) {
	if number < 0 || number >= len(b.offsets)/2 {
		return Span{}, false
	}
	start, end := b.offsets[2*number], b.offsets[2*number+1]
	if start == cUnset || end == cUnset {
		return Span{Start: SpanUnset, End: SpanUnset}, false
	}
	return Span{Start: int(start), End: int(end)}, true
}

// SetCapture stages a capture update for a successful compatibility callback. Use
// SpanUnset for both offsets to mark a group as non-participating.
func (b *CalloutBlock) SetCapture(number, start, end int) bool {
	if number <= 0 || number >= len(b.offsets)/2 {
		return false
	}
	if start == SpanUnset && end == SpanUnset {
		b.offsets[2*number], b.offsets[2*number+1] = cUnset, cUnset
		return true
	}
	if start < 0 || end < start || end > len(b.Subject) {
		return false
	}
	b.offsets[2*number], b.offsets[2*number+1] = nativeSize(start), nativeSize(end)
	return true
}

// CalloutFunc handles an explicit (?C<number>) item in a pattern.
type CalloutFunc func(*CalloutBlock) int

func (r *Regexp) readNames(table []byte, width, nc int) {
	if nc > len(r.smallNumbers) {
		r.nameToNumber = make(map[string]int, nc)
		r.numberToName = make(map[int]string, nc)
	}
	r.orderedNames = make([]string, 0, nc)
	for i := 0; i < nc; i++ {
		entry := table[i*width : (i+1)*width]
		num := int(entry[0])<<8 | int(entry[1])
		raw := entry[2:]
		name := string(raw[:bytes.IndexByte(raw, 0)])
		if first, found := r.NamedGroupNumber(name); found {
			if r.duplicateNames == nil {
				r.duplicateNames = make(map[string][]int)
			}
			if len(r.duplicateNames[name]) == 0 {
				r.duplicateNames[name] = []int{first}
			}
			r.duplicateNames[name] = append(r.duplicateNames[name], num)
		} else if r.nameToNumber != nil {
			r.nameToNumber[name] = num
		}
		if r.numberToName != nil {
			r.numberToName[num] = name
		} else {
			r.smallNumbers[i] = uint16(num)
		}
		r.orderedNames = append(r.orderedNames, name)
	}
}

// MustCompile is like Compile but panics on error.
func MustCompile(pattern string, opts CompileOptions) *Regexp {
	re, err := Compile(pattern, opts)
	if err != nil {
		panic(err)
	}
	return re
}

// Match reports whether input contains any match. It performs no allocation in
// the common path (boolean fast path).
func (r *Regexp) Match(input []byte) (bool, error) {
	return r.MatchOpts(input, 0)
}

// MatchOpts is Match with explicit per-call match options (zero allocation).
func (r *Regexp) MatchOpts(input []byte, opts MatchOption) (bool, error) {
	_, rc, err := r.runMatch(input, 0, opts, false, nil)
	if err != nil {
		return false, err
	}
	return rc > 0, nil
}

// MatchString is the string form of Match. It reads the string without a Go slice conversion.
func (r *Regexp) MatchString(input string) (bool, error) {
	return r.Match(stringBytes(input))
}

// Find returns the leftmost match at or after the byte offset start, or nil if
// there is no match.
func (r *Regexp) Find(input []byte, start int) (*Match, error) {
	return r.FindFrom(input, start, 0)
}

// FindInto returns the same byte spans as Find, reusing dst[:0]. Entry
// zero is the whole match. Nonparticipating captures use SpanUnset. On a
// miss or error the result has length zero. The spans do not retain input.
func (r *Regexp) FindInto(dst []Span, input []byte, start int) ([]Span, error) {
	if start > len(input) {
		return dst[:0], nil
	}
	out, rc, err := r.runMatch(input, max(start, 0), 0, true, dst)
	if rc <= 0 {
		return dst[:0], err
	}
	return out, nil
}

// FindFrom is Find with explicit per-call match options.
func (r *Regexp) FindFrom(input []byte, start int, opts MatchOption) (*Match, error) {
	if start < 0 {
		start = 0
	}
	if start > len(input) {
		return nil, nil
	}
	groups, rc, err := r.runMatch(input, start, opts, true, nil)
	if rc <= 0 {
		return nil, err
	}
	return &Match{Input: input, Groups: groups}, nil
}

// FindFromCallout is FindFrom with an explicit-callout handler. It is intended
// for narrowly scoped compatibility layers; ordinary patterns should use Find
// or FindFrom and retain the zero-callback fast path.
func (r *Regexp) FindFromCallout(input []byte, start int, opts MatchOption, callback CalloutFunc) (*Match, error) {
	if callback == nil {
		return r.FindFrom(input, start, opts)
	}
	if start < 0 {
		start = 0
	}
	if start > len(input) {
		return nil, nil
	}
	spans := make([]nativeSpan, r.groupCount)
	rc, err := r.runMatchCallout(input, start, opts, spans, callback)
	if err != nil {
		return nil, err
	}
	if rc == 0 {
		return nil, nil
	}
	return &Match{Input: input, Groups: spansToGo(spans)}, nil
}

const (
	findAllBatch = 256
	batchBytes   = 32 << 10
)

// One complete row is the minimum even if the captures exceed the budget.
func batchSize(length, stride, limit int) int {
	n := min(findAllBatch, max(1, batchBytes/int(unsafe.Sizeof(nativeSpan{}))/stride))
	if length < n {
		n = max(1, length+1)
	}
	if limit > 0 {
		n = min(n, limit)
	}
	return n
}

// Estimate density only after observing a full batch. Bound speculation for
// inputs that start with a dense prefix followed by a long gap.
func growResults[T any](out []T, n, next, length, limit int, more bool) []T {
	if n <= cap(out)-len(out) {
		return out
	}
	needed := len(out) + n
	size := needed
	if more && next > 0 {
		// Once a dense result exceeds the initial cap, grow geometrically
		// up to its projected size. Avoid quadratic growth on sparse tails.
		projected := float64(length) * float64(needed) / float64(next)
		ceiling := max(32768, 2*len(out))
		size = max(needed, len(out)+len(out)/2, int(min(float64(ceiling), projected)))
		if limit > 0 {
			size = min(size, limit)
		}
	}
	grown := make([]T, len(out), size)
	copy(grown, out)
	return grown
}

// FindAll returns successive non-overlapping matches. limit < 0 means all;
// limit == 0 returns nil. On error the successful prefix is returned as well.
// Empty matches advance according to the PCRE2 global matching convention.
func (r *Regexp) FindAll(input []byte, limit int) ([]Match, error) {
	if limit == 0 {
		return nil, nil
	}
	stride := r.groupCount
	batch := batchSize(len(input), stride, limit)
	lease, err := r.beginScan(input, batch*stride)
	if err != nil {
		return nil, err
	}
	defer lease.close()
	buf := lease.buf
	var out []Match
	var opts MatchOption
	start := 0
	for {
		if limit > 0 {
			batch = min(batch, limit-len(out))
		}
		n, more, next, nextOpts, err := lease.read(start, opts, batch, scanGroups)
		if n > 0 {
			if len(out) == 0 && more && limit < 0 {
				if total := lease.atomCount(input); total > 0 {
					out = make([]Match, 0, total)
				}
			}
			out = growResults(out, n, next, len(input), limit, more)
			backing := spansToGo(buf[:n*stride])
			for base := 0; base < len(backing); base += stride {
				out = append(out, Match{Input: input, Groups: backing[base : base+stride : base+stride]})
			}
		}
		if !more || len(out) == limit {
			return out, err
		}
		start, opts = next, nextOpts
	}
}

// Scan modes match p2l_match_all. Both index modes export only group 0.
// The adapter advances one rune after an empty result. The low-level API
// must allow a nonempty result at the same position before advancing.
const (
	scanGroups = iota
	scanCompat
	scanIndices
)

// FindAllIndexInto returns group zero of each FindAll result as a pair
// of byte offsets. It reuses dst[:0], with no references to input. A
// negative limit requests all matches, zero requests none. On error the
// returned slice contains the successful prefix.
func (r *Regexp) FindAllIndexInto(dst [][2]int, input []byte, limit int) ([][2]int, error) {
	out, _, err := r.scanIndices(dst, input, limit, scanIndices, false)
	return out, err
}

// Count returns the number of results FindAll would return, including
// empty matches, without retaining the matches or materializing captures.
// A negative limit counts all matches and zero counts none. On error it
// returns the number of successful matches before the error.
func (r *Regexp) Count(input []byte, limit int) (int, error) {
	_, n, err := r.scanIndices(nil, input, limit, scanIndices, true)
	return n, err
}

// ValidUTFIndices is for the regexp2 adapter after UTF-8 validation. Return
// only group zero, with regexp2's one-rune advance after an empty match.
func ValidUTFIndices(r *Regexp, dst [][2]int, input []byte, limit int) ([][2]int, error) {
	out, _, err := r.scanIndices(dst, input, limit, scanCompat, false)
	return out, err
}

func (r *Regexp) scanIndices(dst [][2]int, input []byte, limit, mode int, countOnly bool) ([][2]int, int, error) {
	out := dst[:0]
	if limit == 0 {
		return out, 0, nil
	}
	batch := batchSize(len(input), 1, limit)
	lease, err := r.beginScan(input, batch)
	if err != nil {
		return out, 0, err
	}
	defer lease.close()
	var opts MatchOption
	if mode == scanCompat {
		opts = MatchNoUTFCheck
	}
	start, total := 0, 0
	for {
		if limit > 0 {
			batch = min(batch, limit-total)
		}
		n, more, next, nextOpts, err := lease.read(start, opts, batch, mode)
		if total == 0 && more && limit < 0 && (countOnly || cap(out) < len(input)) {
			// Only count a known single atom after the first successful
			// batch has validated the entire UTF subject.
			if count := lease.atomCount(input); count > 0 {
				if countOnly {
					return nil, count, nil
				}
				if count > cap(out) {
					out = make([][2]int, 0, count)
				}
			}
		}
		if !countOnly {
			out = growResults(out, n, next, len(input), limit, more)
			for _, span := range lease.buf[:n] {
				out = append(out, [2]int{int(span.start), int(span.end)})
			}
		}
		total += n
		if !more || total == limit {
			return out, total, err
		}
		start, opts = next, nextOpts
	}
}

// Iter is a stateful, batched matcher over a single subject. It pulls matches in
// chunks (one cgo call per chunk) so iterating many small matches avoids a cgo
// round trip per match. An Iter is not safe for concurrent use; create one per
// goroutine. Each chunk decodes into a fresh backing slice, so a *Match returned
// by Next stays valid indefinitely (it does not alias a buffer reused later).
type Iter struct {
	r       *Regexp
	input   []byte
	private []byte // UTF snapshot for refills of a caller-owned byte slice
	mutable bool
	stride  int
	batch   int

	backing []Span // backing for the current chunk only (fresh each fill)
	n       int    // matches decoded in the current chunk
	pos     int    // next match index within the current chunk
	done    bool

	start   int
	opts    MatchOption
	err     error
	pending error
}

// NewIter returns a batched iterator over input starting at byte offset start
// with the given resume options (pass 0 for a fresh scan). The input must
// remain unchanged until the scan ends, including between calls to Next.
func (r *Regexp) NewIter(input []byte, start int, opts MatchOption) *Iter {
	it := NewLimitedIter(r, input, start, opts, -1)
	it.mutable = r.utf && opts&MatchNoUTFCheck == 0
	return it
}

// NewLimitedIter caps the initial scratch buffer for a bounded regexp2 scan.
func NewLimitedIter(r *Regexp, input []byte, start int, opts MatchOption, limit int) *Iter {
	if start < 0 {
		start = 0
	}
	stride := r.groupCount
	return &Iter{
		r:      r,
		input:  input,
		stride: stride,
		batch:  batchSize(len(input)-start, stride, limit),
		start:  start,
		opts:   opts,
	}
}

// Next returns the next match, or nil when the input is exhausted or an error
// occurred (check Err).
func (it *Iter) Next() *Match { return NextWithin(it, -1) }

// NextWithin requests the next result without reading past a known limit.
func NextWithin(it *Iter, limit int) *Match {
	if it.pos >= it.n {
		if it.done {
			it.err = it.pending
			return nil
		}
		it.fill(limit)
		if it.n == 0 {
			it.err = it.pending
			return nil
		}
	}
	base := it.pos * it.stride
	it.pos++
	return &Match{Input: it.input, Groups: it.backing[base : base+it.stride : base+it.stride]}
}

// Err returns the first error encountered during iteration, if any.
func (it *Iter) Err() error { return it.err }

func (it *Iter) fill(limit int) {
	batch := it.batch
	if limit > 0 {
		batch = min(batch, limit)
	}
	// Public byte slices (also exposed via Match.Input) can change between
	// Next calls. Only on the first refill, take a private snapshot and
	// revalidate it. Subsequent batches can trust that snapshot. Immutable
	// regexp2 scans and explicitly prevalidated callers avoid this copy.
	if it.mutable && it.opts&MatchNoUTFCheck != 0 {
		it.private = bytes.Clone(it.input)
		it.opts &^= MatchNoUTFCheck
		it.mutable = false
	}
	subject := it.input
	if it.private != nil {
		subject = it.private
	}
	lease, err := it.r.beginScan(subject, batch*it.stride)
	if err != nil {
		it.n, it.done, it.pending = 0, true, err
		return
	}
	defer lease.close()
	n, more, next, nextOpts, err := lease.read(it.start, it.opts, batch, scanGroups)
	it.pending = err
	it.done = !more
	it.n, it.pos = n, 0
	if n > 0 {
		it.backing = spansToGo(lease.buf[:n*it.stride])
	}
	it.start, it.opts = next, nextOpts
}

// CaptureCount returns the number of groups including group 0 (the whole match).
func (r *Regexp) CaptureCount() int { return r.groupCount }

// SubexpCount returns the number of capturing subpatterns, excluding group 0.
func (r *Regexp) SubexpCount() int { return r.groupCount - 1 }

// String returns the original pattern source.
func (r *Regexp) String() string { return r.pattern }

// UTF reports whether the pattern was compiled in UTF mode.
func (r *Regexp) UTF() bool { return r.utf }

// ParticipatingGroup resolves duplicate names in PCRE2 name-table order.
// Fall back to the first slot when all candidates are unset.
func ParticipatingGroup(r *Regexp, name string, groups []Span, fallback int) int {
	for _, i := range r.duplicateNames[name] {
		if i < len(groups) && !groups[i].IsUnset() {
			return i
		}
	}
	return fallback
}

// NamedGroupNumber returns the first group number for a named group.
func (r *Regexp) NamedGroupNumber(name string) (int, bool) {
	if r.nameToNumber == nil {
		for i, candidate := range r.orderedNames {
			if name == candidate {
				return int(r.smallNumbers[i]), true
			}
		}
		return 0, false
	}
	n, ok := r.nameToNumber[name]
	return n, ok
}

// NumberedGroupName returns the name of a numbered group, if it has one.
func (r *Regexp) NumberedGroupName(num int) (string, bool) {
	if r.numberToName == nil {
		for i := len(r.orderedNames) - 1; i >= 0; i-- {
			if num == int(r.smallNumbers[i]) {
				return r.orderedNames[i], true
			}
		}
		return "", false
	}
	s, ok := r.numberToName[num]
	return s, ok
}

// OrderedNames returns the named groups in PCRE2 name-table order.
func (r *Regexp) OrderedNames() []string {
	return append([]string(nil), r.orderedNames...)
}

func spansToGo(spans []nativeSpan) []Span {
	return copySpans(nil, spans)
}

func copySpans(dst []Span, spans []nativeSpan) []Span {
	if cap(dst) < len(spans) {
		dst = make([]Span, len(spans))
	}
	dst = dst[:len(spans)]
	decodeSpans(spans, dst)
	return dst
}

// decodeSpans converts a chunk of C spans into Go Spans in place (no allocation).
// src and dst must have the same length.
func decodeSpans(src []nativeSpan, dst []Span) {
	for i := range src {
		if src[i].start == cUnset || src[i].end == cUnset {
			dst[i] = Span{SpanUnset, SpanUnset}
			continue
		}
		dst[i] = Span{Start: int(src[i].start), End: int(src[i].end)}
	}
}

// stringBytes returns a read-only []byte view of s without copying. The result
// must never be mutated or retained in a workspace.
func stringBytes(s string) []byte {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// MatchRecords matches independent records in a contiguous buffer. Each end
// is exclusive, relative to data, and at least the previous end. The first
// record starts at zero. Equal ends denote empty records. Bytes beyond the
// last end are ignored. Results reuse dst[:0] and belong to the caller.
// On error the successful prefix is returned, with len(results) identifying
// the failing record. An invalid boundary yields ErrBadOffset.
func (r *Regexp) MatchRecords(dst []bool, data []byte, ends []int) ([]bool, error) {
	out := dst[:0]
	if cap(out) < len(ends) {
		out = make([]bool, 0, len(ends))
	}
	start := 0
	for len(ends) > 0 {
		count := min(1024, len(ends))
		var e error
		out, e = r.runRecords(out, data, ends[:count], start)
		if e != nil {
			return out, e
		}
		start = ends[count-1]
		ends = ends[count:]
	}
	return out, nil
}

// Reuse only bounded scratch. Full match rows are copied before the lease
// ends. A pattern with more captures than the budget uses a temporary row.
func scanBuffer(cache *[]nativeSpan, n int) []nativeSpan {
	if n > batchBytes/int(unsafe.Sizeof(nativeSpan{})) {
		return make([]nativeSpan, n)
	}
	if cap(*cache) < n {
		*cache = make([]nativeSpan, n)
	}
	return (*cache)[:n]
}
