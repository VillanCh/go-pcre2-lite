# go-pcre2-lite

[![CI](https://github.com/VillanCh/go-pcre2-lite/actions/workflows/ci.yml/badge.svg)](https://github.com/VillanCh/go-pcre2-lite/actions/workflows/ci.yml)
**English** · [简体中文](README.zh-CN.md) · [Migration guide](MIGRATION.md) · [Changelog](CHANGELOG.md)

Run **PCRE2 10.47** in Go with or without cgo. Both builds use the same 8-bit interpreter, Unicode tables and match limits. The library supports lookaround, backreferences, named captures and variable-length lookbehind. It ships without PCRE2 JIT and needs no system PCRE2 installation.

Since v0.3.0, builds with cgo disabled use a pure Go port of PCRE2. v0.2.0 used WebAssembly. For independent records, reuse a compiled pattern with `MatchRecords` or `MatchBatch`. The faster backend depends on the pattern and input. See [measurements](#measurements).

## Install

Go 1.22 or newer is required.

```sh
go get github.com/VillanCh/go-pcre2-lite@v0.3.1
```

| Build | Backend | What the application needs |
|---|---|---|
| `CGO_ENABLED=1` | `cgo` | A C99 compiler at build time. The vendored interpreter is linked into the application. |
| `CGO_ENABLED=0` | `go` | Go alone. The compiler, interpreter and Unicode tables are built directly from committed Go source. |

Read `pcre2.Backend` or `regexp2.Backend` to identify the selected build. `pcre2.Version()` includes the engine version. Both builds use only the Go standard library as Go dependencies. No VM, shared library or custom build tag is required.

## Pick an API

| Workload | Entry point |
|---|---|
| Test a string or byte slice | `MatchString`, low-level `Match`, or compatibility `MatchBytes` |
| Search one subject with captures | Low-level `Find`, `FindAll` or `NewIter` |
| Reuse capture storage for one hit | Low-level `FindInto(dst, input, start)` |
| Collect only whole-match offsets or a count | Low-level `FindAllIndexInto(dst, input, limit)` or `Count(input, limit)` |
| Test independent slices | `MatchBatch(dst, records)` in either package |
| Test records in a contiguous buffer | `MatchRecords(dst, data, ends)` in either package |
| Retrieve byte spans from one subject | `regexp2.Regexp.FindAllByteIndex` or `FindAllByteIndexInto` on a compiled expression |
| Use rune indices, template replacements or ECMAScript handling | The [regexp2 adapter](#regexp2-adapter) |

### Independent records

```go
package main

import (
    "fmt"
    "log"

    pcre2 "github.com/VillanCh/go-pcre2-lite"
)

func main() {
    re := pcre2.MustCompile(`(?<=id=)[0-9]+$`, pcre2.CompileOptions{
        UTF: true, MatchLimit: 100_000,
    })
    defer re.Close()

    data := []byte("id=42noneid=7")
    ends := []int{5, 9, 9, 13} // "id=42", "none", "", "id=7"
    dst := make([]bool, 0, len(ends))
    hits, err := re.MatchRecords(dst, data, ends)
    if err != nil {
        log.Fatalf("record %d: %v", len(hits), err)
    }
    fmt.Println(hits) // [true false false true]
}
```

Each end is an exclusive byte offset from the beginning of `data`. The first record starts at zero. Equal ends represent empty records. A decreasing or out-of-range end yields `ErrBadOffset`. Bytes after the last end are ignored. Anchors, lookbehind and captures stay within each record.

If records already live in separate slices, use `hits, err := re.MatchBatch(dst, records)` directly. Both methods reset `dst` to length zero and reuse its capacity. Results stay valid until the caller reuses that storage. On the first error they return the completed prefix, so `len(hits)` identifies the failed record. Keep working buffers private to each worker.

**For minirehs-style verification**, group candidate records by compiled expression. Preserve the mapping from candidate index to original record ID. Use `MatchRecords` when the upstream scanner already supplies contiguous data and end offsets, or `MatchBatch` for scattered candidates. For a single candidate, call `MatchBytes`. If locations are needed, pass the matching record to `FindAllByteIndexInto` and add its base offset to each returned span. A batch performs one expression against many subjects. It does not merge expression sets or change downstream dispatch automatically.

### Captures on one subject

```go
re := pcre2.MustCompile(`(?<key>\w+)=(?<value>\d+)`, pcre2.CompileOptions{UTF: true, UCP: true})
defer re.Close()
it := re.NewIter([]byte("x=1 y=22"), 0, 0)
for m := it.Next(); m != nil; m = it.Next() {
    fmt.Println(m.Groups[0], m.GroupString(2))
}
if err := it.Err(); err != nil {
    log.Fatal(err)
}
```

Low-level spans are half-open **byte** offsets. Unset groups use `SpanUnset`. Captured bytes alias the input, which must remain unchanged through iteration and while reading results. Public UTF iterators take a private snapshot on first refill to protect subsequent validation. `FindAll` validates once per scan and preserves PCRE2's global empty-match advancement. A positive limit bounds prefetch, zero returns no matches, and a negative limit requests all. Errors preserve completed matches.

### Reuse result storage

The low-level package adds three methods in v0.3.1. Pick the call that returns the data you need. Each call in this example performs its own search.

```go
re := pcre2.MustCompile(`([a-z]+)=([0-9]+)`, pcre2.CompileOptions{})
defer re.Close()
input := []byte("x=1 y=22")
groups := make([]pcre2.Span, 0, 3)
indices := make([][2]int, 0, 2)

groups, err := re.FindInto(groups, input, 0)
if err != nil {
    log.Fatal(err)
}
fmt.Println(groups) // [{0 3} {0 1} {2 3}]
indices, err = re.FindAllIndexInto(indices, input, -1)
if err != nil {
    log.Fatal(err)
}
fmt.Println(indices) // [[0 3] [4 8]]
n, err := re.Count(input, -1)
if err != nil {
    log.Fatal(err)
}
fmt.Println(n) // 2
```

Both `Into` methods write from `dst[:0]`. Keep the returned slice for the next call and give each goroutine its own buffer. These offsets do not retain the subject. `FindInto` returns zero spans on a miss or error. `Count` and `FindAllIndexInto` follow the limits, partial results on error and empty-match retry of `FindAll`. For example, `(?:|x)` on `x` returns three matches, `[0,0)`, `[0,1)` and `[1,1)`.

## regexp2 adapter

```go
import regexp2 "github.com/VillanCh/go-pcre2-lite/regexp2"

re := regexp2.MustCompile(`(?<word>\w+)`, regexp2.None)
defer re.Close()
m, err := re.FindStringMatch("汉字 example")
if err == nil && m != nil {
    fmt.Println(m.Index, m.Length, m.GroupByName("word").String()) // 0 2 汉字
}
out, err := re.Replace("hello", "<${word}>", -1, -1) // <hello>
spans, err := re.FindAllByteIndexInto(nil, []byte("汉字 example"), -1)
spans, err = re.FindAllByteIndexInto(spans[:0], []byte("next"), -1)
```

`Match.Index` and `Length` count runes. String start offsets and both byte-index APIs use bytes. Invalid UTF-8 is normalized to U+FFFD by the adapter. The low-level UTF API reports `ErrBadUTF` instead. The adapter advances one rune after an empty match. PCRE2 numbers groups left to right and exposes the last capture of a repeated group. Duplicate names select the first participating group. Right-to-left scanning and wall-clock timeouts are unavailable. See [migration details](MIGRATION.md) before changing imports.

## Lifetime and resource limits

- Compile once and share the expression across goroutines. A match and its iterator hold mutable scan state. Use them from one goroutine at a time.
- `SetMatchLimits` and `UnmarshalText` publish a complete new program on success. Existing scans and lazy captures keep the previous program. Setting identical limits does no compilation.
- Call `Close()` after scans finish. It is idempotent. The adapter closes current static assertions too. Retired programs are garbage collected. Native regexps also have finalizers.
- `MatchLimit` and `DepthLimit` bound PCRE2 work per match. Zero selects the library default. Handle `ErrMatchLimit` and `ErrDepthLimit` explicitly. Budgets do not impose a deadline on a whole scan. Bound input length and record count separately.
- Native matching caches at most 16 workspaces per expression, with up to 64 KiB of idle backtracking frames each. Small subjects use cleared C-owned storage. Long subjects and callbacks borrow bytes only for the duration of a call.
- The Go build shares compiled code across goroutines and reads the original subject. A worker drops all input and program bindings before reuse and retains at most 64 KiB of backtracking frames. A separate `sync.Pool` can reuse larger buffers for deep matches. Each pooled buffer is at most 2.5 MiB. Concurrent calls may use several buffers and GC can discard them at any time. A single block or subject must fit in a Go slice and be smaller than 4 GiB. Larger requests return `ErrNoMemory`.

## Measurements

### Allocation costs in v0.3.1

On Apple M1 Ultra with Go 1.22.12 and one CPU, alternating two precompiled patterns with a match limit and different capture counts used 42,433 Go heap bytes in six allocations per pair in v0.3.0. The warmed Go backend used zero in v0.3.1. For the named pair below, both backends used 96 bytes per `Find` call and measured zero with a sufficiently sized `FindInto` buffer.

On a 64-bit system, 480,000 whole-match offsets occupy 7.68 MB in a `[][2]int`. Reuse that buffer across scans, or use `Count` to avoid storing those offsets. Go allocation figures exclude prepared result buffers and C allocations. Measure process peak memory separately.

### Throughput and timing in v0.3.0

Apple M1 Ultra, macOS 15.7.4 arm64, Go 1.22.12, one CPU. Median of five 300 ms runs. Input buffers and result storage were prepared before timing. The batch benchmark uses `^(?:x+|汉+)$` in UTF mode. Each batch contains 1,024 records. The mixed case uses one 1,024-byte record per eight records.

| Throughput, million records/s | Backend | Precompiled loop | MatchBatch | MatchRecords |
|---|---|---:|---:|---:|
| All short records match | cgo | 7.29 | 13.70 | 15.95 |
| All short records match | Go | 30.21 | 31.90 | 31.62 |
| One match in 16 | cgo | 10.15 | 30.04 | 46.85 |
| One match in 16 | Go | 35.90 | 38.67 | 38.49 |
| Mixed lengths | cgo | 3.90 | 4.85 | 5.69 |
| Mixed lengths | Go | 17.05 | 17.71 | 17.33 |
| Token lookbehind, one hit in eight | cgo | 4.25 | 5.61 | 6.17 |
| Token lookbehind, one hit in eight | Go | 17.22 | 18.90 | 17.89 |

For these short records, the native loop, batch and records calls made 1,024, 16 and 1 cgo calls per batch respectively. With reused output all three APIs measured zero steady-state Go heap allocations on both backends. Preparing a contiguous buffer solely for batching adds a copy.

| Workload | cgo | Pure Go |
|---|---:|---:|
| Compile and close a named pair | 1,389 ns | 4,243 ns |
| Reuse the pair for a short hit | 165 ns | 52 ns |
| Same hit with a match limit of 10,000 | 166 ns | 325 ns |
| Unicode property match | 161 ns | 259 ns |
| Recursive match | 324 ns | 955 ns |
| 30,000 UTF results via FindAll | 1.77 ms | 0.63 ms |
| 480,000 UTF results via FindAll | 37.02 ms | 6.70 ms |
| Token indices in the full buffer, reused output | 259.7 µs | 47.7 µs |

The [Go fast path](internal/pcre2lite/direct.go) reads PCRE2 bytecode after compilation. It handles a bounded set of literals, classes, possessive runs and assertions. Backreferences, recursion, explicit resource limits, callbacks and unsupported instructions go through the full Go interpreter. The table shows why a speedup on a short hit does not predict performance for a pattern with a limit.

The pair is `(?<key>[a-z]+)=(?<val>[0-9]+)` on `foo=123`. The UTF scan matches `.` against repeated ASCII bytes. For unlimited scans of a single literal or dot, Go can count the results before allocating the output slice. At 480,000 results this run allocated 30.7 MB on the Go heap. The capture buffers remain in small chunks.

Reproduce the batch and scan measurements with either value of `CGO_ENABLED`.

```sh
go test -run '^$' -bench '^(BenchmarkReuse|BenchmarkAlternateCaptures)$' -benchmem -cpu=1 -count=5 -benchtime=300ms .
go test -run '^$' -bench '^BenchmarkMatchBatch$/^(hit|sparse|mixed)$/^1024$/|^BenchmarkRecordVerifier$|^BenchmarkScan$/^UTF$/^(30000|480000)$|^BenchmarkInterpreter$|^BenchmarkCompileAndReuse$' -benchmem -cpu=1 -count=5 -benchtime=300ms .
go test -run '^$' -bench Parallel -benchmem -cpu=1,4,8,16 -count=3 -benchtime=300ms .
```

## Testing and regeneration

```sh
CGO_ENABLED=1 go test ./...
CGO_ENABLED=1 go test -race ./...
CGO_ENABLED=0 go test ./...
tools/verify-generated/verify.sh
tools/gopcre/compare.sh
```

Both builds run the same golden tests and PCRE2 10.47 corpus checks for 931 byte and 1,504 UTF first-match cases. One compile difference is pinned because this library raises the variable-length lookbehind bound from 255 to 65,535. The ECMAScript bridge stages capture updates privately. A version-checked [interpreter patch](tools/generate-pcre2lite/capture-10.47.patch) commits successful updates after the read-only callback.

The [Go port generator](tools/gopcre/generate.sh) translates the same vendored sources, including the capture patch, with ccgo/v4 v4.32.5. It replaces C function pointers with direct calls and maps references to Go slice offsets. [Go storage](internal/pcre2lite/storage.go) owns the buffers and uses `unsafe` for checked, pointer-free struct views. Only regeneration requires Python 3 and the ccgo toolchain (Go 1.25.10 in CI). CI compares regenerated sources byte for byte. Application builds use Go 1.22 or newer.

## Licenses

See [third-party notices](THIRD_PARTY_LICENSES/) for PCRE2. The repository does not currently specify a separate license for the original Go and wrapper code.
