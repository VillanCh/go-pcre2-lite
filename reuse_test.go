package pcre2lite_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	lib "github.com/VillanCh/go-pcre2-lite"
)

func TestFindInto(t *testing.T) {
	re := lib.MustCompile("(?<key>[a-z]+)(?:=(汉))?", lib.CompileOptions{UTF: true})
	defer re.Close()
	input := []byte("abc=汉 x")
	dst := make([]lib.Span, 3)
	for _, start := range []int{-1, 1, 5, 7, len(input), len(input) + 1} {
		m, e := re.Find(input, start)
		got, err := re.FindInto(dst, input, start)
		var want []lib.Span
		if m != nil {
			want = m.Groups
		}
		if e != err || !slices.Equal(got, want) || cap(got) != cap(dst) || &got[:cap(got)][0] != &dst[0] {
			t.Fatalf("start %d: %v %v, want %v %v with destination reused", start, got, err, want, e)
		}
	}
	got, err := re.FindInto(nil, input, 7)
	if err != nil || len(got) != 3 || !got[2].IsUnset() {
		t.Fatal(got, err)
	}
	re.Close()
	if out, e := re.FindInto(dst, input, 0); len(out) != 0 || e != lib.ErrClosed {
		t.Fatal(out, e)
	}
	if out, e := re.FindAllIndexInto(nil, input, -1); len(out) != 0 || e != lib.ErrClosed {
		t.Fatal(out, e)
	}
	if n, e := re.Count(input, 0); n != 0 || e != nil {
		t.Fatal(n, e)
	}
	if n, e := re.Count(input, 1); n != 0 || e != lib.ErrClosed {
		t.Fatal(n, e)
	}
}

func TestIndexCount(t *testing.T) {
	for _, tc := range []struct{ pattern, input string }{
		{"(?:|x)", "x"}, {"", ""}, {"(*CRLF)(?m)^", "x\r\ny\r\n"},
		{"(*UTF)\\C", "x汉"}, {"(*UTF).", "abc\xff"}, {"a\\Kb", "ab\x00ab"},
		{"(?<key>[a-z]+)=(?<val>[0-9]+)", "x=1 y=22"}, {"(*UTF)(?:|汉)", "汉汉"},
		{"(?:|x)", string(bytes.Repeat([]byte("x"), 512))},
	} {
		re := lib.MustCompile(tc.pattern, lib.CompileOptions{})
		dst := make([][2]int, 1025)
		for _, limit := range []int{-1, 0, 1, 2, 255, 256, 257, 512, 513} {
			b := []byte(tc.input)
			all, e := re.FindAll(b, limit)
			got, err := re.FindAllIndexInto(dst, b, limit)
			n, ce := re.Count(b, limit)
			if err != e || ce != e || len(got) != len(all) || n != len(all) || cap(got) != cap(dst) || &got[:cap(got)][0] != &dst[0] {
				t.Fatalf("%q limit=%d: got %d/%d %v/%v, want %d %v with destination reused", tc.pattern, limit, len(got), n, err, ce, len(all), e)
			}
			for i, m := range all {
				want := m.Groups[0]
				if got[i] != [2]int{want.Start, want.End} {
					t.Fatalf("%q match %d: %v vs %v", tc.pattern, i, got[i], want)
				}
			}
			if limit < 0 && tc.input == "x" && !slices.Equal(got, [][2]int{{0, 0}, {0, 1}, {1, 1}}) {
				t.Fatal(got)
			}
		}
		re.Close()
	}
}

func TestCountLargeUTF(t *testing.T) {
	input := bytes.Repeat([]byte("汉x\n"), 10000)
	for pattern, want := range map[string]int{".": 20000, "(?s).": 30000, "汉": 10000, "z": 0} {
		re := lib.MustCompile(pattern, lib.CompileOptions{UTF: true})
		if n, e := re.Count(input, -1); n != want || e != nil {
			t.Fatal(pattern, n, e)
		}
		if n, e := re.Count(append(input, 0xff), -1); n != 0 || e != lib.ErrBadUTF {
			t.Fatal(pattern, n, e)
		}
		re.Close()
	}
}

func TestHeapLimitIsolation(t *testing.T) {
	plain := lib.MustCompile("^(a)+$", lib.CompileOptions{})
	defer plain.Close()
	limited := lib.MustCompile("(*LIMIT_HEAP=1)^(a)+$", lib.CompileOptions{})
	defer limited.Close()
	for _, size := range []int{60, 8192, 60} {
		input := bytes.Repeat([]byte("a"), size)
		if ok, e := plain.Match(input); !ok || e != nil {
			t.Fatal(ok, e)
		}
		var me *lib.MatchError
		if ok, e := limited.Match(input); ok || !errors.As(e, &me) || me.Code != -63 {
			t.Fatalf("length %d: %v %v", size, ok, e)
		}
		if ok, e := limited.Match(input[:1]); !ok || e != nil {
			t.Fatal(ok, e)
		}
	}
}
