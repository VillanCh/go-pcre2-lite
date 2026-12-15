package pcre2lite

import (
	"bytes"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestBatchPrefixBeforeError(t *testing.T) {
	re := mustCompile(t, "x|((((a))))", CompileOptions{MatchLimit: 4})
	for _, n := range []int{0, 1, 2, 255, 256, 257, 511, 512, 513} {
		b := append(bytes.Repeat([]byte("x"), n), 'a')
		for _, limit := range []int{0, 1, 2, 255, 256, 257, 513, n, -1} {
			got, err := re.FindAll(b, limit)
			want := n
			var wantErr error = ErrMatchLimit
			if limit >= 0 && limit <= n {
				want = limit
				wantErr = nil
			}
			if len(got) != want || err != wantErr {
				t.Fatalf("prefix=%d limit=%d: %d %v, want %d %v", n, limit, len(got), err, want, wantErr)
			}
			indices, ie := re.FindAllIndexInto(nil, b, limit)
			count, ce := re.Count(b, limit)
			if len(indices) != want || count != want || ie != wantErr || ce != wantErr {
				t.Fatalf("prefix=%d limit=%d: indices=%d %v, count=%d %v", n, limit, len(indices), ie, count, ce)
			}
			for i, m := range got {
				if m.Groups[0] != (Span{i, i + 1}) || !m.Groups[1].IsUnset() {
					t.Fatalf("bad match %d: %v", i, m.Groups)
				}
			}
		}
		it := re.NewIter(b, 0, 0)
		for i := 0; i < n; i++ {
			m := it.Next()
			if m == nil || m.Groups[0] != (Span{i, i + 1}) || it.Err() != nil {
				t.Fatalf("prefix=%d lost result %d: %v", n, i, it.Err())
			}
		}
		if it.Next() != nil || it.Err() != ErrMatchLimit {
			t.Fatalf("prefix=%d did not return terminal error: %v", n, it.Err())
		}
	}
}

func TestBatchUTFResume(t *testing.T) {
	for _, pat := range []string{".", "(*UTF)."} {
		re := mustCompile(t, pat, CompileOptions{UTF: pat == "."})
		if !re.UTF() {
			t.Fatalf("%q not recognized as UTF", pat)
		}
		input := []byte(strings.Repeat("汉", 513))
		it := re.NewIter(input, 3, 0)
		first := it.Next()
		if first == nil || it.opts&MatchNoUTFCheck == 0 {
			t.Fatal("missing UTF validation state")
		}
		for i := 2; i < 513; i++ {
			m := it.Next()
			if m == nil || m.Groups[0] != (Span{i * 3, i*3 + 3}) {
				t.Fatalf("at %d: %v", i, it.Err())
			}
		}
		if it.Next() != nil || it.Err() != nil || first.Groups[0] != (Span{3, 6}) {
			t.Fatalf("unstable iteration: %v", it.Err())
		}
		for _, start := range []int{1, 2} {
			bad := re.NewIter(input, start, 0)
			if bad.Next() != nil || bad.Err() != ErrBadUTF {
				t.Fatalf("start=%d: %v", start, bad.Err())
			}
		}
		if _, e := re.FindAll([]byte{'x', 0xff}, -1); e != ErrBadUTF {
			t.Fatalf("invalid UTF after valid scan: %v", e)
		}
	}
	re := mustCompile(t, `(*UTF)\C`, CompileOptions{})
	for _, n := range []int{0, 255, 256} {
		b := []byte(strings.Repeat("a", n) + "汉")
		ms, e := re.FindAll(b, -1)
		if len(ms) != n+1 || e != ErrBadUTF {
			t.Fatalf("prefix=%d got %d %v", n, len(ms), e)
		}
		if _, e = re.FindAll(b, n+1); e != nil {
			t.Fatalf("bounded prefix: %v", e)
		}
	}
}

func TestGlobalScanAgainstCheckedFind(t *testing.T) {
	for _, tc := range [][2]string{
		{`(?:|x)`, "x"}, {`(?<name>汉)?(a)`, "a汉a"}, {`(a)\1`, "aaa"},
		{`a\Kb`, "ab"}, {`\X`, "a\u0301😀🇨🇳"}, {`(*CRLF)(?=)`, "a\r\n"},
	} {
		re := mustCompile(t, tc[0], CompileOptions{UTF: true, UCP: true})
		b := []byte(strings.Repeat(tc[1], 513))
		got, err := re.FindAll(b, -1)
		if err != nil {
			t.Fatal(err)
		}
		it := re.NewIter(b, 0, 0)
		start := 0
		var opt MatchOption
		for i := 0; ; i++ {
			m, e := re.FindFrom(b, start, opt)
			if e != nil {
				t.Fatal(e)
			}
			next := it.Next()
			if m == nil {
				if i != len(got) || next != nil || it.Err() != nil {
					t.Fatalf("%q: inconsistent count %d, %d / %v", tc[0], i, len(got), it.Err())
				}
				break
			}
			if i >= len(got) || next == nil || !reflect.DeepEqual(m.Groups, got[i].Groups) || !reflect.DeepEqual(m.Groups, next.Groups) {
				t.Fatalf("%q match %d: wrong groups", tc[0], i)
			}
			start = m.Groups[0].End
			opt = 0
			if m.Groups[0].Len() == 0 {
				opt = MatchNotEmptyAtStart
			}
		}
	}
}

func TestMatchBatchIndependentSubjects(t *testing.T) {
	re := mustCompile(t, `^(?:|汉|a+|([bc])\1)$`, CompileOptions{UTF: true})
	var inputs [][]byte
	for i := 0; i < 80; i++ {
		inputs = append(inputs, nil, []byte("b"), []byte("b"), []byte("cc"), []byte("汉"), bytes.Repeat([]byte("a"), 512), bytes.Repeat([]byte("a"), 513))
	}
	dst := make([]bool, len(inputs))
	got, err := re.MatchBatch(dst, inputs)
	if err != nil || len(got) != len(inputs) || &got[0] != &dst[0] {
		t.Fatalf("len=%d, err=%v", len(got), err)
	}
	for i, b := range inputs {
		want, e := re.Match(b)
		if e != nil || got[i] != want {
			t.Fatalf("record %d: %v, want %v %v", i, got[i], want, e)
		}
	}
	if got, e := re.MatchBatch(dst, nil); len(got) != 0 || e != nil {
		t.Fatalf("empty batch: %v %v", got, e)
	}
	for _, at := range []int{0, 1, 63, 64, 65, 129} {
		bad := make([][]byte, 130)
		bad[at] = []byte{0xff}
		got, e := re.MatchBatch(nil, bad)
		if len(got) != at || e != ErrBadUTF {
			t.Fatalf("bad UTF at %d: %d %v", at, len(got), e)
		}
	}
}

func TestIterRechecksCallerOwnedBytes(t *testing.T) {
	re := mustCompile(t, ".", CompileOptions{UTF: true})
	input := bytes.Repeat([]byte("x"), 700)
	it := re.NewIter(input, 0, 0)
	for i := 0; i < findAllBatch; i++ {
		if it.Next() == nil {
			t.Fatal(i, it.Err())
		}
	}
	input[findAllBatch+1] = 0xff
	if it.Next() != nil || it.Err() != ErrBadUTF {
		t.Fatal("trusted modified subject", it.Err())
	}
}

func TestCaptureLifetimeAndBatchLimit(t *testing.T) {
	re := mustCompile(t, "x|((((a))))", CompileOptions{MatchLimit: 4})
	first, e := re.Find([]byte("x"), 0)
	if e != nil || first == nil {
		t.Fatal(e)
	}
	for _, at := range []int{0, 1, 63, 64, 65, 128} {
		inputs := make([][]byte, 130)
		for i := range inputs {
			inputs[i] = []byte("x")
		}
		inputs[at] = []byte("a")
		results, e := re.MatchBatch(nil, inputs)
		if len(results) != at || e != ErrMatchLimit {
			t.Fatalf("at %d: %v %v", at, results, e)
		}
		for _, ok := range results {
			if !ok {
				t.Fatal("lost successful result")
			}
		}
	}
	if _, e := re.Find([]byte(" x"), 0); e != nil {
		t.Fatal(e)
	}
	if first.Groups[0] != (Span{0, 1}) || first.GroupString(0) != "x" {
		t.Fatal("overwrote previous result")
	}
}

func TestStagedCaptureRollback(t *testing.T) {
	for _, reject := range []bool{true, false} {
		re := mustCompile(t, "^()(?:(?C1)z|(?C2)a)$", CompileOptions{UTF: true})
		seen := 0
		m, e := re.FindFromCallout([]byte("a"), 0, 0, func(b *CalloutBlock) int {
			seen++
			if s, ok := b.Capture(1); !ok || s != (Span{0, 0}) {
				t.Errorf("capture carried across branch: %v", s)
			}
			if b.Number == 1 {
				if !b.SetCapture(1, 0, 1) {
					t.Error("staging failed")
				}
				if reject {
					return 1
				}
			}
			return 0
		})
		if e != nil || m == nil || seen != 2 || m.Groups[1] != (Span{0, 0}) {
			t.Fatalf("reject=%v calls=%d match=%v err=%v", reject, seen, m, e)
		}
	}
}

func TestConcurrentReuse(t *testing.T) {
	re := MustCompile("^(a|b)+b$", CompileOptions{})
	defer re.Close()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dst := make([]Span, 2)
			indices := make([][2]int, 1)
			for _, n := range []int{12, 2048, 8192, 256, 1} {
				input := append(bytes.Repeat([]byte("a"), n), 'b')
				// The greedy capture initially consumes b and must roll back.
				got, e := re.FindInto(dst, input, 0)
				if e != nil || len(got) != 2 || got[1] != (Span{Start: n - 1, End: n}) {
					t.Errorf("%d: %v %v", n, got, e)
					return
				}
				pos, e := re.FindAllIndexInto(indices, input, -1)
				if e != nil || len(pos) != 1 || pos[0] != [2]int{0, n + 1} {
					t.Errorf("%d: %v %v", n, pos, e)
					return
				}
				if count, e := re.Count(input, -1); e != nil || count != 1 {
					t.Errorf("%d: %d %v", n, count, e)
					return
				}
			}
		}()
	}
	wg.Wait()
}
