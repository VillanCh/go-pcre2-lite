// Package pcre2lite is the cgo core of go-pcre2-lite. It embeds a trimmed
// PCRE2 8-bit interpreter (JIT permanently disabled) and exposes a small,
// byte-oriented, concurrency-safe Go API over a stable C ABI.
//
// All offsets are UTF-8 byte offsets, never rune indices. A compiled *Regexp
// is safe for concurrent matching; each match borrows its own scratch from an
// internal pool so no per-match state is shared.
package pcre2lite

/*
#cgo CFLAGS: -I${SRCDIR} -DPCRE2_CODE_UNIT_WIDTH=8 -DHAVE_CONFIG_H -DPCRE2_STATIC
#cgo CFLAGS: -std=c99 -O3 -fvisibility=hidden
#include <stdlib.h>
#include "wrapper.h"
*/
import "C"

import (
	"bytes"
	"math/rand/v2"
	"runtime"
	"runtime/cgo"
	"sync"
	"sync/atomic"
	"unsafe"
)

// cUnset mirrors PCRE2_UNSET (SIZE_MAX) used to mark non-participating groups.
var cUnset = ^C.size_t(0)

// Version returns a descriptive version string for the embedded PCRE2 build.
func Version() string {
	return C.GoString(C.p2l_version())
}

// Regexp is a compiled pattern. It is safe for concurrent use by multiple
// goroutines. Call Close to release the underlying C memory; a finalizer acts
// only as a leak safety net.
type Regexp struct {
	mu     sync.RWMutex // serializes Close and protects overflow matches
	closed atomic.Bool

	ptr  *C.p2l_regex
	pool scratchPool

	pattern    string
	utf        bool
	groupCount int // number of groups including group 0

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
	offsets         []C.size_t
}

// Capture returns the current byte span for group number. The boolean is false
// when the group is unset or outside the compiled pattern's capture range.
func (b *CalloutBlock) Capture(number int) (Span, bool) {
	if number < 0 || 2*number+1 >= len(b.offsets) {
		return Span{}, false
	}
	start, end := b.offsets[2*number], b.offsets[2*number+1]
	if start == cUnset || end == cUnset {
		return Span{Start: SpanUnset, End: SpanUnset}, false
	}
	return Span{Start: int(start), End: int(end)}, true
}

// SetCapture replaces a capture span in PCRE2's live backtracking frame. Use
// SpanUnset for both offsets to mark a group as non-participating.
func (b *CalloutBlock) SetCapture(number, start, end int) bool {
	if number <= 0 || 2*number+1 >= len(b.offsets) {
		return false
	}
	if start == SpanUnset && end == SpanUnset {
		b.offsets[2*number], b.offsets[2*number+1] = cUnset, cUnset
		return true
	}
	if start < 0 || end < start || end > len(b.Subject) {
		return false
	}
	b.offsets[2*number], b.offsets[2*number+1] = C.size_t(start), C.size_t(end)
	return true
}

// CalloutFunc handles an explicit (?C<number>) item in a pattern.
type CalloutFunc func(*CalloutBlock) int

//export p2l_go_callout
func p2l_go_callout(handle C.uintptr_t, raw *C.p2l_callout_block) (result C.int) {
	defer func() {
		if recover() != nil {
			result = 1
		}
	}()
	callback := cgo.Handle(handle).Value().(CalloutFunc)
	var subject []byte
	if raw.subject_length > 0 {
		subject = unsafe.Slice((*byte)(unsafe.Pointer(raw.subject)), int(raw.subject_length))
	}
	offsets := unsafe.Slice((*C.size_t)(unsafe.Pointer(raw.offsets)), 2*int(raw.capture_capacity))
	return C.int(callback(&CalloutBlock{
		Number:          int(raw.number),
		CaptureTop:      int(raw.capture_top),
		CurrentPosition: int(raw.current_position),
		Subject:         subject,
		offsets:         offsets,
	}))
}

