package treesitter

import (
	"bytes"
	"container/heap"
	"regexp"
	"slices"
	"strings"

	"github.com/ggstaxx/ggcode/syntax"
)

type compiledQuery struct {
	names    []string
	tokens   []syntax.Token
	patterns []patternInfo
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

type rawCapture struct {
	start, end int
	index      int
	pattern    int
}

type injectionRange struct {
	language   string
	start, end int
}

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
	for _, c := range caps {
		if c.index < 0 || c.index >= len(q.names) || strings.HasPrefix(q.names[c.index], "_") {
			continue
		}
		if c.end <= start || c.start >= end || c.end <= c.start {
			continue
		}
		out = append(out, c)
	}
	return out
}

// appendInjections appends the ranges that a match of an injection query
// marks as being in another language.
func (q *compiledQuery) appendInjections(out []injectionRange, pattern int, caps []rawCapture, src []byte) []injectionRange {
	contentIdx := slices.Index(q.names, "injection.content")
	if contentIdx < 0 {
		return out
	}
	lang := ""
	if pattern < len(q.patterns) {
		lang = q.patterns[pattern].props["injection.language"]
	}
	if langIdx := slices.Index(q.names, "injection.language"); lang == "" && langIdx >= 0 {
		for _, c := range caps {
			if c.index == langIdx {
				lang = strings.TrimSpace(string(captureBytes(src, c)))
				break
			}
		}
	}
	if lang == "" {
		return out
	}
	for _, c := range caps {
		if c.index == contentIdx && c.end > c.start && c.start >= 0 && c.end <= len(src) {
			out = append(out, injectionRange{language: lang, start: c.start, end: c.end})
		}
	}
	return out
}

func byPosition(a, b rawCapture) int {
	if a.start != b.start {
		return a.start - b.start
	}
	if a.end != b.end {
		return b.end - a.end
	}
	return a.pattern - b.pattern
}

func (p *patternInfo) holds(caps []rawCapture, src []byte) bool {
	for i := range p.preds {
		if !p.preds[i].holds(caps, src) {
			return false
		}
	}
	return true
}

func captureBytes(src []byte, c rawCapture) []byte {
	if c.start < 0 || c.end > len(src) || c.start > c.end {
		return nil
	}
	return src[c.start:c.end]
}

func nodesOf(caps []rawCapture, id uint32) []rawCapture {
	var out []rawCapture
	for _, c := range caps {
		if c.index == int(id) {
			out = append(out, c)
		}
	}
	return out
}

func (p *predicate) holds(caps []rawCapture, src []byte) bool {
	nodes := nodesOf(caps, p.capture)
	if p.kind == predAnyOf {
		for _, c := range nodes {
			if p.set[string(captureBytes(src, c))] == p.neg {
				return false
			}
		}
		return true
	}
	var others []rawCapture
	if p.other >= 0 {
		others = nodesOf(caps, uint32(p.other))
	}
	for i, c := range nodes {
		var ok bool
		switch {
		case p.kind == predMatch:
			ok = p.re.Match(captureBytes(src, c))
		case p.other >= 0:
			if i >= len(others) {
				break
			}
			ok = bytes.Equal(captureBytes(src, c), captureBytes(src, others[i]))
		default:
			ok = string(captureBytes(src, c)) == p.value
		}
		ok = ok != p.neg
		if p.any && ok {
			return true
		}
		if !p.any && !ok {
			return false
		}
	}
	return !p.any || len(nodes) == 0
}

// resolveSpans collapses overlapping tree-sitter captures into non-overlapping
// syntax.Spans using tree-sitter's precedence rules (innermost wins, later
// pattern wins for equal ranges) and merges adjacent identical tokens.
func resolveSpans(caps []rawCapture, tokens []syntax.Token) []syntax.Span {
	if len(caps) == 0 {
		return nil
	}
	pts := make([]int, 0, len(caps)*2)
	for _, c := range caps {
		if c.end > c.start {
			pts = append(pts, c.start, c.end)
		}
	}
	if len(pts) < 2 {
		return nil
	}
	slices.Sort(pts)
	pts = slices.Compact(pts)

	var out []syntax.Span
	h := &activeHeap{}
	j := 0
	for k := 0; k+1 < len(pts); k++ {
		a, b := pts[k], pts[k+1]
		for j < len(caps) && caps[j].start <= a {
			if caps[j].end > caps[j].start {
				heap.Push(h, j)
			}
			j++
		}
		for h.Len() > 0 && caps[(*h)[0]].end <= a {
			heap.Pop(h)
		}
		if h.Len() == 0 {
			continue
		}
		w := caps[(*h)[0]]
		tok := syntax.TokenPlain
		if w.index >= 0 && w.index < len(tokens) {
			tok = tokens[w.index]
		}
		if tok == syntax.TokenPlain {
			continue
		}
		if n := len(out); n > 0 && out[n-1].End == a && out[n-1].Token == tok {
			out[n-1].End = b
			continue
		}
		out = append(out, syntax.Span{Start: a, End: b, Token: tok})
	}
	return out
}

type activeHeap []int

func (h activeHeap) Len() int           { return len(h) }
func (h activeHeap) Less(i, j int) bool { return h[i] > h[j] }
func (h activeHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *activeHeap) Push(x any)        { *h = append(*h, x.(int)) }
func (h *activeHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}
