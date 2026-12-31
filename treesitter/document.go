package treesitter

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

// document is a text that changes. It keeps what highlighting found out about
// the last version in order to look only at what is different in the next. The
// highlights are always those of the text as a whole.
type document struct {
	lang  LanguageID
	src   string
	spans []syntax.Span // of src, including injected languages
	valid bool

	// Most texts never change, so this is nil until one does.
	parsed *parsed

	// The parts in other languages, in order.
	inner []*document
}

// parsed is the syntax tree of a document and the matches in it.
type parsed struct {
	parser lr.Parser
	trees  [2]lr.Tree // trees[0] is the current one

	captures   []rawCapture
	injections []injectionRange
	sorted     []rawCapture
	spareCaps  []rawCapture
	spareInjs  []injectionRange
}

// update highlights src. Which edits led to it does not matter: comparing the
// texts takes next to no time.
func (d *document) update(ctx context.Context, e *Engine, src string, depth int) error {
	if d.valid && d.src == src {
		return nil
	}
	w, err := e.acquireWorker(ctx)
	if err != nil {
		return err
	}
	first := !d.valid && d.parsed == nil
	d.valid = false
	bytes := []byte(src)
	var spans []syntax.Span
	var injs []injectionRange
	if first {
		spans, injs, err = w.highlight(ctx, &e.cfg, d.lang, bytes, 0, len(bytes), depth < maxInjectionDepth)
	} else {
		if d.parsed == nil {
			d.parsed = new(parsed)
		}
		spans, injs, err = w.highlightAgain(ctx, &e.cfg, d, src, bytes, depth < maxInjectionDepth)
	}
	e.releaseWorker(w)
	if err != nil {
		return err
	}

	parts := injectedParts(d.lang, injs, 0, len(src))
	old := d.inner
	d.inner = matchParts(old, parts, src)
	var inner overlay
	complete := true
	for i, p := range parts {
		sub := d.inner[i]
		if !sub.valid {
			// The part must not keep the whole text alive.
			if err := sub.update(ctx, e, strings.Clone(src[p.start:p.end]), depth+1); err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return err
				}
				complete = false // leave it out, but try again next time
				continue
			}
		}
		spans = inner.add(spans, sub.spans, p.start)
	}
	d.src, d.spans, d.valid = src, syntax.NormalizeSpans(inner.flush(spans), len(src)), complete
	return nil
}

// part is a range of a text in another language.
type part struct {
	lang       LanguageID
	start, end int
}

// injectedParts returns the injections that overlap [from, to) and whose
// language is known.
func injectedParts(outer LanguageID, injs []injectionRange, from, to int) []part {
	var parts []part
	for _, inj := range injs {
		if inj.end <= inj.start || inj.start >= to || inj.end <= from {
			continue
		}
		target, ok := Lookup(syntax.DocumentSpec{Language: inj.language})
		if ok && target.ID != outer {
			parts = append(parts, part{target.ID, inj.start, inj.end})
		}
	}
	return parts
}

// matchParts returns a document for each part: an old one with the same text
// if possible, else one with a similar text, else a new one. All but the first
// kind are invalid.
func matchParts(old []*document, parts []part, src string) []*document {
	out := make([]*document, len(parts))
	same := func(d *document, p part) bool { return d.valid && d.lang == p.lang && d.src == src[p.start:p.end] }
	from := 0
	for from < min(len(old), len(parts)) && same(old[from], parts[from]) {
		out[from] = old[from]
		from++
	}
	end, endOld := len(parts), len(old)
	for end > from && endOld > from && same(old[endOld-1], parts[end-1]) {
		end--
		endOld--
		out[end] = old[endOld]
	}
	rest := old[from:endOld]
	for i := from; i < end; i++ {
		k := slices.IndexFunc(rest, func(d *document) bool { return d.lang == parts[i].lang })
		if k < 0 {
			out[i] = &document{lang: parts[i].lang}
			continue
		}
		out[i], rest = rest[k], rest[k+1:]
		if !same(out[i], parts[i]) {
			out[i].stale()
		}
	}
	return out
}

