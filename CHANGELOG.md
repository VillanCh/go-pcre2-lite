# Changelog

## [v0.3.1](https://github.com/VillanCh/go-pcre2-lite/compare/v0.3.0...v0.3.1) - 2026-12-15

### Fixed

- Enforce a pattern's `(*LIMIT_HEAP=...)` in the Go interpreter when a
  previous expression left a larger backtracking vector in the worker.
  The same input now reports PCRE2 error -63 on both backends when the
  pattern exhausts its heap budget.

### Performance and API

- Add `FindInto`, `FindAllIndexInto` and `Count` to the root package's
  `Regexp`. Callers can reuse capture or whole-match offsets, or count
  without collecting a result list. Global searches follow PCRE2's
  empty-match retry and return the completed prefix on errors.
- Reuse Go match data when switching between patterns with different
  capture counts. In `BenchmarkAlternateCaptures`, Go heap allocations
  fell from 42,433 bytes and six allocations per pair in v0.3.0 to zero
  in the warmed single-CPU run on Apple M1 Ultra with Go 1.22.12.
- Reuse large Go backtracking buffers separately from idle workers.
  Individual pooled buffers are capped at 2.5 MiB. Cold matches, GC
  eviction and larger vectors can still allocate. The C backend keeps
  the existing PCRE2 10.47 allocator. Both builds still require Go 1.22.

## [v0.3.0](https://github.com/VillanCh/go-pcre2-lite/compare/v0.2.0...v0.3.0) - 2026-12-15

- Port the vendored PCRE2 10.47 compiler, Unicode tables and interpreter to
  Go source for `CGO_ENABLED=0`. The backend name changes from `wasm` to
  `go`. The cgo build continues to use the existing C implementation.
- Remove the embedded WebAssembly module, wazero and Zig. Restore
  `go 1.22` and a standard-library-only application build.
- Match common PCRE2 instruction sequences directly in Go. Reuse frame
  fields in the full interpreter and accelerate validation of valid UTF-8.
  Complex patterns and explicit limits retain the interpreter path.
- Share immutable compiled patterns, borrow subjects directly and skip
  result-slice growth for dense single-atom scans. Use compact lookup
  tables for up to four named groups on both backends.
- On Apple M1 Ultra with Go 1.22.12, the non-cgo short-hit benchmark
  fell from 376 ns in v0.2.0 to 50 ns. Mixed-length record throughput rose
  from 1.55 to 17.18 million records/s. The 480,000-match dot scan fell
  from 79.01 to 6.83 ms and from 54.32 to 30.72 MB of Go heap allocations.
  Compiling the named pair took 4.31 µs in Go versus 3.05 µs in v0.2.0.
