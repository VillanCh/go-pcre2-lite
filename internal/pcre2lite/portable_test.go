//go:build !cgo

package pcre2lite

import (
	"strings"
	"testing"
)

func TestGuestCacheAndClose(t *testing.T) {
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
	guests.Lock()
	defer guests.Unlock()
	if len(guests.idle) > maxIdleGuests || guests.idleBytes > maxIdleMemory {
		t.Fatal("idle pool grew without bound")
	}
	for _, g := range guests.idle {
		if len(g.programs) > 64 || g.callback != nil {
			t.Fatal("unexpected retained state")
		}
		for _, r := range patterns {
			if g.programs[r.key] != 0 {
				t.Fatal("closed program still cached")
			}
		}
	}
}

func TestGuestScanAfterGrowth(t *testing.T) {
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
