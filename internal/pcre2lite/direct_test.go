//go:build !cgo

package pcre2lite

import (
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestDirectVsInterpreter(t *testing.T) {
	patterns := []string{
		"abc", ".", "(?s).", "x+", "汉+", "(?:a|ab)c", "a|b|c", "^(?:a|aa|b)$", "^(?:x+|汉+)$",
		"(?<key>[a-z]+)=(?<val>[0-9]+)", "(?<a>(a)b)(?<b>c)", "(a){2}", "(?<=汉)汉",
		"(?<=token=)[a-f0-9]{16}(?=&|$)", "(?<=ab)a(?=bc)", "(?<=aa)ab",
		"(?=a)a", "a(?=b|c)", "a(?=b)", "[a-z]{3}", "[a-z]++[a-z]", "[a-z]+=[0-9]+",
		"\\Aabc\\z", "ab\\Z", "a{3}b", "[\\x00-\\x1f]+", "[\\x80-\\xff]+", "(*UTF)汉", "a\\x00b",
	}
	samples := []string{
		"", "a", "a\n", "ab", "abc", "aabc", "aaaabc", "ababc", "abc\n", "xxxxx", "xxxy", "汉汉", "e\u0301\n",
		"a\x00b", "a\xff", "\xffx", "12abc=123", "a=v,a=23", "token=abcdef0123456789&", "token=abcdef0123456789\n",
		"token=abcdef0123456789!token=abcdef0123456789", "token=abc", "token=abcdef0123456789!",
		strings.Repeat("a", 64) + "=X", strings.Repeat("x", 128) + "\n",
	}
	rng := rand.New(rand.NewSource(1047))
	alphabet := []rune("aaaabbbcxx汉=12é\x00\n")
	for i := 0; i < 50; i++ {
		runes := make([]rune, rng.Intn(22))
		for j := range runes {
			runes[j] = alphabet[rng.Intn(len(alphabet))]
		}
		samples = append(samples, string(runes))
	}
	for _, opts := range []CompileOptions{{}, {UTF: true, UCP: true}, {UTF: true, DollarEndOnly: true}} {
		for _, pattern := range patterns {
			r := mustCompile(t, pattern, opts)
			ref := mustCompile(t, pattern, opts)
			ref.direct.Store(nil)
			if r.direct.Load() == nil {
				continue
			}
			for _, txt := range samples {
				in := []byte(txt)
				got, e := r.Match(in)
				want, err := ref.Match(in)
				if got != want || e != err {
					t.Fatalf("%q %+v %q Match: %v %v vs %v %v", pattern, opts, in, got, e, want, err)
				}
				for _, start := range []int{0, len(in) / 2, len(in)} {
					m, e := r.Find(in, start)
					exp, err := ref.Find(in, start)
					if !reflect.DeepEqual(m, exp) || e != err {
						t.Fatalf("%q %+v %q @%d: %v %v vs %v %v", pattern, opts, in, start, m, e, exp, err)
					}
				}
			}
		}
	}
}

func TestDirectDispatch(t *testing.T) {
	for _, pattern := range []string{".", "汉", "^(?:x+|汉+)$", "(?<=token=)[a-f0-9]{16}(?=&|$)", "(?<key>[a-z]+)=(?<val>[0-9]+)"} {
		re := mustCompile(t, pattern, CompileOptions{UTF: true})
		if re.direct.Load() == nil {
			t.Fatalf("expected direct program for %q", pattern)
		}
		for _, input := range []string{"", "x", "x\n", "汉", "a=12", "token=abcdef0123456789&"} {
			if rc := re.direct.Load().match([]byte(input), 0, 0, nil); rc < 0 {
				t.Fatal(pattern, input, rc)
			}
		}
	}
	for _, p := range []string{"a*", "(?:a|b)(?:a|b)", "(?i)foo", "(*CRLF).", "(?C)x", "(*LIMIT_MATCH=1)a", "(*LIMIT_DEPTH=1)a", "(*LIMIT_HEAP=1)a", "\\C", "(?<a>.)\\1", "(?=x)x", "(?:ab)+", "[a-z]+[a-z]", strings.Repeat("ab", 500)} {
		if mustCompile(t, p, CompileOptions{UTF: true}).direct.Load() != nil {
			t.Fatalf("expected interpreter for %q", p)
		}
	}
	for _, opts := range []CompileOptions{{MatchLimit: 1}, {DepthLimit: 1}, {Anchored: true}, {EndAnchored: true}, {FirstLine: true}} {
		if mustCompile(t, "x", opts).direct.Load() != nil {
			t.Fatal(opts)
		}
	}
	re := mustCompile(t, "^x$", CompileOptions{})
	if ok, e := re.MatchOpts([]byte("x"), MatchNotBOL); ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := re.MatchOpts([]byte("x"), MatchNotEOL); ok || e != nil {
		t.Fatal(ok, e)
	}
}

func TestDirectScans(t *testing.T) {
	for _, p := range []string{".", "(?s).", "汉", "a", "\\x00"} {
		for _, opts := range []CompileOptions{{UTF: true}, {}} {
			re := mustCompile(t, p, opts)
			ref := mustCompile(t, p, opts)
			ref.direct.Store(nil)
			for _, s := range []string{strings.Repeat("a汉\x00\n", 1500), "a\xff", "a", ""} {
				for _, limit := range []int{-1, 1, 512, 513} {
					got, e := re.FindAll([]byte(s), limit)
					want, err := ref.FindAll([]byte(s), limit)
					if e != err || !reflect.DeepEqual(got, want) {
						t.Fatalf("scan %q %+v %d %d: %d %v vs %d %v", p, opts, len(s), limit, len(got), e, len(want), err)
					}
				}
			}
		}
	}
}

func TestDirectConcurrentClose(t *testing.T) {
	r := mustCompile(t, "^(?:x+|汉+)$", CompileOptions{UTF: true})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if ok, e := r.MatchString("汉"); e == ErrClosed {
					return
				} else if !ok || e != nil {
					t.Error(ok, e)
					return
				}
			}
		}()
	}
	r.Close()
	wg.Wait()
	if r.direct.Load() != nil {
		t.Fatal("closed pattern retained its plan")
	}
	if _, e := r.MatchString("x"); e != ErrClosed {
		t.Fatal(e)
	}
}

