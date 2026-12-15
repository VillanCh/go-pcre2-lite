//go:build cgo

package pcre2lite

/*
#cgo CFLAGS: -I${SRCDIR} -DPCRE2_CODE_UNIT_WIDTH=8 -DHAVE_CONFIG_H -DPCRE2_STATIC
#cgo CFLAGS: -std=c99 -O3 -fvisibility=hidden
#include <stdlib.h>
#include "wrapper.h"
*/
import "C"

import (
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

const Backend = "cgo"

type nativeSize = C.size_t
type nativeSpan = C.p2l_span

type backend struct {
	mu     sync.RWMutex // serializes Close and protects overflow matches
	closed atomic.Bool

	ptr  *C.p2l_regex
	pool scratchPool
}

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
		backend:    backend{ptr: ptr},
		pattern:    pattern,
		utf:        info.utf != 0,
		groupCount: int(info.groups),
	}

	if nc := int(info.names); nc > 0 {
		// PCRE2's 8-bit table stores a big-endian group number followed
		// by its NUL-terminated name. Copy names while the code is owned
		// exclusively by Compile, without a cgo call per group.
		width := int(info.name_entry_size)
		table := unsafe.Slice((*byte)(unsafe.Pointer(info.name_table)), nc*width)
		r.readNames(table, width, nc)
	}

	runtime.SetFinalizer(r, (*Regexp).finalize)
	return r, nil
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

// A scan holds one lease across all of its batches. Iterators release
// between fills so abandoning an iterator never ties up a worker.
type scanLease struct {
	re    *Regexp
	ms    *matchScratch
	input []byte
	buf   []nativeSpan
}

func (r *Regexp) beginScan(input []byte, n int) (scanLease, error) {
	ms, e := r.borrow()
	if e != nil {
		return scanLease{}, e
	}
	return scanLease{r, ms, input, scanBuffer(&ms.scan, n)}, nil
}

// The native engine does not predecode single atoms.
func (l scanLease) atomCount([]byte) int { return 0 }

func (l scanLease) close() { l.re.release(l.ms) }

func (l scanLease) read(start int, opts MatchOption, maxMatches, indexOnly int) (n int, more bool, next int, nextOpts MatchOption, err error) {
	r, ms, subject, buf := l.re, l.ms, l.input, l.buf
	rc := C.p2l_match_all(r.ptr, bytePtr(subject), C.size_t(len(subject)),
		C.size_t(start), C.uint32_t(opts), ms.c,
		&buf[0], C.size_t(len(buf)), C.size_t(maxMatches), C.int(indexOnly),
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
	return n, more, next, nextOpts, err
}

// runMatch executes a single C match. A scratch lease is held across the C call
// so that Close blocks until all in-flight matches complete. The per-call C
// out-parameters (error and span count) live inside the pooled scratch so the
// boolean path performs zero Go heap allocations.
func (r *Regexp) runMatch(subject []byte, start int, opts MatchOption, capture bool, dst []Span) ([]Span, int, error) {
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
		groups = copySpans(dst, ms.spans)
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
	case int(C.P2L_ERR_OFFSET):
		return ErrBadOffset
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

// matchScratch bundles a reusable C match-data block with the per-call C
// out-parameters. Keeping cerr and spanCnt here (rather than as locals whose
// address is taken on every call) keeps the boolean match path allocation-free.
type matchScratch struct {
	mu        sync.Mutex
	transient bool
	spans     []C.p2l_span
	scan      []nativeSpan
	records   *C.p2l_records
	ranges    *C.p2l_range_results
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

// frameBytes reports native frame storage while the caller owns the scratch.
func (s *matchScratch) frameBytes() int { return int(C.p2l_scratch_frames(s.c)) }

func (r *Regexp) runRecords(out []bool, data []byte, ends []int, start int) ([]bool, error) {
	ms, err := r.borrow()
	if err != nil {
		return out, err
	}
	if ms.ranges == nil {
		ms.ranges = new(C.p2l_range_results)
	}
	// Go int and size_t have pointer width. Negative ends convert to
	// out-of-range unsigned offsets and are rejected before pointer arithmetic.
	rc := C.p2l_match_ranges(r.ptr, bytePtr(data), C.size_t(len(data)), (*C.size_t)(unsafe.Pointer(&ends[0])), C.size_t(len(ends)), C.size_t(start), ms.ranges, &ms.cerr)
	for _, v := range ms.ranges.hits[:ms.ranges.completed] {
		out = append(out, v != 0)
	}
	if rc < 0 {
		err = translateMatchError(int(rc), &ms.cerr)
	}
	r.release(ms)
	return out, err
}