// Compile compiles pattern with the given options.
func Compile(pattern string, opts CompileOptions) (*Regexp, error) {
	pb := stringBytes(pattern)
	var cerr C.p2l_error
	info := C.p2l_compile_info(bytePtr(pb), C.size_t(len(pb)), opts.cmask(),
		C.uint32_t(opts.MatchLimit), C.uint32_t(opts.DepthLimit), &cerr)
	runtime.KeepAlive(pb)
	ptr := info.regex
	if ptr == nil {
		return nil, &CompileError{
			Pattern: pattern,
			Code:    int(cerr.code),
			Offset:  int(cerr.offset),
			Message: C.GoString(&cerr.message[0]),
		}
	}

	r := &Regexp{
		ptr:        ptr,
		pattern:    pattern,
		utf:        info.utf != 0,
		groupCount: int(info.groups),
	}

	if nc := int(info.names); nc > 0 {
		r.nameToNumber = make(map[string]int, nc)
		r.numberToName = make(map[int]string, nc)
		r.orderedNames = make([]string, 0, nc)
		// PCRE2's 8-bit table stores a big-endian group number followed
		// by its NUL-terminated name. Copy names while the code is owned
		// exclusively by Compile, without a cgo call per group.
		width := int(info.name_entry_size)
		table := unsafe.Slice((*byte)(unsafe.Pointer(info.name_table)), nc*width)
		for i := 0; i < nc; i++ {
			entry := table[i*width : (i+1)*width]
			num := int(entry[0])<<8 | int(entry[1])
			raw := entry[2:]
			name := string(raw[:bytes.IndexByte(raw, 0)])
			if first, found := r.nameToNumber[name]; found {
				if r.duplicateNames == nil {
					r.duplicateNames = make(map[string][]int)
				}
				if len(r.duplicateNames[name]) == 0 {
					r.duplicateNames[name] = []int{first}
				}
				r.duplicateNames[name] = append(r.duplicateNames[name], num)
			} else {
				r.nameToNumber[name] = num
			}
			r.numberToName[num] = name
			r.orderedNames = append(r.orderedNames, name)
		}
	}

	runtime.SetFinalizer(r, (*Regexp).finalize)
	return r, nil
}

// MustCompile is like Compile but panics on error.
func MustCompile(pattern string, opts CompileOptions) *Regexp {
	re, err := Compile(pattern, opts)
	if err != nil {
		panic(err)
	}
	return re
}

func (o CompileOptions) cmask() C.uint32_t {
	var m C.uint32_t
	if o.UTF {
		m |= C.uint32_t(C.P2L_OPT_UTF)
	}
	if o.UCP {
		m |= C.uint32_t(C.P2L_OPT_UCP)
	}
	if o.Caseless {
		m |= C.uint32_t(C.P2L_OPT_CASELESS)
	}
	if o.Multiline {
		m |= C.uint32_t(C.P2L_OPT_MULTILINE)
	}
	if o.DotAll {
		m |= C.uint32_t(C.P2L_OPT_DOTALL)
	}
	if o.Extended {
		m |= C.uint32_t(C.P2L_OPT_EXTENDED)
	}
	if o.Ungreedy {
		m |= C.uint32_t(C.P2L_OPT_UNGREEDY)
	}
	if o.Anchored {
		m |= C.uint32_t(C.P2L_OPT_ANCHORED)
	}
	if o.DollarEndOnly {
		m |= C.uint32_t(C.P2L_OPT_DOLLAR_ENDONLY)
	}
	if o.FirstLine {
		m |= C.uint32_t(C.P2L_OPT_FIRSTLINE)
	}
	if o.NoAutoCapture {
		m |= C.uint32_t(C.P2L_OPT_NO_AUTO_CAPTURE)
	}
	if o.EndAnchored {
		m |= C.uint32_t(C.P2L_OPT_ENDANCHORED)
	}
	if o.AllowEmpty {
		m |= C.uint32_t(C.P2L_OPT_ALLOW_EMPTY_CLASS)
	}
	if o.DupNames {
		m |= C.uint32_t(C.P2L_OPT_DUPNAMES)
	}
	if o.NeverUCP {
		m |= C.uint32_t(C.P2L_OPT_NEVER_UCP)
	}
	if o.MatchUnsetBackref {
		m |= C.uint32_t(C.P2L_OPT_MATCH_UNSET_BACKREF)
	}
	return m
}

// Match reports whether input contains any match. It performs no allocation in
// the common path (boolean fast path).
func (r *Regexp) Match(input []byte) (bool, error) {
	return r.MatchOpts(input, 0)
}

// MatchOpts is Match with explicit per-call match options (zero allocation).
func (r *Regexp) MatchOpts(input []byte, opts MatchOption) (bool, error) {
	_, rc, err := r.runMatch(input, 0, opts, false)
	if err != nil {
		return false, err
	}
	return rc > 0, nil
}