func TestDirectDenseScan(t *testing.T) {
	in := []byte(strings.Repeat("a汉\n", 20000))
	for pattern, want := range map[string]int{".": 40000, "(?s).": 60000, "汉": 20000} {
		re := mustCompile(t, pattern, CompileOptions{UTF: true})
		got, err := re.FindAll(in, -1)
		if err != nil || len(got) != want || cap(got) != want {
			t.Fatalf("%q count/cap %d/%d, want %d, error %v", pattern, len(got), cap(got), want, err)
		}
		idx, err := ValidUTFIndices(re, nil, in, -1)
		if err != nil || len(idx) != want || cap(idx) != want {
			t.Fatalf("%q indices count/cap %d/%d, want %d, error %v", pattern, len(idx), cap(idx), want, err)
		}
		for i, m := range got {
			if idx[i] != [2]int{m.Groups[0].Start, m.Groups[0].End} {
				t.Fatalf("%q mismatch at %d", pattern, i)
			}
		}
		short, err := re.FindAll(in, 3)
		if err != nil || len(short) != 3 || cap(short) != 3 {
			t.Fatalf("bounded scan %d/%d %v", len(short), cap(short), err)
		}
	}
}

func TestDirectRepeatedSearch(t *testing.T) {
	for _, tc := range [][2]string{
		{"(?<key>[a-z]+)=(?<val>[0-9]+)", "foo=1 xyz=abc bar=345 "},
		{"(?<=token=)[a-f0-9]{16}(?=&|$)", "token=abcdef0123456789&"},
		{"(?<=汉)汉", "汉汉汉汉 "},
		{"(?:a|ab)c", "abc ac "},
		{"[a-z]++[a-z]", "foo xyz "},
		{"^(?:abc|ab)", "abc "},
		{"a(?=b|c)", "abaca "},
		{"a{3}b", "aaab aaaaab "},
	} {
		opts := CompileOptions{UTF: true}
		q := mustCompile(t, tc[0], opts)
		ref := mustCompile(t, tc[0], opts)
		ref.direct.Store(nil)
		input := []byte(strings.Repeat(tc[1], 600))
		for _, limit := range []int{1, 255, 256, 257, -1} {
			got, e := q.FindAll(input, limit)
			want, err := ref.FindAll(input, limit)
			if e != err || !reflect.DeepEqual(got, want) {
				t.Fatalf("%q [%d] scan: %d %v vs %d %v", tc[0], limit, len(got), e, len(want), err)
			}
			a, e := ValidUTFIndices(q, nil, input, limit)
			b, err := ValidUTFIndices(ref, nil, input, limit)
			if e != err || !reflect.DeepEqual(a, b) {
				t.Fatalf("%q [%d] indices: %d %v vs %d %v", tc[0], limit, len(a), e, len(b), err)
			}
		}
	}
}
