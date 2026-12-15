package pcre2lite_test

import (
	"bufio"
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"testing"

	lib "github.com/VillanCh/go-pcre2-lite"
)

// The CI comparison runs this test twice, once against the original PCRE2
// interpreter and once against the Go port. Keep the trace human-readable so
// a diff identifies the exact pattern, subject, capture and resume position.
func TestBackendTrace(t *testing.T) {
	path := os.Getenv("PCRE2LITE_TRACE")
	if path == "" {
		t.Skip("run tools/gopcre/compare.sh to compare engines")
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	defer func() {
		if err := w.Flush(); err != nil {
			t.Error(err)
		}
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	compile := func(pattern string, opts lib.CompileOptions) *lib.Regexp {
		re, e := lib.Compile(pattern, opts)
		if e != nil {
			fmt.Fprintf(w, "compile %q %v\n", pattern, e)
			return nil
		}
		fmt.Fprintf(w, "compiled %q %t %d %q\n", pattern, re.UTF(), re.CaptureCount(), re.OrderedNames())
		return re
	}
	find := func(re *lib.Regexp, in []byte, start int, flags lib.MatchOption) {
		m, e := re.FindFrom(in, start, flags)
		fmt.Fprintf(w, "  %q %d %d %v", in, start, flags, e)
		if m != nil {
			fmt.Fprintf(w, " %v", m.Groups)
		}
		fmt.Fprintln(w)
	}
	reuse := func(re *lib.Regexp, in []byte, limit int) {
		spans, e := re.FindInto(nil, in, 0)
		idx, ie := re.FindAllIndexInto(nil, in, limit)
		n, ce := re.Count(in, limit)
		fmt.Fprintln(w, spans, e, idx, ie, n, ce)
	}
	for _, path := range []string{pcre2Output2Path, pcre2Output4Path} {
		for _, tc := range parsePCRECorpus(t, path) {
			if tc.skipPattern {
				continue
			}
			fmt.Fprintln(w, path, tc.line)
			re := compile(tc.body, tc.co)
			if re == nil {
				continue
			}
			for _, s := range tc.subjects {
				if !s.skip && s.expect != pcreExpectUnknown {
					find(re, []byte(pcreDecode(s.raw, tc.utf)), 0, s.opts)
				}
			}
			re.Close()
		}
	}
	// Include executions without explicit limits. These also exercise the
	// Go specialization of PCRE2 bytecode, including ordered alternatives,
	// auto-possessive runs, assert windows, capture output and UTF errors.
	for _, pattern := range []string{
		".", "(?s).", "^.$", "漢", "a|b|c", "(?:a|ab)c", "^(?:x+|汉+)$",
		"(?<key>[a-z]+)=(?<val>[0-9]+)", "(?<=token=)[a-f0-9]{16}(?=&|$)",
		"(?<=aa)ab", "a(?=b|c)", "\\Aabc\\z", "ab\\Z", "[a-z]{2}", "(a){2}", "a{2}b",
		"[a-z]++[a-z]", "(*UTF)汉", "(*CRLF).", "(*LIMIT_MATCH=1)x",
	} {
		for _, opts := range []lib.CompileOptions{{}, {UTF: true}, {UTF: true, UCP: true, DollarEndOnly: true}} {
			re := compile(pattern, opts)
			if re == nil {
				t.Fatal(pattern)
			}
			inputs := [][]byte{nil, []byte("a"), []byte("abc"), []byte("aaab"), []byte("x\n"), []byte("ab\n"), []byte("汉汉"), []byte("a=1,z=2"), []byte("token=abcdef0123456789&"), []byte("a\xff"), []byte("x\x00")}
			var data []byte
			var ends []int
			for _, in := range inputs {
				data = append(data, in...)
				ends = append(ends, len(data))
				find(re, in, 0, 0)
				find(re, in, len(in)/2, 0)
				find(re, in, len(in), 0)
				hit, e := re.Match(in)
				fmt.Fprintln(w, hit, e)
				reuse(re, in, -1)
				all, e := re.FindAll(in, -1)
				for _, m := range all {
					fmt.Fprint(w, m.Groups)
				}
				fmt.Fprintln(w, e)
			}
			hits, e := re.MatchRecords(nil, data, ends)
			fmt.Fprintln(w, hits, e)
			hits, e = re.MatchBatch(nil, inputs)
			fmt.Fprintln(w, hits, e)
			re.Close()
		}
	}
	for _, pattern := range []string{"^(a)+$", "(*LIMIT_HEAP=1)^(a)+$", "^(a|aa)+a$", "(*LIMIT_HEAP=128)^(a)+$", "^(a+?)\\1$"} {
		re := compile(pattern, lib.CompileOptions{})
		if re == nil {
			t.Fatal(pattern)
		}
		for _, size := range []int{1, 60, 511, 1024, 8192, 16384, 3} {
			reuse(re, bytes.Repeat([]byte("a"), size), -1)
		}
		re.Close()
	}
	rng := rand.New(rand.NewSource(1047))
	for i := 0; i < 2000; i++ {
		pat, in := randomStressPattern(rng), []byte(randomStressInput(rng))
		opts := lib.CompileOptions{UTF: i&1 != 0, UCP: i&2 != 0, MatchLimit: 1000, DepthLimit: 100}
		re := compile(pat, opts)
		if re == nil {
			t.Fatalf("valid pattern %q", pat)
		}
		find(re, in, rng.Intn(len(in)+1), lib.MatchOption(rng.Intn(64)))
		reuse(re, in, 8)
		all, e := re.FindAll(in, 8)
		for _, m := range all {
			fmt.Fprint(w, m.Groups)
		}
		fmt.Fprintln(w, e)
		re.Close()
	}
}
