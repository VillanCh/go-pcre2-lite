package regexp2

import lib "github.com/VillanCh/go-pcre2-lite/internal/pcre2lite"

// Backend identifies the selected execution path, "cgo" or "wasm".
const Backend = lib.Backend

// MatchBatch is the independent-record form of MatchBytes. The result reuses
// dst[:0] and belongs to the caller. On error, len(results) is the failed
// record's index. All records use the same compiled program and limits.
func (r *Regexp) MatchBatch(dst []bool, inputs [][]byte) ([]bool, error) {
	p := r.current.Load()
	out := reuseBools(dst, len(inputs))
	for len(out) < len(inputs) {
		if len(p.lookbehinds) == 0 {
			part, e := p.re.MatchBatch(out[len(out):], inputs[len(out):])
			out = out[:len(out)+len(part)]
			if e != lib.ErrBadUTF {
				return out, e
			}
		}
		// MatchBytes normalizes malformed UTF. Retry only this record and
		// resume batching afterwards. ECMAScript callbacks also run here.
		ok, e := p.matchBytes(inputs[len(out)])
		if e != nil {
			return out, e
		}
		out = append(out, ok)
	}
	return out, nil
}

// MatchRecords matches contiguous records with the semantics of MatchBytes.
// Exclusive byte ends are relative to data. Repeating an end matches an empty
// record. A decreasing or out-of-bounds end returns pcre2lite.ErrBadOffset.
// The returned prefix reuses dst[:0]. On error len(results) is the failing
// index. Data after the final end is ignored.
func (r *Regexp) MatchRecords(dst []bool, data []byte, ends []int) ([]bool, error) {
	p := r.current.Load()
	if len(p.lookbehinds) == 0 {
		out, e := p.re.MatchRecords(dst, data, ends)
		if e != lib.ErrBadUTF {
			return out, e
		}
		// Preserve indices relative to the original data even if the
		// malformed record expands during UTF normalization.
		return p.matchRecordTail(out, data, ends)
	}
	return p.matchRecordTail(reuseBools(dst, len(ends)), data, ends)
}

func (p *program) matchRecordTail(out []bool, data []byte, ends []int) ([]bool, error) {
	start := 0
	if len(out) > 0 {
		start = ends[len(out)-1]
	}
	for _, end := range ends[len(out):] {
		if end < start || end > len(data) {
			return out, lib.ErrBadOffset
		}
		ok, e := p.matchBytes(data[start:end])
		if e != nil {
			return out, e
		}
		out = append(out, ok)
		start = end
	}
	return out, nil
}

func reuseBools(dst []bool, n int) []bool {
	if cap(dst) < n {
		return make([]bool, 0, n)
	}
	return dst[:0]
}
