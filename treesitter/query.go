package treesitter

import (
	"strings"
	"unsafe"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
	"github.com/ironpark/ggrep/regexp"
)

type compiledQuery struct {
	names    []string
	tokens   []syntax.Token
	patterns []patternInfo

	// Helix leaves the text of all child nodes out of an injection, unless
	// the query says otherwise. The queries of the other languages are made
	// for editors that only leave out named ones.
	helix bool
}

type patternInfo struct {
	preds []predicate
	props map[string]string
}

type predKind uint8

const (
	predEq predKind = iota
	predMatch
	predAnyOf
)

type predicate struct {
	kind    predKind
	neg     bool
	any     bool
	capture uint32
	other   int // capture id for #eq? @a @b, else -1
	value   string
	re      *regexp.Regexp
	set     map[string]bool
}

type predArg struct {
	capture bool
	id      uint32
	str     string
}

// rawCapture is 16 bytes so {start, end, root, index|pattern} fits in one
// 128-bit SIMD register for bulk relocation during incremental highlighting.
type rawCapture struct {
	start, end, root uint32
	index, pattern   uint16
}

// Compile-time check that rawCapture remains 16 bytes for shift16.Copy.
var _ [16]byte = [unsafe.Sizeof(rawCapture{})]byte{}

// injectionRange is a node whose text is in another language.
type injectionRange struct {
	language   string // as the query or the text calls it
	lang       LanguageID
	known      bool // whether there is such a language
	combined   bool // with the others of the same pattern and language
	pattern    int32
	start, end int
	holes      []textRange // relative to start; not part of it
	root       uint32      // as in rawCapture
}

type textRange struct{ start, end int }

func (q *compiledQuery) addPredicate(pattern int, args []predArg) {
	if len(args) == 0 || args[0].capture {
		return
	}
	op := args[0].str
	args = args[1:]
	pi := &q.patterns[pattern]

	if op == "set!" {
		if len(args) > 0 && args[0].capture {
			args = args[1:]
		}
		if len(args) == 0 {
			return
		}
		if pi.props == nil {
			pi.props = map[string]string{}
		}
		v := ""
		if len(args) > 1 && !args[1].capture {
			v = args[1].str
		}
		pi.props[args[0].str] = v
		return
	}

	p := predicate{other: -1}
	name := op
	if n, ok := strings.CutPrefix(name, "any-"); ok && n != "of?" {
		p.any, name = true, n
	}
	if n, ok := strings.CutPrefix(name, "not-"); ok {
		p.neg, name = true, n
	}
	switch name {
	case "eq?":
		p.kind = predEq
	case "match?":
		p.kind = predMatch
	case "any-of?":
		p.kind = predAnyOf
	default:
		return
	}
	if len(args) < 2 || !args[0].capture {
		return
	}
	p.capture = args[0].id
	switch p.kind {
	case predEq:
		if len(args) != 2 {
			return
		}
		if args[1].capture {
			p.other = int(args[1].id)
		} else {
			p.value = args[1].str
		}
	case predMatch:
		if len(args) != 2 || args[1].capture {
			return
		}
		re, err := regexp.Compile(args[1].str)
		if err != nil {
			// Skip PCRE-only regexes unsupported by Go RE2 rather than failing
			// the entire language's highlights.
			return
		}
		p.re = re
	case predAnyOf:
		p.set = make(map[string]bool, len(args)-1)
		for _, a := range args[1:] {
			if a.capture {
				return
			}
			p.set[a.str] = true
		}
	}
	pi.preds = append(pi.preds, p)
}

// appendCaptures appends the captures of a match that highlight something in
// [start, end).
func (q *compiledQuery) appendCaptures(out, caps []rawCapture, start, end int) []rawCapture {
	ustart, uend := uint32(start), uint32(end)
	for _, c := range caps {
		if int(c.index) >= len(q.names) || strings.HasPrefix(q.names[c.index], "_") {
			continue
		}
		if c.end <= ustart || c.start >= uend || c.end <= c.start {
			continue
		}
		out = append(out, c)
	}
	return out
}

