# Migrating from `github.com/dlclark/regexp2`

`go-pcre2-lite/regexp2` is a drop-in replacement for `github.com/dlclark/regexp2`.
For the overwhelming majority of code, migration is a one-line change:

```go
// before
import "github.com/dlclark/regexp2"

// after
import regexp2 "github.com/VillanCh/go-pcre2-lite/regexp2"
```

The exported API (types, methods, `RegexOptions` constants, rune-based
`Index`/`Length`) mirrors `regexp2`. Match positions are reported as **rune
indices**, exactly like `regexp2`, even though the engine runs on UTF-8 bytes.

## Choosing a backend

Both builds follow the vendored PCRE2 10.47 8-bit compiler and interpreter,
including Unicode data, match limits, byte mode, UTF mode and the local
capture hook. JIT is disabled. Read `regexp2.Backend` or `pcre2lite.Backend`.

- `CGO_ENABLED=1` selects `"cgo"` and continues to build the original C sources.
- `CGO_ENABLED=0` selects `"go"`. This changes the backend identifier from
  `"wasm"` in v0.2.0. Update any metrics or assertions that inspect it.
  No runtime dependency, C compiler or build tag is required. The module
  declares `go 1.22`. Run `go mod tidy` in the consuming module to remove
  wazero if no other dependency needs it.

The Go build uses a source translation with Go-owned storage. Compiled code
is shared across concurrent calls. Interpreter calls borrow private workspaces.
Input is read directly during matching. A single block (including a single
subject) must be smaller than 4 GiB and fit a Go slice. Oversized requests
return `ErrNoMemory`. For some compiled instruction sequences the Go backend
can run directly without an interpreter workspace. Explicit limits and
complex patterns such as backreferences use the full interpreter. Compare
both builds with your own patterns, inputs and production limits.

## Upgrading existing callers

- v0.3.1 keeps the v0.3.0 build requirements and backend names. A pure Go
  search with `(*LIMIT_HEAP=...)` may now return PCRE2 error -63 where
  reuse of a previous program's larger workspace allowed a match.
- In the root package, use `FindInto` for all capture offsets of one hit,
  `FindAllIndexInto` for group zero only, or `Count` for a total. These
  methods follow PCRE2 global matching and UTF validation where applicable.
  Keep using the adapter's `FindAllByteIndexInto` when you need regexp2
  empty-match advancement and replacement of invalid UTF-8.

- Reuse one compiled expression. After a successful `SetMatchLimits` or
  `UnmarshalText`, old results and `FindNextMatch` keep their original program.
  `Close` is optional and idempotent. Finish all scans before closing.
- For independent subjects, `MatchBatch(dst, inputs)` accepts scattered slices.
  `MatchRecords(dst, data, ends)` uses exclusive cumulative record ends and
  reports `ErrBadOffset` at the first decreasing or out-of-range boundary.
  Both methods return the completed prefix on error. Check the error before
  treating the result as a complete batch. Reuse the caller-owned result
  buffer after consuming it.
- For a single subject, `FindAllByteIndexInto(dst, input, n)` lets the caller
  reuse result capacity. The byte-index methods preserve successful results
  before an error. This also applies to low-level `FindAll` and `NewIter`.
  Limits prevent prefetch beyond the requested count.
- For `(?J)` duplicate names, metadata identifies the first slot, while
  `GroupByName` and named replacement tokens select the first participating
  capture, including an empty capture.
- The ECMAScript bridge stages captures outside the read-only PCRE2 callout
  vector. The PCRE2 10.47 interpreter hook commits successful updates to
  the active frame so branch rollback restores captures normally.

## Verified behavior

- Both builds run the same API golden tests and PCRE2 10.47 corpus assertions.
  First-match presence and group zero agree on 931 byte cases and 1,504 UTF
  cases. Of 1,258 expected accepts and 388 expected rejects, all accepts
  and 387 rejects agree. Pattern 19293 in `testoutput2` compiles because
  this library raises the lookbehind limit to 65,535. Unsupported corpus
  modifiers and non-comparable subjects are counted separately.
- Capture groups, named groups, lookahead/lookbehind, backreferences, anchors,
  alternation, greedy/lazy quantifiers, multiline, case-insensitive, Unicode
  `\w`/`\d`/`\p{...}` classes.