- Compare both engines on the same PCRE2 corpus, including diagnostics,
  capture spans, global matches and independent records. See the
  [measurements](README.md#measurements) for workload-specific trade-offs.

## [v0.2.0](https://github.com/VillanCh/go-pcre2-lite/compare/v0.1.7...v0.2.0) - 2026-12-15

### Performance

- Added `MatchRecords(dst, data, ends)` for contiguous records and
  `MatchBatch(dst, inputs)` for separate slices, in both packages. With
  1,024 short records and one match in 16, native throughput rose from
  9.98M records/s in a precompiled loop to 28.85M with slices and 45.66M
  with contiguous input. The three paths made 1,024, 16 and 1 cgo calls
  respectively, with zero steady-state Go heap allocations using reused dst.
- A 480,000-result native UTF scan dropped from 226.16 ms in v0.1.7 to
  38.53 ms. Go heap allocation dropped from 144.9 MB to 54.3 MB. Scans
  now reuse validation across batches and cap speculative growth.
- Added `regexp2.Regexp.FindAllByteIndexInto` for reusable output storage.
  The valid UTF fast path exports just group zero. With 30,000 results,
  `FindAllByteIndex` fell from 30,146 Go allocations to one after warmup.
- Reduced contention for shared expressions and bounded idle native
  backtracking storage. Reuse reversed text and one dynamic lookbehind per
  scan. Skip compilation when limits are unchanged.
- Measurements used Go 1.22.12 on an Apple M1 Ultra. See the
  [benchmark setup](README.md#measurements) and [PR #20](https://github.com/VillanCh/go-pcre2-lite/pull/20)
  for the workloads and limitations.

### Portability and APIs

- `CGO_ENABLED=0` now runs the same PCRE2 10.47 interpreter in process using
  an embedded WebAssembly module and the pure Go wazero runtime. Native builds
  continue to compile vendored C. Both packages expose `Backend`.
- Added idempotent `regexp2.Regexp.Close`. Existing scans retain their
  original program and capture metadata across configuration changes.
- Added `ErrBadOffset` for invalid record boundaries. Both batch APIs
  stop at the first error and preserve the completed prefix.

### Correctness and testing

- Respect finite scan and replacement limits. Deliver successful iterator
  results before reporting errors. Check UTF boundaries after byte matches
  and recognize inline `(*UTF)`.
- Eliminate retained Go subject pointers from native scratch. Stage
  ECMAScript capture updates outside the PCRE2 callout vector and apply them
  through a versioned private frame hook only after success.
- Correct duplicate-name resolution, quantified lookbehind backreferences,
  hexadecimal escapes and ECMAScript line terminators.
- Verify both backends against 931 byte and 1,504 UTF first-match cases.
  CI also checks race detection, cgo pointers, cross-compilation and
  reproducible generation of the source and embedded module.

## [v0.1.7](https://github.com/VillanCh/go-pcre2-lite/releases/tag/v0.1.7) - 2026-12-11

- Added the byte-oriented compatibility methods `MatchBytes` and
  `FindAllByteIndex` for embedded scanning pipelines.

## v0.1.6 - 2026-09-01

- Remove the isolated differential module and its
  `github.com/dlclark/regexp2` development dependency; the repository now has
  one module and no dependency on that engine anywhere in its module graph.
- Replace runtime comparison tests with self-contained API golden tests for
  iteration, captures, rune offsets, replacement expansion, escaping, named
  groups, and start offsets.
- Keep benchmark smoke coverage with local compatibility, low-level PCRE2,
  standard-library, ECMAScript lookbehind, and match-limit benchmarks.
- Add CI policy checks that reject future `dlclark/regexp2` imports or module
  entries and reject additional tracked Go modules.

## v0.1.5 - 2026-08-31

- Implement ECMAScript lookbehind capture semantics on the PCRE2 backend,
  including right-to-left capture order, variable-length alternatives,
  quantified captures, nested assertions, and positive or negative assertions.
- Preserve internal, external, forward, named, and mutually dependent
  backreferences across lookbehind assertions without adding a pure-Go regular
  expression engine to the production dependency graph.
- Add a low-level PCRE2 callout bridge that can inspect and update capture
  offsets while retaining configured match and depth limits.
- Disable auto-possessification only for ECMAScript patterns that need the
  lookbehind compatibility bridge, allowing the native matcher to backtrack
  when assertion captures constrain the surrounding expression.
- Add focused compatibility, sliced-input, concurrency, and limit-update tests;
  validate the result against Goja's full Test262 suite.

## v0.1.4 - 2026-08-31

- Remove `github.com/dlclark/regexp2` from the production module graph.
- Implement ECMAScript Annex B legacy decimal escapes, including the
  out-of-range `\2` form found in a 28 MiB production JavaScript bundle.
- Preserve literal hyphens next to ECMAScript set escapes such as `[^\s-_]`
  while expanding JavaScript whitespace semantics for PCRE2.
- Isolate the optional compatibility oracle and comparative benchmarks in the
  nested `differential` test module, so downstream users no longer inherit the
  reference engine or its checksums.
- Add CI enforcement that fails if the reference engine leaks back into the
  production module graph.

## v0.1.3 - 2026-08-31

- Add an ECMAScript compatibility rewrite for exact JavaScript `\s` / `\S`
  whitespace, dot line terminators, empty character classes, and JavaScript
  `\x` / `\u` / `\u{...}` escape semantics.
- Fix `FindRunesMatchStartingAt` panicking on ASCII input and add boundary
  coverage for ASCII, Unicode, end-of-input, and invalid start positions.
- Return the inspectable `ErrUnsupportedRune` from rune APIs for isolated
  UTF-16 surrogates and other values PCRE2 8-bit UTF cannot represent. This
  lets JavaScript runtimes safely route those rare inputs to a UTF-16 engine
  instead of silently replacing them with U+FFFD.
- Verify the compatibility layer against the full Goja test suite using a
  hybrid PCRE2 / UTF-16 fallback adapter, including production-bundle regexes.
