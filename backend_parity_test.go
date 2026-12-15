package pcre2lite_test

import (
	"bufio"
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
	rng := rand.New(rand.NewSource(1047))
	for i := 0; i < 2000; i++ {
		pat, in := randomStressPattern(rng), []byte(randomStressInput(rng))
		opts := lib.CompileOptions{UTF: i&1 != 0, UCP: i&2 != 0, MatchLimit: 1000, DepthLimit: 100}
		re := compile(pat, opts)
		if re == nil {
			t.Fatalf("valid pattern %q", pat)
		}
		find(re, in, rng.Intn(len(in)+1), lib.MatchOption(rng.Intn(64)))
		all, e := re.FindAll(in, 8)
		for _, m := range all {
			fmt.Fprint(w, m.Groups)
		}
		fmt.Fprintln(w, e)
		re.Close()
	}
}