// MatchBatch matches independent inputs in order, reusing dst[:0] when
// its capacity permits. The returned slice belongs to the caller. Matching
// stops at the first error, whose input index is len(results). An empty list
// returns dst[:0] and nil. Each empty record is an ordinary empty subject.
func (r *Regexp) MatchBatch(dst []bool, inputs [][]byte) (results []bool, err error) {
	results = dst[:0]
	if len(inputs) == 0 {
		return results, nil
	}
	if cap(results) < len(inputs) {
		results = make([]bool, 0, len(inputs))
	}
	for len(inputs) > 0 {
		// Long subjects take the regular zero-copy path. Never pack them just
		// to save a cgo crossing, or hold the lease across the entire input list.
		if len(inputs) == 1 || len(inputs[0]) > C.P2L_SHORT_BYTES {
			ok, e := r.Match(inputs[0])
			if e != nil {
				return results, e
			}
			results = append(results, ok)
			inputs = inputs[1:]
			continue
		}
		ms, e := r.borrow()
		if e != nil {
			return results, e
		}
		if ms.records == nil {
			ms.records = new(C.p2l_records)
		}
		block := ms.records
		data := unsafe.Slice((*byte)(unsafe.Pointer(&block.data[0])), len(block.data))
		count, used := 0, 0
		for _, b := range inputs {
			if count == len(block.lengths) || len(b) > C.P2L_SHORT_BYTES || len(b) > len(block.data)-used {
				break
			}
			block.lengths[count] = C.uint16_t(len(b))
			copy(data[used:], b)
			count++
			used += len(b)
		}
		rc := C.p2l_match_records(r.ptr, ms.c, block, C.size_t(count), &ms.cerr)
		for _, v := range block.results[:block.completed] {
			results = append(results, v != 0)
		}
		clear(block.data[:used])
		if rc < 0 {
			err = translateMatchError(int(rc), &ms.cerr)
		}
		r.release(ms)
		if err != nil {
			return results, err
		}
		inputs = inputs[count:]
	}
	return results, nil
}

// MatchString is the string form of Match. It avoids a Go heap copy.
func (r *Regexp) MatchString(input string) (bool, error) {
	return r.Match(stringBytes(input))
}

// Find returns the leftmost match at or after the byte offset start, or nil if
// there is no match.
func (r *Regexp) Find(input []byte, start int) (*Match, error) {
	return r.FindFrom(input, start, 0)
}

