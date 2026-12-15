package pcre2lite_test

import (
	"testing"

	lib "github.com/VillanCh/go-pcre2-lite"
)

// These paths must still run through the full interpreter. Keep them
// alongside the simpler boolean and scan workloads to expose regressions.
func BenchmarkInterpreter(b *testing.B) {
	for _, tc := range []struct {
		name, pattern, subject string
		limit                  uint32
	}{
		{"Backref", `^(?<word>[a-z]+):\k<word>$`, "pattern:pattern", 0},
		{"Unicode", `^\p{L}+[0-9]+$`, "上海αβ42", 0},
		{"Limited", `(?<key>[a-z]+)=(?<val>[0-9]+)`, "foo=123", 10000},
		{"Recursion", `^(\((?:[^()]++|(?1))*\))$`, "(abc(def)ghi)", 0},
	} {
		b.Run(tc.name+"/"+lib.Backend, func(b *testing.B) {
			re := lib.MustCompile(tc.pattern, lib.CompileOptions{UTF: true, UCP: true, MatchLimit: tc.limit})
			defer re.Close()
			in := []byte(tc.subject)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if ok, e := re.Match(in); !ok || e != nil {
					b.Fatal(ok, e)
				}
			}
		})
	}
}
