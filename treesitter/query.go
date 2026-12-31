package treesitter

import (
	"bytes"
	"slices"
	"strings"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ironpark/ggrep/regexp"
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
	index      int32
	pattern    int32
	root       uint32 // node of the tree where the match starts
}

type injectionRange struct {
	language   string
	start, end int
	root       uint32 // as in rawCapture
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
		if c.index < 0 || int(c.index) >= len(q.names) || strings.HasPrefix(q.names[c.index], "_") {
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
func (q *compiledQuery) appendInjections(out []injectionRange, pattern int, root uint32, caps []rawCapture, src []byte) []injectionRange {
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
			if int(c.index) == langIdx {
				lang = strings.TrimSpace(string(captureBytes(src, c)))
				break
			}
		}
	}
	if lang == "" {
		return out
	}
	for _, c := range caps {
		if int(c.index) == contentIdx && c.end > c.start && c.start >= 0 && c.end <= len(src) {
			out = append(out, injectionRange{language: lang, start: c.start, end: c.end, root: root})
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
	return int(a.pattern) - int(b.pattern)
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
		if c.index == int32(id) {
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
	out := make([]syntax.Span, 0, len(caps))
	// The captures that have started, the latest last. Those that have ended
	// are removed when they come to the top.
	var open []int32
	at := 0
	advance := func(to int) {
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
			if c.index >= 0 && int(c.index) < len(tokens) {
				tok = tokens[c.index]
			}
			if n := len(out); tok == syntax.TokenPlain {
				// no span
			} else if n > 0 && out[n-1].End == at && out[n-1].Token == tok {
				out[n-1].End = end
			} else {
				out = append(out, syntax.Span{Start: at, End: end, Token: tok})
			}
			at = end
		}
	}
	last := 0
	for i := range caps {
		if c := &caps[i]; c.end > c.start {
			advance(c.start)
			open = append(open, int32(i))
			last = max(last, c.end)
		}
	}
	advance(last)
	return out
}
