//go:build !cgo

package pcre2lite

import (
	"bytes"
	"sync"
	"sync/atomic"
	"unsafe"
)

// Backend selects a native Go translation of the vendored interpreter.
const Backend = "go"
const cUnset = ^uint64(0)

type nativeSize = uint64
type nativeSpan struct{ start, end nativeSize }

func Version() string { return "PCRE2-Lite (PCRE2 10.47, 8-bit, JIT disabled, Go)" }

type backend struct {
	mu        sync.RWMutex
	ptr       uint64
	code      [][]byte
	direct    atomic.Pointer[directProgram]
	heapLimit uint32
}

type response struct {
	count, next uint64
	options     uint32
	_           uint32
	err         p2l_error
}

const errorAddr = resultAddr + uint64(unsafe.Offsetof(response{}.err))

type worker struct {
	TLS
	result  response
	scratch uint64
	spans   []nativeSpan
}

func newWorker(reserve, stackBytes int) *worker {
	w := new(worker)
	w.firstFree = heapSlot + reserve
	w.blocks = make([][]byte, w.firstFree, w.firstFree+12)
	copy(w.blocks, staticBlocks[:])
	w.stack = make([]byte, stackBytes)
	w.blocks[stackSlot] = w.stack
	w.blocks[resultSlot] = blockOf(&w.result)
	return w
}

func (w *worker) message() string {
	b := blockOf(&w.result.err.Fmessage)
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func (o CompileOptions) mask() uint32 {
	var mask uint32
	for i, on := range [...]bool{o.UTF, o.UCP, o.Caseless, o.Multiline, o.DotAll, o.Extended, o.Ungreedy, o.Anchored, o.DollarEndOnly, o.FirstLine, o.NoAutoCapture, o.EndAnchored, o.AllowEmpty, o.DupNames, o.NeverUCP, o.MatchUnsetBackref} {
		if on {
			mask |= 1 << i
		}
	}
	return mask
}

func (w *worker) check(result int32) error {
	switch result {
	case -2:
		return ErrPartial
	case -3:
		return ErrBadUTF
	case -4:
		return ErrMatchLimit
	case -5:
		return ErrDepthLimit
	case -6:
		return ErrNoMemory
	case -10:
		return ErrShortBuffer
	case -11:
		return ErrBadOffset
	}
	if result < 0 {
		return &MatchError{Code: int(w.result.err.Fcode), Message: w.message(), kind: ErrInternal}
	}
	return nil
}

var compilerCache = sync.Pool{New: func() any { return newWorker(0, 32<<10) }}

func Compile(pattern string, opts CompileOptions) (*Regexp, error) {
	if uint64(len(pattern)) > maxBlock {
		return nil, ErrNoMemory
	}
	w := compilerCache.Get().(*worker)
	w.blocks[inputSlot] = stringBytes(pattern)
	defer func() {
		w.blocks[inputSlot] = nil
		clear(w.blocks[heapSlot:])
		w.blocks = w.blocks[:heapSlot]
		if w.sp == 0 && cap(w.blocks) <= 128 {
			compilerCache.Put(w)
		}
	}()
	info := p2l_compile_info(&w.TLS, inputAddr, uint64(len(pattern)), opts.mask(), opts.MatchLimit, opts.DepthLimit, errorAddr)
	if info.Fregex == 0 {
		return nil, &CompileError{Pattern: pattern, Code: int(w.result.err.Fcode), Offset: int(w.result.err.Foffset), Message: w.message()}
	}
	r := &Regexp{pattern: pattern, utf: info.Futf != 0, groupCount: int(info.Fgroups)}
	r.ptr = info.Fregex
	r.heapLimit = at[pcre2_real_code_8](&w.TLS, at[p2l_regex](&w.TLS, r.ptr).Fcode).Flimit_heap
	r.direct.Store(decodeDirect(w, r.ptr, opts, r.utf))
	blocks := w.blocks[heapSlot:]
	for len(blocks) > 0 && blocks[len(blocks)-1] == nil {
		blocks = blocks[:len(blocks)-1]
	}
	r.code = append([][]byte(nil), blocks...)

	if info.Fnames > 0 {
		r.readNames(w.view(info.Fname_table, info.Fnames*info.Fname_entry_size), int(info.Fname_entry_size), int(info.Fnames))
	}
	return r, nil
}

func (r *Regexp) Close() error {
	r.mu.Lock()
	r.direct.Store(nil)
	r.ptr = 0
	r.code = nil
	r.mu.Unlock()
	return nil
}

// Pool match data across patterns, not once per compiled expression.
// Temporary compiler allocations may leave holes in the block list. Keep
// those numbers stable when binding a program into a worker.
const reservedCodeBlocks = 8

var workerCache = sync.Pool{New: func() any { return newWorker(reservedCodeBlocks, 4096) }}

func (r *Regexp) borrow() (*worker, error) {
	r.mu.RLock()
	if r.ptr == 0 {
		r.mu.RUnlock()
		return nil, ErrClosed
	}
	var w *worker
	if len(r.code) <= reservedCodeBlocks {
		w = workerCache.Get().(*worker)
	} else {
		w = newWorker(len(r.code), 4096)
	}
	copy(w.blocks[heapSlot:], r.code)
	w.heapLimit = r.heapLimit
	// PCRE2 accepts any ovector large enough for the current pattern.
	// The wrapper exports only this pattern's capture_count+1 pairs.
	if w.groupCapacity < r.groupCount {
		if w.scratch != 0 {
			p2l_scratch_free(&w.TLS, w.scratch)
		}
		w.scratch = p2l_scratch_new(&w.TLS, r.ptr)
		w.groupCapacity = r.groupCount
	}
	return w, nil
}

func (w *worker) unbind() {
	w.blocks[inputSlot] = nil
	w.blocks[outputSlot] = nil
	w.callback = nil
	clear(w.blocks[heapSlot:w.firstFree])
}

func (r *Regexp) release(w *worker) {
	w.unbind()
	if w.firstFree == heapSlot+reservedCodeBlocks && w.groupCapacity <= 1024 {
		workerCache.Put(w)
	}
	r.mu.RUnlock()
}

func (w *worker) bind(input []byte, spans []nativeSpan) {
	w.blocks[inputSlot] = input[:len(input):len(input)]
	w.blocks[outputSlot] = unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(spans))), len(spans)*16)
}

