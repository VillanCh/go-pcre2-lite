//go:build !cgo

package pcre2lite

import (
	"bytes"
	"encoding/binary"
	"unicode/utf8"
)

// directProgram is a bounded specialization of the vendored 8-bit bytecode.
// PCRE2 has already parsed the pattern, applied options and proved which
// repeats can be possessive. Never infer those properties from pattern text.
//
// Accept fixed-width atoms, possessive runs, literal lookbehind and at most
// one choice point. No nullable patterns, backtracking repeats or callbacks.
// Unknown instructions and limits always use the full Go interpreter.
type directProgram struct {
	ops                         []directOp
	code                        []byte
	behind                      []byte
	utf, anchored, checksPrefix bool
	required, first, leadingRun int
}

type directOp struct {
	offset, width uint16
	kind          byte
	arg           int
}

func (p *directProgram) data(op *directOp) []byte {
	return p.code[op.offset : op.offset+op.width]
}

func link(b []byte) int { return int(binary.BigEndian.Uint16(b[1:])) }

func decodeDirect(w *worker, ptr uint64, opts CompileOptions, utf bool) *directProgram {
	if opts.MatchLimit != 0 || opts.DepthLimit != 0 || opts.Anchored || opts.EndAnchored || opts.FirstLine {
		return nil
	}
	base := at[p2l_regex](&w.TLS, ptr).Fcode
	h := at[pcre2_real_code_8](&w.TLS, base)
	const noLimit = ^uint32(0)

	if h.Fnewline_convention != PCRE2_NEWLINE_LF || h.Fflags&PCRE2_MATCH_EMPTY1 != 0 || h.Fminlength == 0 ||
		h.Flimit_match != noLimit || h.Flimit_depth != noLimit || h.Flimit_heap != noLimit ||
		h.Fblocksize-h.Fcode_start > 512 {
		return nil
	}
	code := w.view(base+h.Fcode_start, h.Fblocksize-h.Fcode_start)
	if len(code) < 7 || code[0] != OP_BRA || code[len(code)-1] != OP_END {
		return nil
	}
	// The only forward links accepted here are BRA/ALT to ALT/KET.
	// Translate their offsets to op indices as we reach each target.
	var storage [32]directOp
	ops := storage[:0]
	p := directProgram{code: code, utf: utf, checksPrefix: h.Fmax_lookbehind != 0, required: -1, first: -1, leadingRun: -1}
	choice, pending, assertion := -1, -1, -1
	for i := 0; i < len(code)-1; {
		b := code[i:]
		if len(ops) == cap(ops) {
			return nil
		}
		if i == pending {
			ops[choice].arg = len(ops)
			pending = -1
		}
		op := directOp{kind: b[0]}
		n := 1
		switch op.kind {
		case OP_BRA, OP_CBRA, OP_ASSERT:
			n = 3
			if op.kind == OP_CBRA {
				op.arg = int(binary.BigEndian.Uint16(b[3:]))
				n = 5
			}
			if op.kind == OP_ASSERT {
				if assertion >= 0 || h.Ftop_bracket != 0 {
					return nil
				}
				assertion = i
			}
			target := i + link(b)
			switch code[target] {
			case OP_KET:
				if op.kind == OP_BRA {
					i += n
					continue
				}
			case OP_ALT:
				// One checkpoint suffices. No capture rollback is needed.
				if choice >= 0 || h.Ftop_bracket != 0 {
					return nil
				}
				choice, pending = len(ops), target
			default:
				return nil
			}
		case OP_ALT:
			if code[i+link(b)] != OP_ALT && code[i+link(b)] != OP_KET {
				return nil
			}
			choice, pending = len(ops), i+link(b)
			n = 3
		case OP_KET:
			open := i - link(b)
			n = 3
			if open == assertion {
				// A final assertion checks the suffix without consuming it.
				if i+n != len(code)-4 {
					return nil
				}
				op.kind = OP_ASSERT
				op.arg = -1
			} else if code[open] == OP_CBRA {
				op.arg = int(binary.BigEndian.Uint16(code[open+3:]))
			} else {
				i += n
				continue
			}
		case OP_ASSERTBACK:
			if i != 3 || code[link(code)] != OP_KET || b[3] != OP_REVERSE {
				return nil
			}
			end := link(b)
			if b[end] != OP_KET {
				return nil
			}
			for j := 6; j < end; {
				if b[j] != OP_CHAR {
					return nil
				}
				j++
				width := charSize(b[j:], utf)
				p.behind = append(p.behind, b[j:j+width]...)
				j += width
			}
			count := len(p.behind)
			if utf {
				count = utf8.RuneCount(p.behind)
			}
			if count == 0 || count != link(b[3:]) {
				return nil
			}
			i += end + 3
			continue
		case OP_SOD, OP_CIRC:
			if i == 3 && code[link(code)] == OP_KET {
				p.anchored = true
			}
		case OP_DOLL:
			if opts.DollarEndOnly {
				op.kind = OP_EOD
			}
		case OP_EOD, OP_EODN, OP_ANY, OP_ALLANY:
		case OP_CHAR, OP_POSPLUS, OP_EXACT:
			if op.kind == OP_EXACT {
				op.arg = link(b)
				n = 3
			}
			width := charSize(b[n:], utf)
			op.offset, op.width = uint16(i+n), uint16(width)
			n += width
		case OP_CLASS:
			op.offset, op.width = uint16(i+1), 32
			// UTF code points above ASCII must be decoded before looking
			// them up. Leave those and extended classes to the interpreter.
			if utf && !allZero(b[17:33]) {
				return nil
			}
			n = 33
			op.arg = 1
			switch b[n] {
			case OP_CRPOSPLUS:
				op.arg = 0
				n++
			case OP_CRRANGE, OP_CRPOSRANGE:
				op.arg = link(b[n:])
				if op.arg == 0 || op.arg != link(b[n+2:]) {
					return nil
				}
				n += 5
			}
		default:
			return nil
		}
		ops = append(ops, op)
		i += n
	}
	if len(ops) == 0 || pending >= 0 {
		return nil
	}
	// PCRE2_LASTSET without PCRE2_LASTCASELESS. A cheap rejection
	// before scanning an unanchored subject for a possible start.
	if h.Fflags&(PCRE2_LASTSET1|PCRE2_LASTCASELESS1) == PCRE2_LASTSET1 && !p.anchored && len(p.behind) == 0 {
		p.required = int(h.Flast_codeunit)
	}
	if h.Fflags&(PCRE2_FIRSTSET1|PCRE2_FIRSTCASELESS1) == PCRE2_FIRSTSET1 && !p.anchored && len(p.behind) == 0 {
		p.first = int(h.Ffirst_codeunit)
	}
	// Every later start within a leading possessive run would leave
	// the same suffix. No accepted op can read earlier captures.
	if len(p.behind) == 0 && !p.anchored {
		for i, op := range ops {
			if op.kind == OP_CBRA {
				continue
			}
			if op.kind == OP_POSPLUS || op.kind == OP_CLASS && op.arg == 0 {
				p.leadingRun = i
			}
			break
		}
	}
	p.ops = append([]directOp(nil), ops...)
	return &p
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func charSize(input []byte, utf bool) int {
	if !utf || input[0] < utf8.RuneSelf {
		return 1
	}
	_, n := utf8.DecodeRune(input)
	return n
}

// runEnd consumes at least one literal. Long ASCII and binary runs can be
// compared a word at a time, without reading past the subject.
func runEnd(s, unit []byte) int {
	if len(s) == 0 || s[0] != unit[0] {
		return -1
	}
	i := 0
	if len(unit) == 1 {
		word := uint64(unit[0]) * 0x0101010101010101
		for len(s)-i >= 8 && binary.LittleEndian.Uint64(s[i:]) == word {
			i += 8
		}
		for i < len(s) && s[i] == unit[0] {
			i++
		}
	} else {
		for bytes.HasPrefix(s[i:], unit) {
			i += len(unit)
		}
		if i == 0 {
			return -1
		}
	}
	return i
}

func classEnd(s, bits []byte, count int) int {
	n := len(s)
	if count != 0 {
		if n < count {
			return -1
		}
		n = count
	}
	i := 0
	for i < n {
		c := s[i]
		if bits[c>>3]&(1<<(c&7)) == 0 {
			break
		}
		i++
	}
	if i == 0 {
		return -1
	}
	return i
}

func (p *directProgram) validStart(input []byte, start int, opts MatchOption) bool {
	if !p.utf {
		return true
	}
	// PCRE2 validates the lookbehind window, also for some anchors.
	// Delegate nonzero offsets for those programs, including diagnostics.
	if start != 0 && p.checksPrefix && opts != MatchNoUTFCheck {
		return false
	}
	if start < len(input) && !utf8.RuneStart(input[start]) {
		return false
	}
	return opts == MatchNoUTFCheck || utf8.Valid(input[start:])
}

// A negative result asks the full interpreter to handle this call. This
// includes exact UTF diagnostics, unsupported options, and excessive
// rescanning of overlapping candidates.
func (p *directProgram) match(input []byte, start int, opts MatchOption, spans []nativeSpan) int {
	if opts&^MatchNoUTFCheck != 0 || uint64(len(input)) > maxBlock || start < 0 || start > len(input) {
		return -1
	}
	if !p.validStart(input, start, opts) {
		return -1
	}
	return p.search(input, start, spans)
}

func (p *directProgram) search(input []byte, start int, spans []nativeSpan) int {
	if p.required >= 0 && bytes.IndexByte(input[start:], byte(p.required)) < 0 {
		return 0
	}
	budget := len(input)
	for start < len(input) {
		if len(p.behind) != 0 {
			from := max(0, start-len(p.behind))
			at := bytes.Index(input[from:], p.behind)
			if at < 0 {
				return 0
			}
			start = from + at + len(p.behind)
			if start == len(input) {
				return 0
			}
		}
		if p.first >= 0 && input[start] != byte(p.first) {
			i := bytes.IndexByte(input[start:], byte(p.first))
			if i < 0 {
				return 0
			}
			start += i
		}
		next := start
		end := p.at(input, start, spans, &budget, &next)
		if end >= 0 {
			if len(spans) != 0 {
				spans[0] = nativeSpan{uint64(start), uint64(end)}
				return len(spans)
			}
			return 1
		}
		if p.anchored {
			return 0
		}
		if budget < 0 {
			return -1
		}
		if next == start {
			next += charSize(input[start:], p.utf)
		}
		start = next
	}
	return 0
}

func (p *directProgram) at(s []byte, pos int, spans []nativeSpan, budget, next *int) int {
	branch, saved, assertion := -1, 0, 0
	for pc := 0; pc < len(p.ops); pc++ {
		op := &p.ops[pc]
		n := 0
		switch op.kind {
		case OP_BRA, OP_ASSERT:
			if op.kind == OP_ASSERT {
				if op.arg < 0 {
					pos = assertion
					continue
				}
				assertion = pos
			}
			if op.arg > 0 {
				branch, saved = op.arg, pos
			}
		case OP_ALT:
			for pc < len(p.ops) && p.ops[pc].kind == OP_ALT {
				pc = p.ops[pc].arg
			}
			pc--
		case OP_CBRA:
			if len(spans) > 1 {
				spans[op.arg].start = uint64(pos)
			}
		case OP_KET:
			if len(spans) > 1 {
				spans[op.arg].end = uint64(pos)
			}
		case OP_SOD, OP_CIRC:
			if pos != 0 {
				n = -1
			}
		case OP_DOLL, OP_EODN, OP_EOD:
			if pos != len(s) && (op.kind == OP_EOD || pos != len(s)-1 || s[pos] != '\n') {
				n = -1
			}
		case OP_ANY, OP_ALLANY:
			if pos == len(s) || op.kind == OP_ANY && s[pos] == '\n' {
				n = -1
			} else {
				n = charSize(s[pos:], p.utf)
			}
		case OP_CHAR:
			if bytes.HasPrefix(s[pos:], p.data(op)) {
				n = len(p.data(op))
			} else {
				n = -1
			}
		case OP_EXACT:
			for j := 0; j < op.arg; j++ {
				if !bytes.HasPrefix(s[pos+n:], p.data(op)) {
					*budget -= n
					n = -1
					break
				}
				n += len(p.data(op))
			}
		case OP_POSPLUS:
			n = runEnd(s[pos:], p.data(op))
		case OP_CLASS:
			n = classEnd(s[pos:], p.data(op), op.arg)
			if n >= 0 && n < op.arg {
				*budget -= n
				n = -1
			}
		}
		if n >= 0 {
			pos += n
			if pc == p.leadingRun {
				*next = pos
			}
			*budget -= n
			continue
		}
		if branch < 0 || branch >= len(p.ops) || p.ops[branch].kind != OP_ALT {
			return -1
		}
		pc, pos = branch, saved
		branch = p.ops[branch].arg
	}
	return pos
}

// Direct programs are non-nullable and always finish at a character
// boundary. Thus the next non-overlapping search starts at the last end,
// with no empty-match retry. On fallback, replay the whole unpublished
// batch through p2l_match_all, including its diagnostics and cursor.
func (p *directProgram) scan(input []byte, start int, opts MatchOption, dst []nativeSpan, stride int) (int, int) {
	if opts&^MatchNoUTFCheck != 0 || start < 0 || start > len(input) || !p.validStart(input, start, opts) {
		return -1, 0
	}
	if len(p.ops) == 1 && len(p.behind) == 0 {
		switch p.ops[0].kind {
		case OP_ANY, OP_ALLANY, OP_CHAR:
			return p.scanAtom(input, start, dst)
		}
	}
	n := 0
	for len(dst) >= stride && start < len(input) {
		rc := p.search(input, start, dst[:stride])
		if rc < 0 {
			return -1, 0
		}
		if rc == 0 {
			break
		}
		end := int(dst[0].end)
		if end <= start {
			return -1, 0
		}
		start = end
		dst = dst[stride:]
		n++
	}
	return n, start
}

func (p *directProgram) scanAtom(input []byte, start int, dst []nativeSpan) (int, int) {
	op := &p.ops[0]
	n := 0
	for n < len(dst) && start < len(input) {
		size := 0
		if op.kind == OP_CHAR {
			i := bytes.Index(input[start:], p.data(op))
			if i < 0 {
				break
			}
			start += i
			size = len(p.data(op))
		} else {
			if op.kind == OP_ANY && input[start] == '\n' {
				start++
				continue
			}
			size = charSize(input[start:], p.utf)
		}
		dst[n] = nativeSpan{uint64(start), uint64(start + size)}
		n++
		start += size
	}
	return n, start
}

// Only called after a full batch has validated the input of an unlimited
// scan. Above growResults' speculative cap a second linear pass can avoid
// repeated allocation and copying of the result slice. Keep the existing
// small capture chunks so retaining one result does not pin other spans.
func (l scanLease) atomCount(input []byte) int {
	if len(input) <= 32768 {
		return 0
	}
	p := l.re.direct.Load()
	if p == nil || len(p.ops) != 1 || len(p.behind) != 0 {
		return 0
	}
	op := &p.ops[0]
	switch op.kind {
	case OP_CHAR:
		return bytes.Count(input, p.data(op))
	case OP_ANY, OP_ALLANY:
		size := len(input)
		if p.utf {
			size = utf8.RuneCount(input)
		}
		if op.kind == OP_ANY {
			size -= bytes.Count(input, []byte{'\n'})
		}
		return size
	}
	return 0
}