// FindFrom is Find with explicit per-call match options.
func (r *Regexp) FindFrom(input []byte, start int, opts MatchOption) (*Match, error) {
	if start < 0 {
		start = 0
	}
	if start > len(input) {
		return nil, nil
	}
	groups, rc, err := r.runMatch(input, start, opts, true)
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
	spans := make([]C.p2l_span, r.groupCount)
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
	n := min(findAllBatch, max(1, batchBytes/int(C.sizeof_p2l_span)/stride))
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
	buf := make([]C.p2l_span, batch*stride)
	var out []Match
	var opts MatchOption
	start := 0
	for {
		if limit > 0 {
			batch = min(batch, limit-len(out))
		}
		n, more, next, nextOpts, err := r.runMatchAll(input, start, opts, buf, batch, 0)
		if n > 0 {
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

// ValidUTFIndices is for the regexp2 adapter after UTF-8 validation. Return
// only group zero, with regexp2's one-rune advance after an empty match.
func ValidUTFIndices(r *Regexp, input []byte, limit int) ([][2]int, error) {
	if limit == 0 {
		return nil, nil
	}
	batch := batchSize(len(input), 1, limit)
	buf := make([]C.p2l_span, batch)
	var out [][2]int
	start, opts := 0, MatchNoUTFCheck
	for {
		if limit > 0 {
			batch = min(batch, limit-len(out))
		}
		n, more, next, nextOpts, err := r.runMatchAll(input, start, opts, buf, batch, 1)
		out = growResults(out, n, next, len(input), limit, more)
		for _, span := range buf[:n] {
			out = append(out, [2]int{int(span.start), int(span.end)})
		}
		if !more || len(out) == limit {
			return out, err
		}
		start, opts = next, nextOpts
	}
}

// runMatchAll performs one batched C match call, returning the number of matches
// written into buf, whether more remain, and the resume cursor/options. A scratch lease
// keeps the compiled pattern alive for this batch.
func (r *Regexp) runMatchAll(subject []byte, start int, opts MatchOption, buf []C.p2l_span, maxMatches int, indexOnly C.int) (n int, more bool, next int, nextOpts MatchOption, err error) {
	ms, borrowErr := r.borrow()
	if borrowErr != nil {
		return 0, false, 0, 0, borrowErr
	}

	rc := C.p2l_match_all(r.ptr, bytePtr(subject), C.size_t(len(subject)),
		C.size_t(start), C.uint32_t(opts), ms.c,
		&buf[0], C.size_t(len(buf)), C.size_t(maxMatches), indexOnly,
		&ms.matchCnt, &ms.nextStart, &ms.nextOpts, &ms.cerr)
	runtime.KeepAlive(subject)

	n = int(ms.matchCnt)
	next = int(ms.nextStart)
	nextOpts = MatchOption(ms.nextOpts)
	if int(rc) < 0 {
		err = translateMatchError(int(rc), &ms.cerr)
	} else {
		more = rc == 1
	}
	r.release(ms)
	return n, more, next, nextOpts, err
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
	buf     []C.p2l_span // reusable C-span scratch for one chunk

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
		buf:    make([]C.p2l_span, batchSize(len(input)-start, stride, limit)*stride),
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
	batch := len(it.buf) / it.stride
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
	n, more, next, nextOpts, err := it.r.runMatchAll(subject, it.start, it.opts, it.buf, batch, 0)
	it.pending = err
	it.done = !more
	it.n, it.pos = n, 0
	if n > 0 {
		it.backing = spansToGo(it.buf[:n*it.stride])
	}
	it.start, it.opts = next, nextOpts
}

// runMatch executes a single C match. A scratch lease is held across the C call
// so that Close blocks until all in-flight matches complete. The per-call C
// out-parameters (error and span count) live inside the pooled scratch so the
// boolean path performs zero Go heap allocations.
func (r *Regexp) runMatch(subject []byte, start int, opts MatchOption, capture bool) ([]Span, int, error) {
	ms, borrowErr := r.borrow()
	if borrowErr != nil {
		return nil, 0, borrowErr
	}

	var (
		spanPtr *C.p2l_span
		spanCap C.size_t
	)
	if capture {
		if len(ms.spans) == 0 {
			ms.spans = make([]C.p2l_span, r.groupCount)
		}
		spanPtr = &ms.spans[0]
		spanCap = C.size_t(len(ms.spans))
	}

	rc := C.p2l_match(r.ptr, bytePtr(subject), C.size_t(len(subject)),
		C.size_t(start), C.uint32_t(opts), ms.c,
		spanPtr, spanCap, &ms.spanCnt, &ms.cerr)
	runtime.KeepAlive(subject)

	var err error
	if int(rc) < 0 {
		err = translateMatchError(int(rc), &ms.cerr)
	}
	var groups []Span
	if capture && rc > 0 {
		groups = spansToGo(ms.spans)
	}
	if len(ms.spans) > batchBytes/int(C.sizeof_p2l_span) {
		ms.spans = nil
	}
	r.release(ms)
	return groups, int(rc), err
}

func (r *Regexp) runMatchCallout(subject []byte, start int, opts MatchOption, spans []C.p2l_span, callback CalloutFunc) (int, error) {
	ms, borrowErr := r.borrow()
	if borrowErr != nil {
		return 0, borrowErr
	}
	defer r.release(ms)

	var spanPtr *C.p2l_span
	if len(spans) > 0 {
		spanPtr = &spans[0]
	}
	handle := cgo.NewHandle(callback)
	defer handle.Delete()
	rc := C.p2l_match_callout(r.ptr, bytePtr(subject), C.size_t(len(subject)),
		C.size_t(start), C.uint32_t(opts), ms.c, C.uintptr_t(handle),
		spanPtr, C.size_t(len(spans)), &ms.spanCnt, &ms.cerr)
	runtime.KeepAlive(subject)
	if int(rc) < 0 {
		return int(rc), translateMatchError(int(rc), &ms.cerr)
	}
	return int(rc), nil
}

func translateMatchError(rc int, cerr *C.p2l_error) error {
	switch rc {
	case int(C.P2L_ERR_MATCHLIMIT):
		return ErrMatchLimit
	case int(C.P2L_ERR_DEPTHLIMIT):
		return ErrDepthLimit
	case int(C.P2L_ERR_BADUTF):
		return ErrBadUTF
	case int(C.P2L_ERR_NOMEMORY):
		return ErrNoMemory
	case int(C.P2L_ERR_PARTIAL):
		return ErrPartial
	case int(C.P2L_ERR_SHORTBUF):
		return ErrShortBuffer
	default:
		return &MatchError{
			Code:    int(cerr.code),
			Message: C.GoString(&cerr.message[0]),
			kind:    ErrInternal,
		}
	}
}

// Close waits for in-flight matches and releases all C resources. It is
// idempotent. Matches started after Close return ErrClosed.
func (r *Regexp) Close() error {
	r.finalize()
	runtime.SetFinalizer(r, nil)
	return nil
}

func (r *Regexp) finalize() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed.Swap(true) {
		return
	}
	// Once closed is published, any new borrower will fail its check under
	// the slot lock. Wait for the current owners before freeing the code.
	for i := range r.pool.slots {
		if s := r.pool.slots[i].Swap(nil); s != nil {
			s.mu.Lock()
			C.p2l_scratch_free(s.c)
			s.c = nil
			s.mu.Unlock()
		}
	}
	if r.ptr != nil {
		C.p2l_free(r.ptr)
		r.ptr = nil
	}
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
	n, ok := r.nameToNumber[name]
	return n, ok
}

// NumberedGroupName returns the name of a numbered group, if it has one.
func (r *Regexp) NumberedGroupName(num int) (string, bool) {
	s, ok := r.numberToName[num]
	return s, ok
}

// OrderedNames returns the named groups in PCRE2 name-table order.
func (r *Regexp) OrderedNames() []string {
	return append([]string(nil), r.orderedNames...)
}

func spansToGo(spans []C.p2l_span) []Span {
	out := make([]Span, len(spans))
	decodeSpans(spans, out)
	return out
}

// decodeSpans converts a chunk of C spans into Go Spans in place (no allocation).
// src and dst must have the same length.
func decodeSpans(src []C.p2l_span, dst []Span) {
	for i := range src {
		if src[i].start == cUnset || src[i].end == cUnset {
			dst[i] = Span{SpanUnset, SpanUnset}
			continue
		}
		dst[i] = Span{Start: int(src[i].start), End: int(src[i].end)}
	}
}

// matchScratch bundles a reusable C match-data block with the per-call C
// out-parameters. Keeping cerr and spanCnt here (rather than as locals whose
// address is taken on every call) keeps the boolean match path allocation-free.
type matchScratch struct {
	mu        sync.Mutex
	transient bool
	spans     []C.p2l_span
	records   *C.p2l_records
	c         *C.p2l_scratch
	cerr      C.p2l_error
	spanCnt   C.size_t

	// Out-parameters for the batched p2l_match_all path. Kept here so their
	// addresses point into the pooled scratch rather than escaping locals.
	matchCnt  C.size_t
	nextStart C.size_t
	nextOpts  C.uint32_t
}

// Cached leases have independent locks. Avoid touching a shared reader
// counter in the hot path. Only allocate additional slots on contention.
type scratchPool struct {
	slots [16]atomic.Pointer[matchScratch]
	used  atomic.Uint32
}

func (r *Regexp) borrow() (*matchScratch, error) {
	if r.closed.Load() {
		return nil, ErrClosed
	}
	start := 0
	if n := r.pool.used.Load(); n > 1 {
		start = int(rand.Uint32N(n))
	}
	for j := range r.pool.slots {
		i := (start + j) % len(r.pool.slots)
		slot := &r.pool.slots[i]
		s := slot.Load()
		if s == nil {
			s = &matchScratch{}
			if slot.CompareAndSwap(nil, s) {
				r.pool.used.Add(1)
			} else if s = slot.Load(); s == nil {
				return nil, ErrClosed
			}
		}
		if !s.mu.TryLock() {
			continue
		}
		if r.closed.Load() {
			// A new, empty slot may have appeared after Close swept this
			// index. Leave populated slots for Close to drain under the lock.
			if s.c == nil {
				slot.CompareAndSwap(s, nil)
			}
			s.mu.Unlock()
			return nil, ErrClosed
		}
		if s.c == nil {
			s.c = C.p2l_scratch_new(r.ptr)
			if s.c == nil {
				s.mu.Unlock()
				return nil, ErrNoMemory
			}
		}
		return s, nil
	}
	// A burst beyond the cache uses transient scratch. The shared read lock
	// keeps the compiled code alive until this untracked lease returns.
	r.mu.RLock()
	if r.closed.Load() {
		r.mu.RUnlock()
		return nil, ErrClosed
	}
	c := C.p2l_scratch_new(r.ptr)
	if c == nil {
		r.mu.RUnlock()
		return nil, ErrNoMemory
	}
	return &matchScratch{c: c, transient: true}, nil
}

func (r *Regexp) release(s *matchScratch) {
	if s.transient {
		C.p2l_scratch_free(s.c)
		r.mu.RUnlock()
		return
	}
	s.mu.Unlock()
	runtime.KeepAlive(r)
}

func bytePtr(b []byte) *C.uint8_t {
	if len(b) == 0 {
		return nil
	}
	return (*C.uint8_t)(unsafe.Pointer(&b[0]))
}

// stringBytes returns a read-only []byte view of s without copying. The result
// must never be mutated and is only passed to C for reading during a call.
func stringBytes(s string) []byte {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

// frameBytes reports native frame storage while the caller owns the scratch.
func (s *matchScratch) frameBytes() int { return int(C.p2l_scratch_frames(s.c)) }
