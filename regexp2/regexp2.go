// Package regexp2 is a drop-in replacement for github.com/dlclark/regexp2 that
// executes matches with the embedded PCRE2 8-bit interpreter (JIT permanently
// disabled) instead of the pure-Go backtracking engine.
//
// The exported API mirrors github.com/dlclark/regexp2 so that migrating is, in
// the common case, a matter of changing the import path. Match positions
// (Capture.Index / Capture.Length) are reported as rune indices, exactly like
// regexp2, even though the underlying engine works on UTF-8 bytes.
//
// This package does NOT claim 100% semantic parity with .NET or regexp2. See
// MIGRATION.md for the documented differences (group numbering with mixed
// named/unnamed groups, repeated-capture history, RightToLeft, timeouts, and a
// few syntax edge cases). Use the differential tests to validate your rules.
package regexp2

import (
	"errors"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	lib "github.com/VillanCh/go-pcre2-lite/internal/pcre2lite"
)

var (
	// DefaultMatchTimeout used when running regexp matches -- "forever".
	// Provided for API compatibility; this backend does not enforce a wall
	// clock timeout (see MatchTimeout below).
	DefaultMatchTimeout = time.Duration(math.MaxInt64)
	// DefaultUnmarshalOptions used when unmarshaling a regex from text.
	DefaultUnmarshalOptions = None
	// ErrUnsupportedRune is returned by rune-oriented APIs when the input
	// contains a value that cannot be represented by PCRE2's 8-bit UTF mode,
	// including an isolated UTF-16 surrogate. Callers implementing JavaScript
	// semantics can use errors.Is to route that rare input to a UTF-16 backend.
	ErrUnsupportedRune = errors.New("regexp2: input contains a rune that PCRE2 8-bit UTF mode cannot represent")
)

// RegexOptions impact the parsing and runtime behavior of a regex. The values
// match github.com/dlclark/regexp2 exactly.
type RegexOptions int32

const (
	None                    RegexOptions = 0x0
	IgnoreCase                           = 0x0001 // "i"
	Multiline                            = 0x0002 // "m"
	ExplicitCapture                      = 0x0004 // "n"
	Compiled                             = 0x0008 // "c"
	Singleline                           = 0x0010 // "s"
	IgnorePatternWhitespace              = 0x0020 // "x"
	RightToLeft                          = 0x0040 // "r"
	Debug                                = 0x0080 // "d"
	ECMAScript                           = 0x0100 // "e"
	RE2                                  = 0x0200 // RE2 compatibility mode
	Unicode                              = 0x0400 // "u"
)

// Regexp is a compiled regular expression. It is safe for concurrent use by
// multiple goroutines.
type Regexp struct {
	// MatchTimeout is accepted for API compatibility. This backend relies on
	// the PCRE2 match/depth limits rather than a wall-clock timeout, so a
	// finite value here does not abort a running match. See SetMatchLimits.
	MatchTimeout time.Duration

	mu      sync.Mutex // serialize updates, never held across a match or evaluator
	current atomic.Pointer[program]
	closed  bool
}

// A match keeps its original program alive, including the lookbehind plans
// and name tables used by lazy group access and subsequent iterator fills.
// Retired programs are garbage collected. Native regexps have finalizers.
type program struct {
	pattern                string
	matchLimit, depthLimit uint32
	options                RegexOptions
	re                     *lib.Regexp
	lookbehinds            []*ecmaLookbehindPlan
	// ECMAScript permits IdentifierName capture names (including $, Unicode,
	// and escaped code points), while PCRE2 restricts names to ASCII word
	// characters. These maps preserve the public names after rewriting them to
	// safe backend-only names.
	ecmaGroupNames   map[int]string
	ecmaGroupNumbers map[string]int
}

