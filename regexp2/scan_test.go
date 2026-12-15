package regexp2

import (
	"reflect"
	"strings"
	"sync"
	"testing"

	lib "github.com/VillanCh/go-pcre2-lite/internal/pcre2lite"
)

func TestBoundedScans(t *testing.T) {
	re := MustCompile("汉|((((a))))", 0)
	defer re.Close()
	if err := re.SetMatchLimits(4, 0); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 1, 2, 255, 256, 257, 511, 512, 513} {
		input := strings.Repeat("汉", n) + "a"
		for _, limit := range []int{0, 1, 2, n, n + 1, -1} {
			want := n
			var wantErr error = lib.ErrMatchLimit
			if limit >= 0 && limit <= n {
				want, wantErr = limit, nil
			}
			got, e := re.FindAllByteIndex([]byte(input), limit)
			if len(got) != want || e != wantErr {
				t.Fatalf("n=%d limit=%d got %d %v", n, limit, len(got), e)
			}
			for i, p := range got {
				if p != [2]int{3 * i, 3*i + 3} {
					t.Fatalf("at %d: %v", i, p)
				}
			}
			count := 0
			fn, e := re.ReplaceFunc(input, func(m Match) string { count++; return "x" }, 0, limit)
			if count != want || e != wantErr {
				t.Fatalf("n=%d limit=%d replaced %d %v", n, limit, count, e)
			}
			rep, e := re.Replace(input, "x", 0, limit)
			if e != wantErr || rep != fn || (e == nil && limit != 0 && rep != strings.Repeat("x", want)+input[3*want:]) {
				t.Fatalf("n=%d limit=%d replaced %q %v", n, limit, rep, e)
			}
		}
	}
}

func TestByteIndexMatchesRuneScan(t *testing.T) {
	for _, tc := range [][2]string{
		{"(?:|x)", "x汉"}, {"(?=.)", "汉x"}, {"(?<x>a)\\1", "汉aaa"}, {"(?<=a)b", "ab汉"},
		{".", "\xff汉x"}, {"(?:)", ""}, {"(汉)?x", "汉xx"},
	} {
		re := MustCompile(tc[0], 0)
		input := strings.Repeat(tc[1], 300)
		var offsets []int
		for i := range input {
			offsets = append(offsets, i)
		}
		offsets = append(offsets, len(input))
		var want [][2]int
		m, err := re.FindStringMatch(input)
		for m != nil && err == nil {
			want = append(want, [2]int{offsets[m.Index], offsets[m.Index+m.Length]})
			m, err = re.FindNextMatch(m)
		}
		got, e := re.FindAllByteIndex([]byte(input), -1)
		if err != nil || e != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: %d vs %d, %v %v", tc[0], len(got), len(want), e, err)
		}
		re.Close()
	}
	re := MustCompile("x", 0)
	defer re.Close()
	const bad = "\xff汉x"
	if m, e := re.FindStringMatchStartingAt(bad, 4); e != nil || m == nil || m.Index != 2 || m.String() != "x" {
		t.Fatalf("%v %v", m, e)
	}
	if _, e := re.FindStringMatchStartingAt(bad, 2); e == nil {
		t.Fatal("accepted a mid-rune start")
	}
}

func TestScanKeepsProgram(t *testing.T) {
	re := MustCompile("(?<letter>a)", 0)
	defer re.Close()
	original := re.current.Load()
	if e := re.SetMatchLimits(0, 0); e != nil || re.current.Load() != original {
		t.Fatal("recompiled unchanged limits", e)
	}
	m, e := re.FindStringMatch(strings.Repeat("a", 600))
	for i := 0; i < 600; i++ {
		if e != nil || m == nil || m.Index != i {
			t.Fatalf("match %d: %v %v", i, m, e)
		}
		switch i {
		case 1:
			if e := re.SetMatchLimits(10000, 10000); e != nil {
				t.Fatal(e)
			}
		case 2:
			if e := re.UnmarshalText([]byte("(b)(c)")); e != nil {
				t.Fatal(e)
			}
			if e := re.UnmarshalText([]byte("(")); e == nil || re.String() != "(b)(c)" {
				t.Fatal("failed update changed program")
			}
			if ok, e := re.MatchString("bc"); !ok || e != nil {
				t.Fatal(ok, e)
			}
		}
		if g := m.GroupByName("letter"); m.GroupCount() != 2 || g == nil || g.String() != "a" || m.regex != original {
			t.Fatalf("changed metadata at %d", i)
		}
		m, e = re.FindNextMatch(m)
	}
	if m != nil || e != nil {
		t.Fatal(m, e)
	}
}