func (r *Regexp) runMatch(input []byte, start int, opts MatchOption, capture bool, dst []Span) ([]Span, int, error) {
	// The immutable plan owns its bytecode slices. A concurrent Close
	// prevents new calls but cannot invalidate a plan already loaded.
	if !capture {
		if p := r.direct.Load(); p != nil {
			if rc := p.match(input, start, opts, nil); rc >= 0 {
				return nil, rc, nil
			}
		}
	}
	w, e := r.borrow()
	if e != nil {
		return nil, 0, e
	}
	defer r.release(w)
	var spans []nativeSpan
	if capture {
		spans = scanBuffer(&w.spans, r.groupCount)
		if p := r.direct.Load(); p != nil {
			if rc := p.match(input, start, opts, spans); rc >= 0 {
				if rc == 0 {
					return nil, 0, nil
				}
				return copySpans(dst, spans), rc, nil
			}
		}
	}
	rc, e := w.one(r.ptr, input, start, opts, spans, nil)
	if rc > 0 && capture {
		return copySpans(dst, spans), rc, nil
	}
	return nil, rc, e
}

func (r *Regexp) runMatchCallout(input []byte, start int, opts MatchOption, spans []nativeSpan, cb CalloutFunc) (int, error) {
	w, e := r.borrow()
	if e != nil {
		return 0, e
	}
	defer r.release(w)
	return w.one(r.ptr, input, start, opts, spans, cb)
}

