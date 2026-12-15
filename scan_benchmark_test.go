package pcre2lite_test

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"

	lib "github.com/VillanCh/go-pcre2-lite"
	p2 "github.com/VillanCh/go-pcre2-lite/regexp2"
)

// Include a per-worker baseline to distinguish pool contention from the cost
// of crossing into C. Use -cpu=1,4,8,16 for the scaling curve.
func BenchmarkParallel(b *testing.B) {
	for _, shared := range []bool{true, false} {
		b.Run(fmt.Sprintf("Shared%t", shared), func(b *testing.B) {
			re := lib.MustCompile("x", lib.CompileOptions{})
			defer re.Close()
			input := []byte("x")
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				q := re
				if !shared {
					q = lib.MustCompile("x", lib.CompileOptions{})
					defer q.Close()
				}
				for pb.Next() {
					if ok, e := q.Match(input); !ok || e != nil {
						b.Error(ok, e)
						return
					}
				}
			})
		})
	}
}

func measureCalls(b *testing.B, records int, fn func()) {
	fn() // warm the scratch cache
	b.ReportAllocs()
	b.ResetTimer()
	before := runtime.NumCgoCall()
	for i := 0; i < b.N; i++ {
		fn()
	}
	calls := runtime.NumCgoCall() - before
	b.StopTimer()
	b.ReportMetric(float64(calls)/float64(b.N), "cgo/op")
	if records > 0 {
		b.ReportMetric(float64(records)*float64(b.N)/b.Elapsed().Seconds(), "records/s")
	}
}

func BenchmarkMatchBatch(b *testing.B) {
	re := lib.MustCompile("^(?:x+|汉+)$", lib.CompileOptions{UTF: true})
	defer re.Close()
	for _, n := range []int{1, 8, 64, 256, 1024} {
		for _, kind := range []string{"hit", "miss", "sparse", "mixed", "unicode"} {
			inputs := make([][]byte, n)
			for i := range inputs {
				input := "x"
				switch kind {
				case "miss":
					input = "y"
				case "sparse":
					if i%16 != 0 {
						input = "y"
					}
				case "mixed":
					if i%8 == 0 {
						input = strings.Repeat("x", 1024)
					}
				case "unicode":
					input = "汉汉"
				}
				inputs[i] = []byte(input)
			}
			dst := make([]bool, n)
			b.Run(fmt.Sprintf("%s/%d/loop", kind, n), func(b *testing.B) {
				measureCalls(b, n, func() {
					for i, record := range inputs {
						ok, e := re.Match(record)
						if e != nil {
							b.Fatal(e)
						}
						dst[i] = ok
					}
				})
			})
			b.Run(fmt.Sprintf("%s/%d/batch", kind, n), func(b *testing.B) {
				measureCalls(b, n, func() {
					got, e := re.MatchBatch(dst, inputs)
					if e != nil || len(got) != n {
						b.Fatal(len(got), e)
					}
				})
			})
		}
	}
}

func BenchmarkScan(b *testing.B) {
	for _, n := range []int{670, 30000, 120000, 480000} {
		input := bytes.Repeat([]byte("x"), n)
		b.Run(fmt.Sprintf("UTF/%d", n), func(b *testing.B) {
			re := lib.MustCompile(".", lib.CompileOptions{UTF: true})
			defer re.Close()
			b.SetBytes(int64(n))
			measureCalls(b, 0, func() {
				got, e := re.FindAll(input, -1)
				if len(got) != n || e != nil {
					b.Fatal(len(got), e)
				}
			})
		})
	}
	input := bytes.Repeat([]byte("x"), 30000)
	for _, groups := range []int{0, 16, 64, 256} {
		b.Run(fmt.Sprintf("MissGroups%d", groups), func(b *testing.B) {
			re := lib.MustCompile(strings.Repeat("()", groups)+"z", lib.CompileOptions{UTF: true})
			defer re.Close()
			measureCalls(b, 0, func() {
				got, e := re.FindAll(input[:1], -1)
				if len(got) != 0 || e != nil {
					b.Fatal(len(got), e)
				}
			})
		})
		if groups > 16 {
			continue
		}
		for _, limit := range []int{1, 2, 255, 256, 257, -1} {
			b.Run(fmt.Sprintf("IndexGroups%d/%d", groups, limit), func(b *testing.B) {
				re := p2.MustCompile(strings.Repeat("()", groups)+".", 0)
				defer re.Close()
				want := limit
				if want < 0 {
					want = len(input)
				}
				measureCalls(b, 0, func() {
					got, e := re.FindAllByteIndex(input, limit)
					if len(got) != want || e != nil {
						b.Fatal(len(got), e)
					}
				})
			})
		}
	}
}

func BenchmarkCompileAndReuse(b *testing.B) {
	pat := "(?<key>[a-z]+)=(?<val>[0-9]+)"
	opts := lib.CompileOptions{UTF: true, UCP: true}
	re := lib.MustCompile(pat, opts)
	defer re.Close()
	rx := p2.MustCompile(pat, 0)
	defer rx.Close()
	input := []byte("foo=123")
	for _, tc := range []struct {
		name string
		run  func() bool
	}{
		{"CompileClose", func() bool { return lib.MustCompile(pat, opts).Close() == nil }},
		{"Match", func() bool { ok, e := re.Match(input); return ok && e == nil }},
		{"Find", func() bool { m, e := re.Find(input, 0); return m != nil && e == nil }},
		{"FindMiss", func() bool { m, e := re.Find(input, len(input)); return m == nil && e == nil }},
		{"SetLimitsSame", func() bool { return rx.SetMatchLimits(10000, 10000) == nil }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			measureCalls(b, 0, func() {
				if !tc.run() {
					b.Fatal("unexpected result")
				}
			})
		})
	}
}

func BenchmarkCompatScan(b *testing.B) {
	s := strings.Repeat("汉", 2048)
	input := []byte(s)
	for _, pattern := range []string{"z", "(?<=汉)汉", "(汉)(?<=\\1)"} {
		re := p2.MustCompile(pattern, p2.ECMAScript)
		b.Run(pattern+"/first", func(b *testing.B) {
			measureCalls(b, 0, func() {
				m, e := re.FindStringMatch(s)
				if e != nil || (m == nil) != (pattern == "z") {
					b.Fatal(m, e)
				}
			})
		})
		b.Run(pattern+"/all", func(b *testing.B) {
			measureCalls(b, 0, func() {
				if _, e := re.FindAllByteIndex(input, -1); e != nil {
					b.Fatal(e)
				}
			})
		})
		b.Run(pattern+"/replace", func(b *testing.B) {
			measureCalls(b, 0, func() {
				if _, e := re.Replace(s, "x", 0, -1); e != nil {
					b.Fatal(e)
				}
			})
		})
		re.Close()
	}
}