// appendInjections appends the ranges that a match of an injection query
// marks as being in another language. nodes has the nodes of caps.
func (q *compiledQuery) appendInjections(set *langSet, out []injectionRange, pattern int, root uint32, caps []rawCapture, nodes []lr.Capture, tree *lr.Tree, src string) []injectionRange {
	props := q.patterns[pattern].props
	spec := syntax.DocumentSpec{Language: props["injection.language"]}
	for _, c := range caps {
		if spec.Language != "" {
			break
		}
		switch text := captureText(src, c); q.names[c.index] {
		case "injection.language":
			spec.Language = strings.TrimSpace(text)
		case "injection.shebang":
			spec.FirstLine = text
		}
	}
	if spec == (syntax.DocumentSpec{}) {
		return out
	}
	cfg, known := set.lookup(spec)
	_, combined := props["injection.combined"]
	_, all := props["injection.include-children"]
	_, unnamed := props["injection.include-unnamed-children"]
	for i, c := range caps {
		if q.names[c.index] != "injection.content" || c.end <= c.start || int(c.end) > len(src) {
			continue
		}
		r := injectionRange{language: spec.Language, lang: cfg.ID, known: known, combined: combined, pattern: int32(pattern), start: int(c.start), end: int(c.end), root: root}
		if !all {
			n := nodes[i].Node
			for k := n + 1; k < tree.Nodes[n].Next; k = tree.Nodes[k].Next {
				if c := &tree.Nodes[k]; c.End > c.Start && (q.helix && !unnamed || c.Flags()&lr.Named != 0) {
					r.holes = append(r.holes, textRange{int(c.Start) - r.start, int(c.End) - r.start})
				}
			}
		}
		out = append(out, r)
	}
	return out
}

func captureLess(a, b rawCapture) bool {
	ka := uint64(a.start)<<32 | uint64(^a.end)
	kb := uint64(b.start)<<32 | uint64(^b.end)
	if ka != kb {
		return ka < kb
	}
	return a.pattern < b.pattern
}

// sortCaptures stably sorts caps by (start asc, end desc, pattern asc).
// Captures from pre-order tree traversal are almost sorted, so a fast bounded
// insertion pass handles the common case in O(N) before falling back to a
// scratch-backed stable merge sort for long-distance inversions.
func sortCaptures(caps, scratch []rawCapture) []rawCapture {
	n := len(caps)
	if n < 2 {
		return scratch
	}
	const maxShift = 32
	for i := 1; i < n; i++ {
		v := caps[i]
		if !captureLess(v, caps[i-1]) {
			continue
		}
		limit := max(0, i-maxShift)
		j := i - 1
		for j > limit && captureLess(v, caps[j-1]) {
			j--
		}
		if j == limit && limit > 0 && captureLess(v, caps[j-1]) {
			// Long-distance inversion: finish with stable bottom-up merge sort.
			return mergeSortCaptures(caps, scratch)
		}
		copy(caps[j+1:i+1], caps[j:i])
		caps[j] = v
	}
	return scratch
}

func mergeSortCaptures(caps, scratch []rawCapture) []rawCapture {
	n := len(caps)
	const run = 32
	for lo := 0; lo < n; lo += run {
		hi := min(lo+run, n)
		for i := lo + 1; i < hi; i++ {
			v := caps[i]
			j := i
			for j > lo && captureLess(v, caps[j-1]) {
				caps[j] = caps[j-1]
				j--
			}
			caps[j] = v
		}
	}
	if cap(scratch) < n {
		scratch = make([]rawCapture, n)
	} else {
		scratch = scratch[:n]
	}
	src, dst := caps, scratch
	for width := run; width < n; width <<= 1 {
		for lo := 0; lo < n; lo += width << 1 {
			mid := min(lo+width, n)
			hi := min(lo+(width<<1), n)
			if mid >= hi || !captureLess(src[mid], src[mid-1]) {
				copy(dst[lo:hi], src[lo:hi])
				continue
			}
			i, j, k := lo, mid, lo
			for i < mid && j < hi {
				if captureLess(src[j], src[i]) {
					dst[k] = src[j]
					j++
				} else {
					dst[k] = src[i]
					i++
				}
				k++
			}
			k += copy(dst[k:hi], src[i:mid])
			copy(dst[k:hi], src[j:hi])
		}
		src, dst = dst, src
	}
	if &src[0] != &caps[0] {
		copy(caps, src)
	}
	return scratch
}

