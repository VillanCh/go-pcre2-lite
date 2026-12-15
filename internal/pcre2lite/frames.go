//go:build !cgo

package pcre2lite

import "sync"

// Retain the small vector with its match data. Only searches that actually
// cross the threshold borrow a larger, pointer-free byte buffer. The pool
// is independent of programs and workers so a short search cannot pin it.
// Go can collect idle buffers. Never pool an individual buffer above 2.5 MiB.
const (
	smallFrameLimit = 64 << 10
	maxPooledFrames = 2560 << 10
)

type frameBuffer struct{ data []byte }

var spillPool sync.Pool

func putFrames(b *frameBuffer) {
	if cap(b.data) <= maxPooledFrames {
		spillPool.Put(b)
	}
}

// PCRE2 has already checked the match's heap limit and selected size. Keep
// that logical size, including on a warm reuse of a much larger allocation.
// All interpreter references to this vector use the same block number. The
// generated code refreshes the typed view of the current frame on return.
func growFrames(t *TLS, md *pcre2_match_data_8, size, used uint64) uint64 {
	if size > maxBlock || size > uint64(^uint(0)>>1) {
		return 0
	}
	ptr := md.Fheapframes
	old := t.blocks[ptr>>32]
	buf := old
	if size > smallFrameLimit && len(old) <= smallFrameLimit {
		t.smallFrames = old
		b, _ := spillPool.Get().(*frameBuffer)
		if b == nil {
			b = new(frameBuffer)
		}
		t.spill = b
		buf = b.data
	}
	if uint64(cap(buf)) < size {
		buf = make([]byte, size)
		copy(buf, old[:used])
	} else {
		buf = buf[:size]
		if len(old) <= smallFrameLimit && t.spill != nil {
			copy(buf, old[:used])
		}
	}
	if t.spill != nil {
		t.spill.data = buf
	}
	t.blocks[ptr>>32] = buf
	return ptr
}
