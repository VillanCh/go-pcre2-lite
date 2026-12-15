package pcre2lite_test

import (
	"bytes"
	"testing"

	lib "github.com/VillanCh/go-pcre2-lite"
)

func BenchmarkReuse(b *testing.B) {
	opts := lib.CompileOptions{UTF: true, UCP: true}
	pair := lib.MustCompile("(?<key>[a-z]+)=(?<val>[0-9]+)", opts)
	defer pair.Close()
	input := []byte("foo=123")
	dot := lib.MustCompile(".", opts)
	defer dot.Close()
	dense := bytes.Repeat([]byte("x"), 480000)
	deep := lib.MustCompile("^(a)+$", opts)
	defer deep.Close()
	long := bytes.Repeat([]byte("a"), 8192)
	b.Run("Find", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			m, e := pair.Find(input, 0)
			if e != nil || m == nil || m.Groups[2].End != 7 {
				b.Fatal(m, e)
			}
		}
	})
	b.Run("FindInto", func(b *testing.B) {
		dst := make([]lib.Span, 0, 3)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			m, e := pair.FindInto(dst, input, 0)
			if e != nil || len(m) != 3 || m[2].End != 7 {
				b.Fatal(m, e)
			}
		}
	})
	b.Run("FindAll", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			m, e := dot.FindAll(dense, -1)
			if e != nil || len(m) != len(dense) || m[len(m)-1].Groups[0].End != len(dense) {
				b.Fatal(len(m), e)
			}
		}
	})
	b.Run("FindAllIndexInto", func(b *testing.B) {
		dst := make([][2]int, 0, len(dense))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			m, e := dot.FindAllIndexInto(dst, dense, -1)
			if e != nil || len(m) != len(dense) || m[len(m)-1][1] != len(dense) {
				b.Fatal(len(m), e)
			}
		}
	})
	b.Run("Count", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			n, e := dot.Count(dense, -1)
			if e != nil || n != len(dense) {
				b.Fatal(n, e)
			}
		}
	})
	b.Run("DeepWarm", func(b *testing.B) {
		if ok, e := deep.Match(long); e != nil || !ok {
			b.Fatal(ok, e)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if ok, e := deep.Match(long); e != nil || !ok {
				b.Fatal(ok, e)
			}
		}
	})
}

// Alternate capture counts on an interpreter-only path. One iteration
// is a pair of successful matches with the same subject.
func BenchmarkAlternateCaptures(b *testing.B) {
	opts := lib.CompileOptions{UTF: true, MatchLimit: 10000}
	a := lib.MustCompile("^([a-z]+)=([0-9]+)$", opts)
	defer a.Close()
	z := lib.MustCompile("^[a-z]+=[0-9]+$", opts)
	defer z.Close()
	input := []byte("foo=123")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ok, err := a.Match(input); err != nil || !ok {
			b.Fatal(ok, err)
		}
		if ok, err := z.Match(input); err != nil || !ok {
			b.Fatal(ok, err)
		}
	}
}