// Compile parses a regular expression and returns a Regexp.
func Compile(expr string, opt RegexOptions) (*Regexp, error) {
	p, err := compileProgram(expr, opt, 0, 0)
	if err != nil {
		return nil, err
	}
	r := &Regexp{MatchTimeout: DefaultMatchTimeout}
	r.current.Store(p)
	return r, nil
}

func compileProgram(expr string, opt RegexOptions, matchLimit, depthLimit uint32) (*program, error) {
	co := optionsToCompile(opt)
	co.MatchLimit, co.DepthLimit = matchLimit, depthLimit
	backendExpr := expr
	var ecmaNames map[int]string
	if opt&ECMAScript != 0 {
		if opt&Unicode != 0 {
			if err := validateECMAScriptUnicodeEscapes(expr); err != nil {
				return nil, err
			}
		}
		var err error
		backendExpr, ecmaNames, err = rewriteECMAScriptGroupNames(expr, opt&Unicode != 0)
		if err != nil {
			return nil, err
		}
		backendExpr, _ = rewriteECMAScriptPattern(backendExpr, opt&Singleline != 0, opt&Unicode != 0)
	}
	var lookbehinds []*ecmaLookbehindPlan
	if opt&ECMAScript != 0 {
		var err error
		backendExpr, lookbehinds, err = compileECMAScriptLookbehinds(backendExpr, co)
		if err != nil {
			return nil, err
		}
	}
	if opt&ECMAScript != 0 {
		backendExpr = ecmaAnchors(backendExpr, co.Multiline)
	}
	re, err := compileWithCompat(backendExpr, co)
	if err != nil {
		closeECMAScriptLookbehinds(lookbehinds)
		return nil, err
	}
	var groupNumbers map[string]int
	if len(ecmaNames) > 0 {
		groupNumbers = make(map[string]int, len(ecmaNames))
	}
	for number, name := range ecmaNames {
		groupNumbers[name] = number
	}
	return &program{
		pattern:          expr,
		matchLimit:       matchLimit,
		depthLimit:       depthLimit,
		options:          opt,
		re:               re,
		lookbehinds:      lookbehinds,
		ecmaGroupNames:   ecmaNames,
		ecmaGroupNumbers: groupNumbers,
	}, nil
}

// compileWithCompat compiles expr, and on failure retries once with a set of
// PCRE2 syntax-compatibility rewrites (see compat.go) that accept a few
// constructs .NET/RE2 tolerate but PCRE2 rejects. The rewritten pattern is only
// used if it compiles; otherwise the ORIGINAL error is returned, so patterns
// that already compile are never altered.
func compileWithCompat(expr string, co lib.CompileOptions) (*lib.Regexp, error) {
	re, err := lib.Compile(expr, co)
	if err == nil {
		return re, nil
	}
	if fixed, changed := rewriteForPCRE2Compat(expr); changed {
		if re2, err2 := lib.Compile(fixed, co); err2 == nil {
			return re2, nil
		}
	}
	return nil, err
}

// MustCompile is like Compile but panics if the expression cannot be parsed.
func MustCompile(str string, opt RegexOptions) *Regexp {
	re, err := Compile(str, opt)
	if err != nil {
		panic(`regexp2: Compile(` + quote(str) + `): ` + err.Error())
	}
	return re
}

func optionsToCompile(opt RegexOptions) lib.CompileOptions {
	co := lib.CompileOptions{
		// Always UTF so that "." and counting behave per rune, matching the
		// rune-oriented semantics of regexp2.
		UTF: true,
	}
	if opt&ECMAScript != 0 {
		co.MatchUnsetBackref = true
	}
	if opt&IgnoreCase != 0 {
		co.Caseless = true
	}
	if opt&Multiline != 0 {
		co.Multiline = true
	}
	if opt&Singleline != 0 {
		// .NET "Singleline" == dot matches newline == PCRE2 DOTALL.
		co.DotAll = true
	}
	if opt&IgnorePatternWhitespace != 0 {
		co.Extended = true
	}
	if opt&ExplicitCapture != 0 {
		co.NoAutoCapture = true
	}
	// .NET classes (\d \w \s) are Unicode-aware by default; ECMAScript mode
	// restricts them to ASCII.
	if opt&ECMAScript == 0 {
		co.UCP = true
	}
	return co
}