- `Replace`, `ReplaceFunc`, `Escape`, `Unescape`, `FindStringMatch`,
  `FindNextMatch`, `FindStringMatchStartingAt`, `GroupByName`, `GroupByNumber`.


## Documented differences

These are intentional and stem from the .NET-vs-PCRE engine difference. Each has
a dedicated test that documents the behaviour.

### 1. Execution budgets

PCRE2 applies a match limit and a depth limit per matching attempt. The
library reports `ErrMatchLimit` and `ErrDepthLimit`. These limits do not
provide a wall-clock guarantee across a subject or a batch. The adapter
accepts `MatchTimeout` for compatibility and uses `SetMatchLimits` to
configure the actual engine.

```go
re := regexp2.MustCompile(userPattern, 0)
_ = re.SetMatchLimits(100000, 100000) // fail fast on adversarial input
```

### 2. Group numbering with MIXED named and unnamed groups

.NET (and therefore `dlclark/regexp2`) renumbers groups so that **unnamed groups
come first, then named groups**. PCRE2 numbers strictly by **left-to-right
appearance**.

```
pattern: (?<a>x)(y)(?<b>z)
dlclark (.NET):  a=2, (y)=1, b=3
pcre2-lite:      a=1, (y)=2, b=3
```

Impact: only the **integer index** differs. `GroupByName("a")` returns the same
text in both. If you reference mixed groups by number, switch to names. Patterns
that are all-named or all-unnamed number identically in both engines.

### 3. `GroupNumberFromName` with a numeric string

For an all-named pattern, `dlclark` treats `GroupNumberFromName("1")` as a name
lookup ("is there a group literally named `1`?") and returns `-1`. This library
may interpret a numeric string as an index. Prefer real names.

### 4. Repeated-group capture history

For a repeated capturing group, `dlclark` records the **full capture history** in
`Group.Captures`; PCRE2 records only the **final** capture.

```
pattern: (\d)+   input: 12345
dlclark:    Group(1).Captures = [1 2 3 4 5]
pcre2-lite: Group(1).Captures = [5]
```

The embedded `Group`/`Capture` (the last capture) is identical in both:
`Group(1).String() == "5"`.

### 5. `RightToLeft`

The `RightToLeft` option is accepted and `(*Regexp).RightToLeft()` reports it,
but the engine always scans left-to-right. Right-to-left scanning semantics are
not reproduced.

### 6. Character-class edge cases

PCRE2 is stricter than .NET for a few constructs, e.g. `[\d-z]` (a range whose
start is a class shorthand) is rejected by PCRE2 but accepted by .NET. Conversely
PCRE2 accepts many constructs .NET does not (atomic groups, possessive
quantifiers, recursion, `\K`, subroutine calls), so some patterns that fail to
compile under `dlclark` compile here.

The shorthand escapes `\h`/`\H` (horizontal whitespace) and `\v`/`\V` (vertical
whitespace) follow **PCRE2** semantics, which differ from .NET: in .NET `\v`
matches only the vertical tab `U+000B`, whereas in PCRE2 `\v` is the vertical
whitespace class (it also matches `\n`, `\r`, `\f` and `U+0085`/`U+2028`/`U+2029`
in Unicode mode). A pattern like `\v` against `"\r"` therefore matches here but
not under `dlclark`. This is an inherent engine difference, not a porting bug.

### 7. Invalid UTF-8 input

The compat layer normalises invalid UTF-8 in the **subject** to the Unicode
replacement character (U+FFFD) before matching, so it never errors on bad input
(rune-oriented, like `regexp2`). The low-level byte API returns `ErrBadUTF` in
UTF mode instead.

Rune-oriented calls with isolated UTF-16 surrogates or any other invalid Go
rune return `ErrUnsupportedRune`. PCRE2 8-bit UTF cannot represent those code
units without changing their identity. JavaScript embedders should detect this
error and retry through a UTF-16-aware fallback engine.

## JavaScript / Node.js regex portability

This engine is also a practical target for porting JavaScript/Node regexes.
`regexp2/ecmascript_test.go` pins focused ECMAScript behavior, and the downstream
Goja integration runs the full `test262` suite. What ports cleanly and what does
not:

**Covered JavaScript cases**

- Fixed-length lookbehind with captures: `(?<=(\w(\w)))def`, `(?<=(bc)|(cd)).`.
- ECMAScript lookbehind, including unbounded quantifiers, right-to-left
  captures, ordered variable-length alternatives, nested assertions, and
  internal/external/mutual backreferences. With the `ECMAScript` option the
  outer pattern remains a PCRE2 match and each lookbehind is a PCRE2 callout
  backed by an anchored PCRE2 match over the reversed subject. There is no
  512-character cap on this path. The non-ECMAScript .NET-compat path retains
  the older `{n,512}` fallback for otherwise-unbounded lookbehind quantifiers.
- Named groups and `\k<name>` backreferences: `(?<year>\d{4})-(?<month>\d{2})`.
- ECMAScript IdentifierName captures such as `(?<$>a)`, `(?<π>b)`, and escaped
  astral names. The compatibility layer validates the JavaScript name, maps it
  to an ASCII-only backend name, and restores the original public group name.
- Forward and non-participating ECMAScript backreferences match the empty
  string, including `\1(A)`, `(A|(B))\2`, and named forward references.
- Unicode property escapes via the **short** names: `\p{N}`, `\p{L}`, and binary
  properties `\p{Alphabetic}`, `\p{Math}` (the compat layer enables UTF+UCP).
- Character classes where a set shorthand neighbours `-`, e.g. `[\d\w-_]`: the
  compat layer treats the `-` as a literal (as .NET/RE2 do), avoiding PCRE2's
  "invalid range in character class" error.
- ECMAScript `\s` / `\S`, dot line terminators, empty `[]` / `[^]` classes,
  legacy identity escapes, `\uXXXX`, and Unicode-mode `\u{...}` escapes.
- Global iteration over successive matches (`FindNextMatch`).

**Remaining JavaScript portability differences** (each has a dedicated test):

| JS construct | JS behaviour | PCRE2 10.47 behaviour |
|---|---|---|
| Long `General_Category` name `\p{Number}` | accepted | **compile error** — use the short alias `\p{N}` |

The three former PCRE2 divergences around backreference-dependent lookbehind,
quantified capture direction, and forward references inside lookbehind are now
handled by the `ECMAScript` compatibility executor. Raw PCRE2/non-ECMAScript
mode still follows native PCRE2 semantics.

## Performance

On an Apple M1 Ultra with Go 1.22.12 and one CPU, the median of five 300 ms
runs for 1,024 already-framed short records (one match in 16) was 45.66
million records/s native and 18.86 million records/s portable. A 30,000-result
UTF `FindAll` took 1.82 ms native and 4.18 ms portable. See the
[benchmark commands and workloads](README.md#measurements) for details.

## How compatibility is verified

- `pcre2_official_test.go` — PCRE2 10.47 own corpora (`testoutput2` features/
  boundaries, `testoutput4` UTF/properties): match + compile accept/reject vs
  upstream ground truth.
- `regexp2/ecmascript_test.go` — focused ECMAScript whitespace, escapes,
  Unicode, named-group, backreference, and lookbehind semantics.
- `regexp2/api_golden_test.go` — core iteration, groups, offsets, escaping, and
  replacement behavior.
- `regexp2/compat_test.go` — PCRE2 compatibility rewrites and boundary cases.
- `pcre2_1047_regression_test.go` — per-version behaviour pins for 10.44–10.47
  (variable-length lookbehind first-branch fix, `\X` ZWJ grapheme break, scan-
  substring `(*scs:)`/`(*scan_substring:)`, `(*ACCEPT)`-in-scs CVE-2025-58050
  memory safety, 10.47 subroutine-returning-captures `(?N(group,...))`,
  `pcre2_next_match` `\K`/empty-match iteration, UCD 16 properties, group-name
  128-char limit boundary, and the named-group hash-lookup guard). Every case is
  asserted against the authoritative `pcre2test` golden output for that release.
- `stress_test.go`        — 30,000 generated valid patterns and 200 invalid patterns.
- `benchmark_test.go`     — self-contained compatibility, low-level PCRE2,
  standard-library, ECMAScript lookbehind, and match-limit benchmarks.