// stale marks a document whose text has changed.
func (d *document) stale() {
	if d.valid && d.parsed == nil {
		d.parsed = new(parsed)
	}
	d.valid = false
}

// overlay collects the spans of injected languages, to be laid over those of
// the outer one at once.
type overlay struct {
	spans []syntax.Span
	end   int
}

func (o *overlay) add(outer, inner []syntax.Span, offset int) []syntax.Span {
	if len(inner) == 0 {
		return outer
	}
	if offset < o.end {
		// It overlaps an earlier one.
		outer = o.flush(outer)
		slices.SortFunc(outer, func(a, b syntax.Span) int { return a.Start - b.Start })
	}
	for _, s := range inner {
		o.spans = append(o.spans, syntax.Span{Start: s.Start + offset, End: s.End + offset, Token: s.Token})
	}
	o.end = o.spans[len(o.spans)-1].End
	return outer
}

// flush returns the spans in no particular order.
func (o *overlay) flush(outer []syntax.Span) []syntax.Span {
	if len(o.spans) == 0 {
		return outer
	}
	outer = overlaySpans(outer, o.spans)
	*o = overlay{}
	return outer
}

// highlightAgain is highlight for a document that has been parsed before.
func (w *worker) highlightAgain(ctx context.Context, cfg *engineConfig, d *document, src string, bytes []byte, wantInjections bool) (spans []syntax.Span, injs []injectionRange, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	p := d.parsed
	check := newCheck(ctx, cfg)
	p.parser.Check, w.matcher.Check = check, check
	parsing := true
	defer func() {
		p.parser.Check, w.matcher.Check = nil, nil
		if r := recover(); r != nil {
			*w = worker{}
			parsing = false
			spans, injs, err = nil, nil, trapError(d.lang, r)
		}
		if err != nil && !parsing {
			// The tree and the matches do not belong together any more.
			d.parsed = nil
		}
	}()

	g := grammars[d.lang]
	highlights, injections, err := g.queries(d.lang)
	if err != nil {
		return nil, nil, err
	}
	segments, err := p.parser.Update(g.load(), src, &p.trees[0], &p.trees[1])
	if err != nil {
		return nil, nil, err // the last tree is still there
	}
	parsing = false
	p.trees[0], p.trees[1] = p.trees[1], p.trees[0]
	tree := &p.trees[0]

	captures := p.spareCaps[:0]
	k := 0
	err = w.run(highlights, tree, bytes, 0, len(bytes), segments, func(s lr.Segment) {
		for k < len(p.captures) && p.captures[k].root < s.Old {
			k++
		}
		for ; k < len(p.captures) && p.captures[k].root < s.Old+s.To-s.From; k++ {
			c := p.captures[k]
			c.start, c.end, c.root = c.start+s.Offset, c.end+s.Offset, c.root-s.Old+s.From
			captures = append(captures, c)
		}
	}, func(_ int, _ uint32, caps []rawCapture) {
		captures = highlights.appendCaptures(captures, caps, 0, len(bytes))
	})
	if err != nil {
		return nil, nil, err
	}
	p.captures, p.spareCaps = captures, p.captures

	if wantInjections && injections != nil {
		injs = p.spareInjs[:0]
		k := 0
		err = w.run(injections, tree, bytes, 0, len(bytes), segments, func(s lr.Segment) {
			for k < len(p.injections) && p.injections[k].root < s.Old {
				k++
			}
			for ; k < len(p.injections) && p.injections[k].root < s.Old+s.To-s.From; k++ {
				i := p.injections[k]
				i.start, i.end, i.root = i.start+s.Offset, i.end+s.Offset, i.root-s.Old+s.From
				injs = append(injs, i)
			}
		}, func(pattern int, root uint32, caps []rawCapture) {
			injs = injections.appendInjections(injs, pattern, root, caps, bytes)
		})
		if err != nil {
			return nil, nil, err
		}
		p.injections, p.spareInjs = injs, p.injections
	}
	p.sorted = append(p.sorted[:0], captures...)
	slices.SortStableFunc(p.sorted, byPosition)
	return resolveSpans(p.sorted, highlights.tokens), injs, nil
}