// SetMatchLimits publishes limits for new scans. Zero selects the library
// default. Existing matches and scans keep their original compiled program.
func (re *Regexp) SetMatchLimits(matchLimit, depthLimit uint32) error {
	re.mu.Lock()
	defer re.mu.Unlock()
	old := re.current.Load()
	if re.closed || old == nil {
		return lib.ErrClosed
	}
	if old.matchLimit == matchLimit && old.depthLimit == depthLimit {
		return nil
	}
	next, err := compileProgram(old.pattern, old.options, matchLimit, depthLimit)
	if err != nil {
		return err
	}
	re.current.Store(next)
	return nil
}

// Close releases the current program and its lookbehind subexpressions.
// It is safe to call repeatedly. Finish existing scans before calling Close.
// Programs retired by an earlier update remain valid for their old matches
// and are reclaimed automatically once those matches are unreachable.
func (re *Regexp) Close() error {
	re.mu.Lock()
	defer re.mu.Unlock()
	if re.closed {
		return nil
	}
	re.closed = true
	if p := re.current.Load(); p != nil {
		p.re.Close()
		closeECMAScriptLookbehinds(p.lookbehinds)
	}
	return nil
}

// Escape adds backslashes to any special characters in the input string.
func Escape(input string) string {
	return escapeImpl(input)
}

// Unescape removes any backslashes from previously-escaped special characters.
func Unescape(input string) (string, error) {
	return unescapeImpl(input)
}

// SetTimeoutCheckPeriod is a no-op kept for API compatibility. This backend has
// no timeout goroutine.
func SetTimeoutCheckPeriod(d time.Duration) {}

// StopTimeoutClock is a no-op kept for API compatibility.
func StopTimeoutClock() {}

// String returns the source text used to compile the regular expression.
func (re *Regexp) String() string {
	if p := re.current.Load(); p != nil {
		return p.pattern
	}
	return ""
}

func quote(s string) string {
	if strconv.CanBackquote(s) {
		return "`" + s + "`"
	}
	return strconv.Quote(s)
}

// RightToLeft reports whether the RightToLeft option was set. Note: this
// backend scans left-to-right; see MIGRATION.md.
func (re *Regexp) RightToLeft() bool {
	p := re.current.Load()
	return p != nil && p.options&RightToLeft != 0
}

// Debug reports whether the Debug option was set.
func (re *Regexp) Debug() bool {
	p := re.current.Load()
	return p != nil && p.options&Debug != 0
}

// MatchString returns true if the string matches the regex.
func (r *Regexp) MatchString(s string) (bool, error) {
	re := r.current.Load()
	if len(re.lookbehinds) > 0 {
		m, err := re.FindStringMatch(s)
		return m != nil, err
	}
	return re.re.MatchOpts(subjectBytes(s), lib.MatchNoUTFCheck)
}

// MatchBytes reports whether b matches the regular expression without a Go heap copy
// when b is valid UTF-8 (zero heap allocations in the common path). Invalid
// UTF-8 byte sequences are normalized to U+FFFD identically to MatchString.
func (r *Regexp) MatchBytes(b []byte) (bool, error) {
	return r.current.Load().matchBytes(b)
}

func (re *program) matchBytes(b []byte) (bool, error) {
	if len(re.lookbehinds) > 0 {
		m, err := re.FindStringMatch(string(b))
		return m != nil, err
	}
	return re.re.MatchOpts(subjectBytesSlice(b), lib.MatchNoUTFCheck)
}

// FindAllByteIndex returns up to n (n < 0 means all) successive non-overlapping
// [start, end) byte-offset matches in b, following regexp2's exact match and
// empty-match advancement semantics without rune-slice conversions on valid UTF-8.
func (r *Regexp) FindAllByteIndex(b []byte, n int) ([][2]int, error) {
	return r.FindAllByteIndexInto(nil, b, n)
}

