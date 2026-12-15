//go:build !cgo

package pcre2lite

import (
	"bytes"
	"unsafe"
)

// All PCRE2 references are block numbers and byte offsets. They never contain
// Go addresses. The generated engine uses the same 64-bit layout everywhere.
// Each block has its own Go lifetime and no block may exceed 4 GiB - 1.
// The low fixed slots are shared read-only, followed by call-local bindings
// and the immutable blocks retained by Compile. No emulated instruction set.
const (
	inputSlot = staticEnd + iota
	outputSlot
	resultSlot
	stackSlot
	heapSlot
)
const (
	inputAddr  = uint64(inputSlot) << 32
	outputAddr = uint64(outputSlot) << 32
	resultAddr = uint64(resultSlot) << 32
	maxBlock   = 1<<32 - 1
)

var staticBlocks [staticEnd][]byte

// TLS holds the active bindings of one match or compile operation. Nested
// ECMAScript assertions borrow a different worker, including on reentry.
type TLS struct {
	blocks    [][]byte
	stack     []byte
	sp        int
	callback  CalloutFunc
	firstFree int
	overflow  []uint64
}

// blockOf and at only operate on pointer-free PCRE2 structs, numeric tables
// and capture spans. Keep the layout conversions together in this file.
func blockOf[T any](v *T) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(v)), unsafe.Sizeof(*v))
}

func at[T any](t *TLS, addr uint64) *T {
	b := t.blocks[addr>>32]
	i := uint64(uint32(addr))
	end := i + uint64(unsafe.Sizeof(*new(T)))
	return (*T)(unsafe.Pointer(&b[i:end:end][0]))
}

func (t *TLS) view(addr, n uint64) []byte {
	if n == 0 {
		return nil
	}
	b := t.blocks[addr>>32]
	off := uint64(uint32(addr))
	if n > maxBlock {
		panic("pcre2: invalid block size")
	}
	return b[off : off+n : off+n]
}

// The compiler can recurse through up to 250 nested groups. Do not move
// an active frame if a nested call needs more temporary space.
func (t *TLS) Alloc(n int) uint64 {
	start := t.sp
	t.sp += n
	if t.sp <= len(t.stack) {
		return uint64(stackSlot)<<32 | uint64(start)
	}
	ptr := malloc(t, uint64(n))
	t.overflow = append(t.overflow, ptr)
	return ptr
}

func (t *TLS) Free(n int) {
	if t.sp > len(t.stack) {
		k := len(t.overflow) - 1
		free(t, t.overflow[k])
		t.overflow = t.overflow[:k]
	}
	t.sp -= n
}

func malloc(t *TLS, n uint64) uint64 {
	if n > maxBlock || n > uint64(^uint(0)>>1) {
		return 0
	}
	i := t.firstFree
	for i < len(t.blocks) && t.blocks[i] != nil {
		i++
	}
	if i == len(t.blocks) {
		t.blocks = append(t.blocks, nil)
	}
	t.blocks[i] = make([]byte, max(n, 1))
	return uint64(i) << 32
}

func calloc(t *TLS, n, w uint64) uint64 {
	if n > 0 && w > maxBlock/n {
		return 0
	}
	return malloc(t, n*w)
}

func free(t *TLS, p uint64) {
	if p != 0 {
		t.blocks[p>>32] = nil
	}
}

func memcpy(t *TLS, d, s, n uint64) uint64 {
	copy(t.view(d, n), t.view(s, n))
	return d
}

func memmove(t *TLS, d, s, n uint64) uint64 { return memcpy(t, d, s, n) }

func memset(t *TLS, d uint64, c int32, n uint64) uint64 {
	b := t.view(d, n)
	if c == 0 {
		clear(b)
	} else {
		for i := range b {
			b[i] = byte(c)
		}
	}
	return d
}

func memcmp(t *TLS, a, b, n uint64) int32 { return int32(bytes.Compare(t.view(a, n), t.view(b, n))) }

func memchr(t *TLS, p uint64, c int32, n uint64) uint64 {
	if i := bytes.IndexByte(t.view(p, n), byte(c)); i >= 0 {
		return p + uint64(i)
	}
	return 0
}

func strlen(t *TLS, p uint64) uint64 {
	return uint64(bytes.IndexByte(t.blocks[p>>32][uint32(p):], 0))
}

// All three snprintf uses in wrapper.c copy a literal with no format verbs.
func copyMessage(t *TLS, p, n, text uint64) {
	memcpy(t, p, text, min(n, strlen(t, text)+1))
}

func noStackGuard(*TLS, uint32, uint64) int32 { return 0 }

func Bool(b bool) bool { return b }

func BoolInt32(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func BoolUint8(b bool) uint8 { return uint8(BoolInt32(b)) }

func BoolUint32(b bool) uint32 { return uint32(BoolInt32(b)) }

// Small enough for the compiler to inline even in the main dispatch loop.
func octet(t *TLS, p uint64) *byte { return &t.blocks[p>>32][uint32(p)] }

// Since the input slot is always cleared on release, even long subjects may
// reuse the same match data. Keep only a bounded set of backtracking frames.
func begin_match(t *TLS, regex, scratch, subject, length uint64) uint64 {
	if scratch == 0 {
		return pcre2_match_data_create_from_pattern_8(t, at[p2l_regex](t, regex).Fcode, 0)
	}
	s := at[p2l_scratch](t, scratch)
	if s.Fmd == 0 {
		s.Fmd = pcre2_match_data_create_from_pattern_8(t, at[p2l_regex](t, regex).Fcode, 0)
	}
	return s.Fmd
}

func end_match(t *TLS, scratch, md, length uint64) {
	if scratch != 0 {
		if p2l_scratch_frames(t, scratch) <= 64<<10 {
			return
		}
		at[p2l_scratch](t, scratch).Fmd = 0
	}
	pcre2_match_data_free_8(t, md)
}
