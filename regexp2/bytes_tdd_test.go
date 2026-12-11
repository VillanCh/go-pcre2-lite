package regexp2

import (
	"reflect"
	"strings"
	"testing"
)

func oracleFindAllByteIndex(t *testing.T, re *Regexp, b []byte, n int) ([][2]int, error) {
	t.Helper()
	if n == 0 {
		return nil, nil
	}
	s := string(b)
	m, err := re.FindStringMatch(s)
	if err != nil || m == nil {
		return nil, err
	}
	offsets := make([]int, 0, len(s)+1)
	for bi := range s {
		offsets = append(offsets, bi)
	}
	offsets = append(offsets, len(s))
	var out [][2]int
	for m != nil && (n < 0 || len(out) < n) {
		out = append(out, [2]int{offsets[m.Index], offsets[m.Index+m.Length]})
		if n > 0 && len(out) >= n {
			break
		}
		m, err = re.FindNextMatch(m)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func TestTDD_MatchBytesAndFindAllByteIndexParity(t *testing.T) {
	patterns := []struct {
		expr string
		opt  RegexOptions
	}{
		{`(?<=prefix=)[\w.-]+(?=&|$)`, None},
		{`(?<word>\p{Han}+)-\k<word>`, None},
		{`foo\Kbar`, None},
		{`x*`, None},
		{`x*|a`, None},
		{`(?<=(?:ab|cd)+)ef`, ECMAScript},
		{`\x{FFFD}+`, None},
	}

	inputs := [][]byte{
		nil,
		[]byte(""),
		[]byte("prefix=alpha_1&other=2&prefix=beta.2"),
		[]byte("测试-测试 and 你好-你好 and 世界-不同"),
		[]byte("foobar foo_bar foobar"),
		[]byte("axbxxa"),
		[]byte("cdabef xx cdef"),
		{0x80, 'p', 'r', 'e', 'f', 'i', 'x', '=', 'o', 'k', 0xff, 0xfe, 'a'},
		[]byte(strings.Repeat("prefix=tok123&", 300)),
	}

	for _, tc := range patterns {
		re, err := Compile(tc.expr, tc.opt)
		if err != nil {
			t.Fatalf("Compile(%q): %v", tc.expr, err)
		}
		for idx, in := range inputs {
			wantOK, wantErr := re.MatchString(string(in))
			gotOK, gotErr := re.MatchBytes(in)
			if gotOK != wantOK || (gotErr != nil) != (wantErr != nil) {
				t.Fatalf("MatchBytes(%q, in[%d]): got (%v, %v), want (%v, %v)", tc.expr, idx, gotOK, gotErr, wantOK, wantErr)
			}

			for _, lim := range []int{0, 1, 2, 5, -1} {
				wantSpans, wantFErr := oracleFindAllByteIndex(t, re, in, lim)
				gotSpans, gotFErr := re.FindAllByteIndex(in, lim)
				if (gotFErr != nil) != (wantFErr != nil) || !reflect.DeepEqual(gotSpans, wantSpans) {
					t.Fatalf("FindAllByteIndex(%q, in[%d], n=%d): got (%v, %v), want (%v, %v)",
						tc.expr, idx, lim, gotSpans, gotFErr, wantSpans, wantFErr)
				}
			}
		}
	}
}

func TestTDD_MatchBytesZeroAlloc(t *testing.T) {
	re := MustCompile(`(?<=token=)[a-f0-9]{16}(?=&|$)`, None)
	payload := []byte("user=guest&token=0123456789abcdef&role=viewer")

	// Warm scratch pool
	if ok, err := re.MatchBytes(payload); err != nil || !ok {
		t.Fatalf("warmup MatchBytes=(%v, %v), want (true, nil)", ok, err)
	}

	allocs := testing.AllocsPerRun(200, func() {
		ok, err := re.MatchBytes(payload)
		if err != nil || !ok {
			t.Fatalf("MatchBytes=(%v, %v)", ok, err)
		}
	})
	if allocs != 0 {
		t.Fatalf("MatchBytes allocated %.2f objects/op on valid UTF-8 []byte, want 0", allocs)
	}
}