// FindAllByteIndexInto is FindAllByteIndex with caller-owned reusable storage.
// It resets dst to length zero. Results are valid until the caller reuses dst.
func (r *Regexp) FindAllByteIndexInto(dst [][2]int, b []byte, n int) ([][2]int, error) {
	re := r.current.Load()
	if n == 0 {
		return dst[:0], nil
	}
	valid := utf8.Valid(b)
	if valid && len(re.lookbehinds) == 0 {
		return lib.ValidUTFIndices(re.re, dst, b, n)
	}

	// A callout still needs full captures. Keep the original byte offsets
	// unless normalization replaced malformed sequences with U+FFFD.
	ms := &matchState{subject: b}
	if !valid {
		ms.subject = subjectBytesSlice(b)
	}
	m, err := re.findCore(ms, 0, false, n)
	if err != nil || m == nil {
		return dst[:0], err
	}
	defer ms.closeDynamic()
	var offsets []int
	if !valid {
		offsets = make([]int, 0, len(ms.text)+1)
		for i := 0; i < len(b); {
			offsets = append(offsets, i)
			_, width := utf8.DecodeRune(b[i:])
			i += width
		}
		offsets = append(offsets, len(b))
	}
	out := dst[:0]
	for m != nil {
		span := m.lm.Groups[0]
		if valid {
			out = append(out, [2]int{span.Start, span.End})
		} else {
			out = append(out, [2]int{offsets[m.Index], offsets[m.Index+m.Length]})
		}
		if n > 0 && len(out) >= n {
			break
		}
		m, err = nextMatch(m, n-len(out))
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// MatchRunes returns true if the runes match the regex.
func (rx *Regexp) MatchRunes(r []rune) (bool, error) {
	re := rx.current.Load()
	if containsUnsupportedRune(r) {
		return false, ErrUnsupportedRune
	}
	if len(re.lookbehinds) > 0 {
		m, err := re.FindRunesMatch(r)
		return m != nil, err
	}
	return re.re.MatchOpts([]byte(string(r)), lib.MatchNoUTFCheck)
}

// FindStringMatch searches the input string for a Regexp match.
func (re *Regexp) FindStringMatch(s string) (*Match, error) {
	return re.current.Load().FindStringMatch(s)
}

func (re *program) FindStringMatch(s string) (*Match, error) {
	ms := newMatchStateString(s)
	return re.findCore(ms, 0, false, -1)
}

// FindRunesMatch searches the input rune slice for a Regexp match.
func (re *Regexp) FindRunesMatch(r []rune) (*Match, error) {
	return re.current.Load().FindRunesMatch(r)
}

func (re *program) FindRunesMatch(r []rune) (*Match, error) {
	if containsUnsupportedRune(r) {
		return nil, ErrUnsupportedRune
	}
	ms := newMatchStateRunes(r)
	return re.findCore(ms, 0, false, -1)
}

// FindStringMatchStartingAt searches starting at the byte index startAt, which
// must align to the start of a rune (matching regexp2 semantics).
func (re *Regexp) FindStringMatchStartingAt(s string, startAt int) (*Match, error) {
	return re.current.Load().FindStringMatchStartingAt(s, startAt)
}

func (re *program) FindStringMatchStartingAt(s string, startAt int) (*Match, error) {
	if startAt > len(s) {
		return nil, errors.New("startAt must be less than the length of the input string")
	}
	ms := newMatchStateString(s)
	if startAt < 0 {
		if re.options&RightToLeft != 0 {
			return re.findCore(ms, len(ms.subject), false, -1)
		}
		return re.findCore(ms, 0, false, -1)
	}
	byteStart, ok := ms.alignByteStart(s, startAt)
	if !ok {
		return nil, errors.New("startAt must align to the start of a valid rune in the input string")
	}
	return re.findCore(ms, byteStart, false, -1)
}

// FindRunesMatchStartingAt searches the rune slice starting at rune index startAt.
func (rx *Regexp) FindRunesMatchStartingAt(r []rune, startAt int) (*Match, error) {
	re := rx.current.Load()
	if containsUnsupportedRune(r) {
		return nil, ErrUnsupportedRune
	}
	ms := newMatchStateRunes(r)
	if startAt < 0 {
		startAt = 0
	}
	if startAt > len(r) {
		return nil, errors.New("startAt must be less than the length of the input")
	}
	byteStart := startAt
	if !ms.ascii {
		byteStart = ms.runeStarts[startAt]
	}
	return re.findCore(ms, byteStart, false, -1)
}

func containsUnsupportedRune(runes []rune) bool {
	for _, r := range runes {
		if !utf8.ValidRune(r) {
			return true
		}
	}
	return false
}

// FindNextMatch returns the next match in the same input as the match parameter.
func (re *Regexp) FindNextMatch(m *Match) (*Match, error) {
	return nextMatch(m, -1)
}

func nextMatch(m *Match, limit int) (*Match, error) {
	if m == nil {
		return nil, nil
	}
	ms := m.state
	startByte := m.endByte
	prevEmpty := m.Length == 0
	if prevEmpty {
		if m.endByte >= len(ms.subject) {
			return nil, nil
		}
	}
	return m.regex.findCore(ms, startByte, prevEmpty, limit)
}

// findCore runs one match against ms.subject at byte offset startByte. When
// prevEmpty is true the previous match was empty, so the start is advanced by
// one code unit before searching (mirroring regexp2's FindNextMatch).
//
// A batched iterator serves the common sequential scan (a plain search whose
// start equals where the previous non-empty match ended). Any deviation -- an
// empty previous match, a jump from FindStringMatchStartingAt, or iteration
// over an old Match -- falls back to a single Find and re-arms the iterator, so
// behaviour is identical to the unbatched path while the hot loop stays fast.
func (re *program) findCore(ms *matchState, startByte int, prevEmpty bool, limit int) (*Match, error) {
	if len(re.lookbehinds) == 0 && !prevEmpty && ms.iterActive && startByte == ms.iterNext {
		return ms.iterServe(re, limit)
	}
	ms.iterActive = false

	if prevEmpty {
		startByte++
		if re.re.UTF() {
			for startByte < len(ms.subject) && ms.subject[startByte]&0xC0 == 0x80 {
				startByte++
			}
		}
	}
	if startByte < 0 {
		startByte = 0
	}
	if startByte > len(ms.subject) {
		return nil, nil
	}
	var lm *lib.Match
	var err error
	if len(re.lookbehinds) > 0 {
		lm, err = re.findWithECMAScriptLookbehinds(ms, startByte)
	} else {
		var opts lib.MatchOption
		if startByte == len(ms.subject) || (ms.subject[startByte]&0xC0) != 0x80 {
			opts = lib.MatchNoUTFCheck
		}
		lm, err = re.re.FindFrom(ms.subject, startByte, opts)
	}
	if err != nil {
		return nil, err
	}
	if lm == nil {
		return nil, nil
	}
	m := ms.buildMatch(re, lm)
	// Arm the iterator for the next sequential call, but only after a non-empty
	// match (so the next call is a plain search from the match end).
	g0 := lm.Groups[0]
	if len(re.lookbehinds) == 0 && g0.End > g0.Start {
		ms.armIter(g0.End)
	}
	return m, nil
}

func (re *program) findWithECMAScriptLookbehinds(ms *matchState, start int) (*lib.Match, error) {
	var callbackErr error
	if start < len(ms.subject) && !utf8.RuneStart(ms.subject[start]) {
		return nil, lib.ErrBadUTF
	}
	if ms.reverse == nil {
		ms.reverse = reverseUTF8Bytes(ms.subject)
	}
	match, err := re.re.FindFromCallout(ms.subject, start, lib.MatchNoUTFCheck, func(block *lib.CalloutBlock) int {
		if block.Number < 1 || block.Number > len(re.lookbehinds) {
			return 1
		}
		result, evalErr := re.lookbehinds[block.Number-1].evaluate(block, ms)
		if evalErr != nil && callbackErr == nil {
			callbackErr = evalErr
			return 1
		}
		return result
	})
	if err != nil || callbackErr != nil || match == nil {
		ms.closeDynamic()
	}
	if err != nil {
		return nil, err
	}
	if callbackErr != nil {
		return nil, callbackErr
	}
	return match, nil
}

func closeECMAScriptLookbehinds(plans []*ecmaLookbehindPlan) {
	for _, plan := range plans {
		if plan.static != nil {
			plan.static.Close()
		}
	}
}

// GetGroupNames returns the set of names used for capture groups, with unnamed
// groups represented by their decimal number.
func (r *Regexp) GetGroupNames() []string {
	re := r.current.Load()
	n := re.re.CaptureCount()
	out := make([]string, n)
	for i := 0; i < n; i++ {
		out[i] = re.GroupNameFromNumber(i)
	}
	return out
}

// GetGroupNumbers returns the group numbers 0..n-1.
func (r *Regexp) GetGroupNumbers() []int {
	re := r.current.Load()
	n := re.re.CaptureCount()
	out := make([]int, n)
	for i := 0; i < n; i++ {
		out[i] = i
	}
	return out
}

// GroupNameFromNumber returns the name for a group number, or its decimal
// representation for an unnamed group, or "" if out of range.
func (re *Regexp) GroupNameFromNumber(i int) string {
	return re.current.Load().GroupNameFromNumber(i)
}

func (re *program) GroupNameFromNumber(i int) string {
	if name, ok := re.ecmaGroupNames[i]; ok {
		return name
	}
	if name, ok := re.re.NumberedGroupName(i); ok {
		return name
	}
	if i >= 0 && i < re.re.CaptureCount() {
		return strconv.Itoa(i)
	}
	return ""
}

// GroupNumberFromName returns the group number for a name, or -1 if unknown.
func (re *Regexp) GroupNumberFromName(name string) int {
	return re.current.Load().GroupNumberFromName(name)
}

func (re *program) GroupNumberFromName(name string) int {
	if n, ok := re.ecmaGroupNumbers[name]; ok {
		return n
	}
	if n, ok := re.re.NamedGroupNumber(name); ok {
		return n
	}
	// Numeric name?
	if n, err := strconv.Atoi(name); err == nil {
		if n >= 0 && n < re.re.CaptureCount() {
			return n
		}
	}
	return -1
}

// MarshalText implements encoding.TextMarshaler.
func (re *Regexp) MarshalText() ([]byte, error) {
	return []byte(re.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler by compiling the value.
func (re *Regexp) UnmarshalText(text []byte) error {
	re.mu.Lock()
	defer re.mu.Unlock()
	if re.closed {
		return lib.ErrClosed
	}
	p, err := compileProgram(string(text), DefaultUnmarshalOptions, 0, 0)
	if err != nil {
		return err
	}
	re.current.Store(p)
	return nil
}

// subjectBytes returns valid UTF-8 bytes for s without copying when s is
// already valid UTF-8. Invalid sequences are normalized to U+FFFD, matching the
// rune view used by regexp2.
func subjectBytes(s string) []byte {
	if utf8.ValidString(s) {
		return stringBytesNoCopy(s)
	}
	return []byte(string([]rune(s)))
}

func subjectBytesSlice(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	out := make([]byte, 0, len(b)+8)
	for i := 0; i < len(b); {
		r, w := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && w == 1 {
			out = append(out, "\ufffd"...)
			i++
		} else {
			out = append(out, b[i:i+w]...)
			i += w
		}
	}
	return out
}