func (w *worker) one(ptr uint64, input []byte, start int, opts MatchOption, spans []nativeSpan, cb CalloutFunc) (int, error) {
	if uint64(len(input)) > maxBlock {
		return 0, ErrNoMemory
	}
	w.bind(input, spans)
	var out, handle uint64
	if len(spans) > 0 {
		out = outputAddr
	}
	if cb != nil {
		handle = 1
		w.callback = cb
	}
	rc := p2l_match_callout(&w.TLS, ptr, inputAddr, uint64(len(input)), uint64(start), uint32(opts), w.scratch, handle, out, uint64(len(spans)), 0, errorAddr)
	return int(rc), w.check(rc)
}

func p2l_go_callout(t *TLS, _ uint64, p uint64) (rc int32) {
	b := at[p2l_callout_block](t, p)
	raw := t.view(b.Foffsets, b.Fcapture_capacity*16)
	offsets := unsafe.Slice((*uint64)(unsafe.Pointer(unsafe.SliceData(raw))), len(raw)/8)
	block := CalloutBlock{Number: int(b.Fnumber), CaptureTop: int(b.Fcapture_top), Subject: t.view(b.Fsubject, b.Fsubject_length), CurrentPosition: int(b.Fcurrent_position), offsets: offsets}
	defer func() {
		if recover() != nil {
			rc = 1
		}
	}()
	return int32(t.callback(&block))
}

type scanLease struct {
	re  *Regexp
	w   *worker
	buf []nativeSpan
}

func (r *Regexp) beginScan(input []byte, n int) (scanLease, error) {
	if uint64(len(input)) > maxBlock {
		return scanLease{}, ErrNoMemory
	}
	w, e := r.borrow()
	if e != nil {
		return scanLease{}, e
	}
	buf := scanBuffer(&w.spans, n)
	w.bind(input, buf)
	return scanLease{r, w, buf}, nil
}

func (l scanLease) close() { l.re.release(l.w) }

func (l scanLease) read(start int, opts MatchOption, limit, indices int) (int, bool, int, MatchOption, error) {
	w := l.w
	if p := l.re.direct.Load(); p != nil {
		stride := l.re.groupCount
		if indices != 0 {
			stride = 1
		}
		if n, next := p.scan(w.blocks[inputSlot], start, opts, l.buf[:limit*stride], stride); n >= 0 {
			var resume MatchOption
			if p.utf {
				resume = MatchNoUTFCheck
			}
			return n, n == limit, next, resume, nil
		}
	}
	rc := p2l_match_all(&w.TLS, l.re.ptr, inputAddr, uint64(len(w.blocks[inputSlot])), uint64(start), uint32(opts), w.scratch, outputAddr, uint64(len(l.buf)), uint64(limit), int32(indices), resultAddr, resultAddr+8, resultAddr+16, errorAddr)
	return int(w.result.count), rc == 1, int(w.result.next), MatchOption(w.result.options), w.check(rc)
}

func (w *worker) boolean(p *directProgram, ptr uint64, input []byte) (int, error) {
	if p != nil {
		if rc := p.match(input, 0, 0, nil); rc >= 0 {
			return rc, nil
		}
	}
	return w.one(ptr, input, 0, 0, nil, nil)
}

func (r *Regexp) runRecords(out []bool, data []byte, ends []int, start int) ([]bool, error) {
	w, e := r.borrow()
	if e != nil {
		return out, e
	}
	defer r.release(w)
	p := r.direct.Load()
	for _, end := range ends {
		if end < start || end > len(data) {
			return out, ErrBadOffset
		}
		rc, e := w.boolean(p, r.ptr, data[start:end])
		if e != nil {
			return out, e
		}
		out = append(out, rc > 0)
		start = end
	}
	return out, nil
}

func (r *Regexp) MatchBatch(dst []bool, inputs [][]byte) ([]bool, error) {
	out := dst[:0]
	if len(inputs) == 0 {
		return out, nil
	}
	if cap(out) < len(inputs) {
		out = make([]bool, 0, len(inputs))
	}
	w, e := r.borrow()
	if e != nil {
		return out, e
	}
	defer r.release(w)
	p := r.direct.Load()
	for _, input := range inputs {
		rc, e := w.boolean(p, r.ptr, input)
		if e != nil {
			return out, e
		}
		out = append(out, rc > 0)
	}
	return out, nil
}
