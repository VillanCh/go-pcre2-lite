# go-pcre2-lite

[![CI](https://github.com/VillanCh/go-pcre2-lite/actions/workflows/ci.yml/badge.svg)](https://github.com/VillanCh/go-pcre2-lite/actions/workflows/ci.yml)
**English** · [简体中文](README.zh-CN.md) · [Migration guide](MIGRATION.md) · [Changelog](CHANGELOG.md)

Run **PCRE2 10.47** in Go with or without cgo. Both builds use the same 8-bit interpreter, Unicode tables and match limits. The library supports lookaround, backreferences, named captures and variable-length lookbehind. It ships without PCRE2 JIT and needs no system PCRE2 installation.

The current branch uses a pure Go source port when cgo is disabled. The released v0.2.0 still uses WebAssembly. For sustained throughput, use the native build and batch independent records with `MatchRecords` or `MatchBatch`. See [measurements](#measurements).

## Install

Go 1.22 or newer is required.

```sh
go get github.com/VillanCh/go-pcre2-lite@main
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

### regexp2 adapter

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
- The Go build shares compiled code across goroutines and reads the original subject. A worker drops all input and program bindings before reuse and retains at most 64 KiB of backtracking frames. A single block or subject must fit in a Go slice and be smaller than 4 GiB. Larger requests return `ErrNoMemory`.

## Measurements

Apple M1 Ultra, macOS 15.7.4 arm64, Go 1.22.12, one CPU. Median of five 300 ms runs. Input buffers and result storage were prepared before timing. The batch benchmark uses `^(?:x+|汉+)$` in UTF mode. Each batch contains 1,024 records. The mixed case uses one 1,024-byte record per eight records.

| Native throughput, million records/s | Precompiled loop | MatchBatch | MatchRecords |
|---|---:|---:|---:|
| All short records match | 7.16 | 13.37 | 14.69 |
| One match in 16 | 9.98 | 28.85 | 45.66 |
| Mixed lengths | 3.88 | 4.90 | 5.72 |
| Lookbehind token verifier, one hit in eight | 4.27 | 5.54 | 6.14 |

On the short cases, the three paths used 1,024, 16 and 1 cgo calls per batch respectively. All three measured zero steady-state Go heap allocations with reused output. Building a contiguous buffer solely for batching adds a copy, so measure against your existing data layout.

| Workload | Native | Pure Go |
|---|---:|---:|
| 1,024 sparse records via MatchRecords | 45.66 M/s | 9.73 M/s |
| 1,024 mixed records via MatchRecords | 5.72 M/s | 0.80 M/s |
| 30,000 UTF results via FindAll | 1.82 ms | 11.35 ms |
| 480,000 UTF results via FindAll | 38.53 ms | 178.05 ms |

Reproduce the batch and scan measurements with either value of `CGO_ENABLED`.

```sh
go test -run '^$' -bench '^BenchmarkMatchBatch$/^(hit|sparse|mixed)$/^1024$/|^BenchmarkRecordVerifier$|^BenchmarkScan$/^UTF$/^(30000|480000)$' -benchmem -cpu=1 -count=5 -benchtime=300ms .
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
