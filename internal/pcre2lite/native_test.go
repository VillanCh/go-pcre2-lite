//go:build cgo

package pcre2lite

import (
	"bytes"
	"errors"
	"runtime"
	"sync"
	"testing"
)

func TestScratchOwnershipAndClose(t *testing.T) {
	re := mustCompile(t, `^(?C1)(a)+$`, CompileOptions{})
	// Hold every slot plus overflow in flight at once.
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	n := len(re.pool.slots) + 2
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer done.Done()
			m, e := re.FindFromCallout([]byte("a"), 0, 0, func(*CalloutBlock) int { ready.Done(); <-start; return 0 })
			if e != nil || m == nil {
				t.Errorf("in-flight match: %v", e)
			}
		}()
	}
	ready.Wait()
	closed := make(chan error, 1)
	go func() { closed <- re.Close() }()
	close(start)
	done.Wait()
	if e := <-closed; e != nil {
		t.Fatal(e)
	}
	for i := range re.pool.slots {
		if re.pool.slots[i].Load() != nil {
			t.Errorf("slot %d was not drained", i)
		}
	}
	if _, e := re.MatchBatch(nil, [][]byte{nil, nil}); !errors.Is(e, ErrClosed) {
		t.Fatalf("after Close: %v", e)
	}
}

func TestScratchRetention(t *testing.T) {
	re := mustCompile(t, "^(a)+$", CompileOptions{})
	for _, n := range []int{1, 512, 513, 32000, 1} {
		if ok, e := re.Match(bytes.Repeat([]byte("a"), n)); !ok || e != nil {
			t.Fatal(n, e)
		}
		runtime.GC()
		slot := re.pool.slots[0].Load()
		if size := slot.frameBytes(); size > 64<<10 {
			t.Fatalf("after %d: %d bytes retained", n, size)
		}
	}
	runtime.KeepAlive(re)
}

func TestMatchOptionParity(t *testing.T) {
	cases := []struct {
		got  MatchOption
		want uint32
	}{
		{MatchAnchored, uint32(cP2LMOptAnchored())},
		{MatchNotBOL, uint32(cP2LMOptNotBOL())},
		{MatchNotEOL, uint32(cP2LMOptNotEOL())},
		{MatchNotEmpty, uint32(cP2LMOptNotEmpty())},
		{MatchNotEmptyAtStart, uint32(cP2LMOptNotEmptyAtStart())},
		{MatchEndAnchored, uint32(cP2LMOptEndAnchored())},
		{MatchNoUTFCheck, uint32(cP2LMOptNoUTFCheck())},
	}
	for i, c := range cases {
		if uint32(c.got) != c.want {
			t.Errorf("case %d: Go=%d C=%d", i, uint32(c.got), c.want)
		}
	}
}

func TestBooleanMatchNoAlloc(t *testing.T) {
	re := mustCompile(t, `\w+@\w+\.\w+`, CompileOptions{})
	input := []byte("contact me at test@example.com please")
	allocs := testing.AllocsPerRun(200, func() {
		ok, err := re.Match(input)
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v", ok, err)
		}
	})
	if allocs > 0 {
		t.Errorf("boolean Match allocated %.1f times/op, want 0", allocs)
	}
}
