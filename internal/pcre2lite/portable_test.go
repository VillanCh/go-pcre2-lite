//go:build !cgo

package pcre2lite

import (
	"strings"
	"testing"
	"unsafe"
)

func TestGoProgramLifetime(t *testing.T) {
	var patterns []*Regexp
	for i := 0; i < 80; i++ {
		q := mustCompile(t, strings.Repeat("x", i+1), CompileOptions{UTF: true})
		patterns = append(patterns, q)
	}
	for i, r := range patterns {
		if ok, e := r.MatchString(strings.Repeat("x", i+1)); !ok || e != nil {
			t.Fatal(i, ok, e)
		}
		r.Close()
		if _, e := r.MatchString("x"); e != ErrClosed {
			t.Fatal(e)
		}
	}
}

func TestGoScanLargeSubject(t *testing.T) {
	re := mustCompile(t, "(?<x>汉)", CompileOptions{UTF: true})
	input := []byte(strings.Repeat("a", 2<<20) + strings.Repeat("汉", 300))
	got, e := re.FindAll(input, -1)
	if e != nil || len(got) != 300 || got[299].GroupString(1) != "汉" {
		t.Fatal(e, len(got))
	}
	if ok, e := re.MatchString("汉"); !ok || e != nil {
		t.Fatal(ok, e)
	}
}

func TestGoStorageLayout(t *testing.T) {
	if Backend != "go" || unsafe.Sizeof(heapframe{}) != 136 || unsafe.Offsetof(heapframe{}.Feptr) != 80 ||
		unsafe.Sizeof(pcre2_match_data_8{}) != 120 || unsafe.Offsetof(p2l_error{}.Foffset) != 8 ||
		unsafe.Sizeof(p2l_regex{}) != 56 || unsafe.Sizeof(nativeSpan{}) != 16 ||
		unsafe.Sizeof(match_block_8{}) != 272 || unsafe.Offsetof(pcre2_callout_block_8{}.Fcallout_flags) != 104 {
		t.Fatalf("unexpected Go engine layout: heapframe=%d matchData=%d matchBlock=%d", unsafe.Sizeof(heapframe{}), unsafe.Sizeof(pcre2_match_data_8{}), unsafe.Sizeof(match_block_8{}))
	}
}

func TestGoWorkerOwnership(t *testing.T) {
	re := mustCompile(t, "^(a)+$", CompileOptions{})
	w, err := re.borrow()
	if err != nil {
		t.Fatal(err)
	}
	defer re.release(w)
	for _, n := range []int{1, 8192, 3, 16384, 128, 2048} {
		input := []byte(strings.Repeat("a", n))
		spans := make([]nativeSpan, 2)
		got, e := w.one(re.ptr, input, 0, 0, spans, nil)
		if got != 2 || e != nil || spans[1] != (nativeSpan{uint64(n - 1), uint64(n)}) {
			t.Fatal(n, got, e)
		}
		if w.spill != nil || w.smallFrames != nil {
			t.Fatal("retained a temporary frame buffer")
		}
		if size := p2l_scratch_frames(&w.TLS, w.scratch); size > 64<<10 {
			t.Fatalf("kept %d frame bytes", size)
		}
		if w.sp != 0 || len(w.overflow) > 0 {
			t.Fatal("unbalanced temporary storage")
		}
	}
	w.callback = func(*CalloutBlock) int { return 1 }
	w.unbind()
	for _, block := range w.blocks[heapSlot:w.firstFree] {
		if block != nil {
			t.Fatal("retained a program block")
		}
	}
	if w.blocks[inputSlot] != nil || w.blocks[outputSlot] != nil || w.callback != nil {
		t.Fatal("retained call state")
	}
}

func TestGoNestedFrames(t *testing.T) {
	w := newWorker(0, 16)
	parent := w.Alloc(16)
	v := at[uint64](&w.TLS, parent)
	*v = 17
	child := w.Alloc(256)
	*at[uint64](&w.TLS, child) = 19
	*v++
	w.Free(256)
	if *at[uint64](&w.TLS, parent) != 18 {
		t.Fatal("parent moved during nested allocation")
	}
	w.Free(16)
	if w.sp != 0 || len(w.overflow) > 0 {
		t.Fatal("unbalanced nested allocations")
	}
	re := mustCompile(t, strings.Repeat("(", 200)+"x"+strings.Repeat(")", 200), CompileOptions{})
	m, e := re.Find([]byte("xx"), 0)
	if e != nil || m == nil || m.GroupString(200) != "x" {
		t.Fatal("nested captures", e)
	}
}

// A large pattern can discard its match data at end_match. Recreating it
// for a smaller pattern must leave room for the worker's full capacity.
func TestGoRebuildCaptureStorage(t *testing.T) {
	large := mustCompile(t, strings.Repeat("(a)", 500), CompileOptions{})
	small := mustCompile(t, "(a)?b", CompileOptions{})
	w, err := large.borrow()
	if err != nil {
		t.Fatal(err)
	}
	defer large.release(w)
	for _, re := range []*Regexp{large, small, large} {
		w.unbind()
		copy(w.blocks[heapSlot:], re.code)
		input := []byte(strings.Repeat("a", 500))
		if re == small {
			input = []byte("b")
		}
		spans := make([]nativeSpan, re.groupCount)
		rc, e := w.one(re.ptr, input, 0, 0, spans, nil)
		if e != nil || rc <= 0 {
			t.Fatal(rc, e)
		}
		if re == large {
			if spans[500] != (nativeSpan{499, 500}) || at[p2l_scratch](&w.TLS, w.scratch).Fmd != 0 {
				t.Fatal("large capture or frame release", spans[500])
			}
		} else if spans[1] != (nativeSpan{cUnset, cUnset}) {
			t.Fatal("stale capture", spans[1])
		}
	}
}