func (p *patternInfo) holds(caps []rawCapture, src string) bool {
	for i := range p.preds {
		if !p.preds[i].holds(caps, src) {
			return false
		}
	}
	return true
}

func captureText(src string, c rawCapture) string {
	if int(c.end) > len(src) || c.start > c.end {
		return ""
	}
	return src[c.start:c.end]
}

func (p *predicate) holds(caps []rawCapture, src string) bool {
	if p.other >= 0 {
		return p.holdsEqCapture(caps, src)
	}
	capID := uint16(p.capture)
	found := false
	for _, c := range caps {
		if c.index != capID {
			continue
		}
		found = true
		text := captureText(src, c)
		var ok bool
		switch p.kind {
		case predAnyOf:
			ok = p.set[text]
		case predMatch:
			ok = p.re.MatchString(text)
		default:
			ok = text == p.value
		}
		ok = ok != p.neg
		if p.any && ok {
			return true
		}
		if !p.any && !ok {
			return false
		}
	}
	return !p.any || !found
}

func (p *predicate) holdsEqCapture(caps []rawCapture, src string) bool {
	capID, otherID := uint16(p.capture), uint16(p.other)
	found := false
	j := 0
	for _, c := range caps {
		if c.index != capID {
			continue
		}
		found = true
		for j < len(caps) && caps[j].index != otherID {
			j++
		}
		ok := false
		if j < len(caps) {
			ok = captureText(src, c) == captureText(src, caps[j])
			j++
		}
		ok = ok != p.neg
		if p.any && ok {
			return true
		}
		if !p.any && !ok {
			return false
		}
	}
	if found && !p.any {
		for ; j < len(caps); j++ {
			if caps[j].index == otherID {
				return p.neg
			}
		}
	}
	return !p.any || !found
}

// resolveSpans collapses overlapping tree-sitter captures into non-overlapping
// syntax.Spans using tree-sitter's precedence rules (innermost wins, later
// pattern wins for equal ranges) and merges adjacent identical tokens.
// dst and open are scratch buffers reused by the caller.
func resolveSpans(caps []rawCapture, tokens []syntax.Token, dst []syntax.Span, open []int32) ([]syntax.Span, []int32) {
	out := dst[:0]
	open = open[:0]
	if len(caps) == 0 {
		return out, open
	}
	// The captures that have started, the latest last. Those that have ended
	// are removed when they come to the top.
	at := uint32(0)
	advance := func(to uint32) {
		for at < to {
			if len(open) == 0 {
				at = to
				return
			}
			c := &caps[open[len(open)-1]]
			if c.end <= at {
				open = open[:len(open)-1]
				continue
			}
			end := min(c.end, to)
			tok := syntax.TokenPlain
			if int(c.index) < len(tokens) {
				tok = tokens[c.index]
			}
			if n := len(out); tok == syntax.TokenPlain {
				// no span
			} else if n > 0 && out[n-1].End == int(at) && out[n-1].Token == tok {
				out[n-1].End = int(end)
			} else {
				out = append(out, syntax.Span{Start: int(at), End: int(end), Token: tok})
			}
			at = end
		}
	}
	last := uint32(0)
	for i := range caps {
		if c := &caps[i]; c.end > c.start {
			advance(c.start)
			open = append(open, int32(i))
			last = max(last, c.end)
		}
	}
	advance(last)
	return out, open
}
