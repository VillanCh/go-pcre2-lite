package pcre2lite_test

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	lib "github.com/VillanCh/go-pcre2-lite"
	compat "github.com/VillanCh/go-pcre2-lite/regexp2"
)

type batchMatcher interface {
	MatchRecords([]bool, []byte, []int) ([]bool, error)
	MatchBatch([]bool, [][]byte) ([]bool, error)
}

func TestRecordParity(t *testing.T) {
	for _, pat := range []string{"^$", "^x$", "(?<=x)y", "(.)\\1", "^汉+$", "\\x00", "^.$", "\\x{fffd}"} {
		low := lib.MustCompile(pat, lib.CompileOptions{UTF: true})
		rx := compat.MustCompile(pat, 0)
		var data []byte
		var inputs [][]byte
		var ends []int
		var want []bool
		for i := 0; i < 2051; i++ {
			record := []byte([]string{"x", "y", "xy", "汉汉", "", "xx", "\x00", "x\x00y"}[i%8])
			data = append(data, record...)
			ends = append(ends, len(data))
			inputs = append(inputs, record)
			ok, e := rx.MatchBytes(record)
			if e != nil {
				t.Fatal(e)
			}
			want = append(want, ok)
		}
		for _, m := range []batchMatcher{low, rx} {
			dst := make([]bool, 0, len(ends))
			got, e := m.MatchRecords(dst, append(data, 'x'), ends)
			if e != nil || !reflect.DeepEqual(got, want) || &got[0] != &dst[:1][0] {
				t.Fatalf("records %q: %v (%d)", pat, e, len(got))
			}
			bat, e := m.MatchBatch(dst, inputs)
			if e != nil || !reflect.DeepEqual(bat, want) {
				t.Fatalf("batch %q: %v", pat, e)
			}
			if empty, e := m.MatchRecords(got, nil, nil); len(empty) != 0 || e != nil {
				t.Fatal(empty, e)
			}
			for _, bad := range []int{-1, 0, len(data) + 1} {
				got, e := m.MatchRecords(nil, data, []int{1, bad})
				if !errors.Is(e, lib.ErrBadOffset) || len(got) != 1 {
					t.Fatal(got, e)
				}
			}
			bad := append([]int(nil), ends...)
			bad[1024] = 0
			got, e = m.MatchRecords(nil, data, bad)
			if len(got) != 1024 || e != lib.ErrBadOffset {
				t.Fatal(len(got), e)
			}
		}
		low.Close()
		rx.Close()
	}
}

func TestRecordErrorsAndNormalization(t *testing.T) {
	data := []byte("x\xff汉\x00")
	ends := []int{1, 2, 5, 6}
	re := lib.MustCompile(".", lib.CompileOptions{UTF: true})
	defer re.Close()
	if got, e := re.MatchRecords(nil, data, ends); len(got) != 1 || e != lib.ErrBadUTF {
		t.Fatal(got, e)
	}
	rx := compat.MustCompile("^.$", 0)
	defer rx.Close()
	got, e := rx.MatchRecords(nil, data, ends)
	if e != nil || !reflect.DeepEqual(got, []bool{true, true, true, true}) {
		t.Fatal(got, e)
	}
	got, e = rx.MatchBatch(nil, [][]byte{data[:1], data[1:2], nil, data[1:2], data[2:5]})
	if e != nil || !reflect.DeepEqual(got, []bool{true, true, false, true, true}) {
		t.Fatal(got, e)
	}
	// Split a code point: each malformed fragment is normalized independently.
	if got, e = rx.MatchRecords(nil, []byte("汉"), []int{1, 3}); e != nil || !reflect.DeepEqual(got, []bool{true, false}) {
		t.Fatal(got, e)
	}
	q := lib.MustCompile("x|((((a))))", lib.CompileOptions{MatchLimit: 4})
	defer q.Close()
	if got, e = q.MatchRecords(nil, []byte("xa"), []int{1, 2, -1}); len(got) != 1 || e != lib.ErrMatchLimit {
		t.Fatal(got, e)
	}
	if e = q.Close(); e != nil {
		t.Fatal(e)
	}
	if got, e = q.MatchRecords(nil, data, ends); len(got) != 0 || e != lib.ErrClosed {
		t.Fatal(got, e)
	}
}

func TestCompatRecordCallbacksAndReuse(t *testing.T) {
	re := compat.MustCompile("(?<=(汉))\\1", compat.ECMAScript)
	defer re.Close()
	in := []byte("汉汉汉汉")
	got, e := re.MatchRecords(nil, in, []int{3, 6, 12})
	if e != nil || !reflect.DeepEqual(got, []bool{false, false, true}) {
		t.Fatal(got, e)
	}
	got, e = re.MatchBatch(got, [][]byte{in[:3], in[3:6], in[6:]})
	if e != nil || !reflect.DeepEqual(got, []bool{false, false, true}) {
		t.Fatal(got, e)
	}
	for _, pattern := range []string{"(?<=汉)汉", "(?=.)", "(.)\\1"} {
		q := compat.MustCompile(pattern, 0)
		b := bytes.Repeat([]byte("汉"), 1030)
		dst := make([][2]int, 1, len(b)+1)
		for _, input := range [][]byte{b, []byte("\xff汉汉"), nil} {
			for _, n := range []int{0, 1, 255, 256, 257, -1} {
				x, e := q.FindAllByteIndexInto(dst, input, n)
				y, e2 := q.FindAllByteIndex(input, n)
				if e != e2 || len(x) != len(y) || (len(x) > 0 && (!reflect.DeepEqual(x, y) || &x[0] != &dst[0])) {
					t.Fatal(pattern, n, e, e2)
				}
			}
		}
		q.Close()
	}
}

func TestBatchDuringReconfiguration(t *testing.T) {
	re := compat.MustCompile("x", 0)
	defer re.Close()
	const n = 2050
	data := []byte(strings.Repeat("x", n))
	ends := make([]int, n)
	for i := range ends {
		ends[i] = i + 1
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dst := make([]bool, n)
			for i := 0; i < 8; i++ {
				got, e := re.MatchRecords(dst, data, ends)
				if e != nil || len(got) != n {
					t.Error(e, len(got))
					return
				}
				for _, v := range got {
					if v != got[0] {
						t.Error("mixed programs")
						return
					}
				}
			}
		}()
	}
	for i := 0; i < 50; i++ {
		if e := re.UnmarshalText([]byte{"xy"[i%2]}); e != nil {
			t.Fatal(e)
		}
	}
	wg.Wait()
}