func TestConcurrentPrograms(t *testing.T) {
	re := MustCompile("(?<=(a))(?<letter>b)", ECMAScript)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 100; j++ {
				m, e := re.FindStringMatch("ab")
				if e != nil || m == nil || m.GroupByNumber(1).String() != "a" || m.GroupByName("letter").String() != "b" || re.GroupNumberFromName("letter") != 2 {
					t.Errorf("match %v %v", m, e)
					return
				}
			}
		}()
	}
	close(start)
	for i := 0; i < 100; i++ {
		if e := re.SetMatchLimits(uint32(1000+i%2), 1000); e != nil {
			t.Fatal(e)
		}
	}
	wg.Wait()
	if re.Close() != nil || re.Close() != nil {
		t.Fatal("Close failed")
	}
	if _, e := re.MatchString("ab"); e != lib.ErrClosed {
		t.Fatal("match after close", e)
	}
	if e := re.SetMatchLimits(0, 0); e != lib.ErrClosed {
		t.Fatal("updated closed program", e)
	}
	if e := re.UnmarshalText([]byte("a")); e != lib.ErrClosed {
		t.Fatal("reopened closed program", e)
	}
}

func TestFirstParticipatingDuplicate(t *testing.T) {
	for _, tc := range [][3]string{
		{"(?J)(?<v>a)|(?<v>b)", "a", "a"}, {"(?J)(?<v>a)|(?<v>b)", "b", "b"},
		{"(?J)(?<v>)(?<v>b)", "b", ""}, {"(?J)(?<v>a)(?<v>b)", "ab", "a"},
		{"(?J)(?<v>a)?(?<v>b)?c", "c", ""},
	} {
		re := MustCompile(tc[0], 0)
		m, e := re.FindStringMatch(tc[1])
		if m == nil || e != nil || m.GroupByName("v").String() != tc[2] || re.GroupNumberFromName("v") != 1 {
			t.Fatalf("group %q: %v %v", tc, m, e)
		}
		if s, e := re.Replace(tc[1], "<${v}>", 0, 1); e != nil || s != "<"+tc[2]+">" {
			t.Fatalf("replace %q: %s %v", tc, s, e)
		}
		re.Close()
	}
}

func TestECMAScriptAssertionBoundaries(t *testing.T) {
	check := func(pat, s string, want int, extra RegexOptions) {
		t.Helper()
		re := MustCompile(pat, ECMAScript|extra)
		defer re.Close()
		m, e := re.FindStringMatch(s)
		got := -1
		if m != nil {
			got = m.Index
		}
		if e != nil || got != want {
			t.Errorf("%q on %q flags %d: want %d got %d %v", pat, s, extra, want, got, e)
		}
	}
	check("(ab)(?<=\\1{2})", "abab", 2, 0)
	check("(ab)(?<=\\1{2})", "aab", -1, 0)
	check("(a)?b(?<=\\1*)", "b", 0, 0)
	check("(?<=\\x61)b", "ab", 1, 0)
	check("[^$]", "a", 0, 0)
	check("\\^\\$", "^$", 0, 0)
	for _, sep := range []string{"\r", "\n", "\r\n", "\u2028", "\u2029"} {
		n := len([]rune(sep))
		check("a$", "a"+sep, -1, 0)
		check("(?<=^a)b", sep+"ab", -1, 0)
		check("(?<=^a)b", sep+"ab", n+1, Multiline)
		check("(?<!^a)b", sep+"ab", -1, Multiline)
		check("^b", "a"+sep+"b", n+1, Multiline)
		check("a$", "a"+sep+"b", 0, Multiline)
	}
	re := MustCompile("(.)\\1(?<=\\1{2})", ECMAScript)
	defer re.Close()
	for i := 0; i < 3; i++ {
		got, e := re.Replace("汉汉bbcc汉汉", "<$1>", 0, -1)
		if e != nil || got != "<汉><b><c><汉>" {
			t.Fatal(got, e)
		}
	}
}

func TestLookbehindIndexOffsets(t *testing.T) {
	re := MustCompile("(.)\\1(?<=\\1{2})", ECMAScript)
	defer re.Close()
	for _, start := range []string{"a", "\xff", "甲", "汉"} {
		in := []byte(start + "汉汉bb")
		for _, limit := range []int{-1, 1, 2} {
			got, e := re.FindAllByteIndex(in, limit)
			want := [][2]int{{len(start), len(start) + 6}, {len(start) + 6, len(start) + 8}}
			if start == "汉" {
				// With three identical runes, the first pair starts at zero.
				want[0] = [2]int{0, 6}
			}
			if limit > 0 {
				want = want[:limit]
			}
			if e != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%q limit=%d: %v %v", start, limit, got, e)
			}
		}
	}
}
