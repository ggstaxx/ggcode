package treesitter

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
	"github.com/ggstaxx/ggcode/treesitter/internal/shift16"
)

// document is a text that changes. It keeps what highlighting found out about
// the last version in order to look only at what is different in the next. The
// highlights are always those of the text as a whole.
type document struct {
	lang  LanguageID
	src   string
	spans []syntax.Span     // of src for injected sub-documents (depth > 0)
	hl    syntax.Highlights // cached immutable snapshot for the root document (depth == 0)
	valid bool

	// Most texts never change, so this is nil until one does.
	parsed *parsed

	// The parts in other languages, in order.
	inner   []*document
	scratch *docScratch // lazily allocated for documents with injections
}

// docScratch holds reusable staging buffers for documents with language
// injections so repeated incremental updates avoid re-allocating overlay and
// injection slices.
type docScratch struct {
	outer  []syntax.Span
	inner  []syntax.Span
	merged []syntax.Span
	parts  []part
	pieces []textRange
	docs   []*document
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
func (d *document) update(ctx context.Context, e *Engine, b *budget, src string, depth int) error {
	if d.valid && d.src == src {
		return nil
	}
	if err := b.check(0); err != nil {
		return err
	}
	w, err := e.acquireWorker(ctx)
	if err != nil {
		return err
	}
	first := !d.valid && d.parsed == nil
	d.valid = false
	var spans []syntax.Span
	var injs []injectionRange
	if first {
		spans, injs, err = w.highlightInto(e.set, b, d.lang, src, 0, len(src), depth < maxInjectionDepth)
	} else {
		if d.parsed == nil {
			d.parsed = new(parsed)
		}
		spans, injs, err = w.highlightAgain(e.set, b, d, src, depth < maxInjectionDepth)
	}
	if err != nil {
		e.releaseWorker(w)
		return err
	}
	if len(injs) == 0 || depth >= maxInjectionDepth {
		if depth == 0 {
			d.hl = syntax.SpansOf(len(src), spans)
			d.spans = nil
		} else {
			d.spans = append(d.spans[:0], syntax.NormalizeSpans(spans, len(src))...)
			d.hl = nil
		}
		e.releaseWorker(w)
		d.src, d.inner, d.valid = src, nil, true
		return nil
	}
	sc := d.scratch
	if sc == nil {
		sc = new(docScratch)
		d.scratch = sc
	}
	outer := append(sc.outer[:0], spans...)
	e.releaseWorker(w)

	parts, pieces := injectedPartsInto(sc.parts[:0], sc.pieces[:0], d.lang, injs, src, 0, len(src))
	old := d.inner
	d.inner = matchParts(old, parts, sc.docs[:0])
	clear(old)
	sc.docs = old[:0]

	inner := overlay{spans: sc.inner[:0], out: sc.merged[:0]}
	complete := true

	// Fan out stale sub-document updates across engine workers when there are
	// multiple non-trivial injections to highlight (e.g. Markdown code blocks).
	staleCount, staleBytes := 0, 0
	for i, p := range parts {
		if !d.inner[i].valid {
			staleCount++
			staleBytes += len(p.text)
		}
	}
	if e.cfg.workers > 1 && staleCount >= 2 && staleBytes >= 1024 {
		var nextIdx atomic.Int64
		var abortErr atomic.Pointer[error]
		var incomplete atomic.Bool
		numWorkers := min(staleCount, e.cfg.workers)
		var wg sync.WaitGroup
		wg.Add(numWorkers)
		for range numWorkers {
			go func() {
				defer wg.Done()
				for {
					if abortErr.Load() != nil {
						return
					}
					i := int(nextIdx.Add(1) - 1)
					if i >= len(parts) {
						return
					}
					sub := d.inner[i]
					if sub.valid {
						continue
					}
					p := &parts[i]
					text := p.text
					if len(p.pieces) == 1 {
						text = strings.Clone(text) // it must not keep the whole text alive
					}
					if err := sub.update(ctx, e, b, text, depth+1); err != nil {
						if isAbortError(err) {
							e := err
							abortErr.CompareAndSwap(nil, &e)
							return
						}
						sub.spans = nil
						incomplete.Store(true)
						continue
					}
					if !sub.valid {
						incomplete.Store(true)
					}
				}
			}()
		}
		wg.Wait()
		if ep := abortErr.Load(); ep != nil {
			clear(parts)
			sc.parts, sc.pieces = parts[:0], pieces[:0]
			sc.outer, sc.inner, sc.merged = outer[:0], inner.spans[:0], inner.out[:0]
			return *ep
		}
		if incomplete.Load() {
			complete = false
		}
		for i, p := range parts {
			if sub := d.inner[i]; len(sub.spans) > 0 {
				outer = inner.add(outer, sub.spans, p.pieces)
			}
		}
	} else {
		for i, p := range parts {
			sub := d.inner[i]
			if !sub.valid {
				text := p.text
				if len(p.pieces) == 1 {
					text = strings.Clone(text) // it must not keep the whole text alive
				}
				if err := sub.update(ctx, e, b, text, depth+1); err != nil {
					if isAbortError(err) {
						clear(parts)
						sc.parts, sc.pieces = parts[:0], pieces[:0]
						sc.outer, sc.inner, sc.merged = outer[:0], inner.spans[:0], inner.out[:0]
						return err
					}
					complete = false // leave it out, but try again next time
					continue
				}
				complete = complete && sub.valid
			}
			outer = inner.add(outer, sub.spans, p.pieces)
		}
	}
	merged := inner.flush(outer)
	norm := syntax.NormalizeSpans(merged, len(src))
	if depth == 0 {
		d.hl = syntax.SpansOf(len(src), norm)
		d.spans = nil
	} else {
		d.spans = append(d.spans[:0], norm...)
		d.hl = nil
	}
	clear(parts)
	sc.parts, sc.pieces = parts[:0], pieces[:0]
	sc.outer, sc.inner, sc.merged = merged[:0], inner.spans[:0], inner.out[:0]
	d.src, d.valid = src, complete
	return nil
}

// part is a text in another language inside of a text.
type part struct {
	lang   LanguageID
	text   string
	pieces []textRange // where the text comes from, in order
}

// offset returns the position in the part of a position in the outer text.
func (p *part) offset(at int) int {
	n := 0
	for _, r := range p.pieces {
		if at < r.end {
			return n + max(0, at-r.start)
		}
		n += r.end - r.start
	}
	return n
}

// injectedParts returns the injections in src that overlap [from, to).
func injectedParts(outer LanguageID, injs []injectionRange, src string, from, to int) []part {
	parts, _ := injectedPartsInto(nil, nil, outer, injs, src, from, to)
	return parts
}

func injectedPartsInto(parts []part, pieces []textRange, outer LanguageID, injs []injectionRange, src string, from, to int) ([]part, []textRange) {
	parts, pieces = parts[:0], pieces[:0]
	type key struct {
		pattern int32
		lang    LanguageID
	}
	var combined map[key]int
	for _, inj := range injs {
		if !inj.known || inj.lang == outer {
			continue
		}
		if inj.combined {
			k := key{inj.pattern, inj.lang}
			i, ok := combined[k]
			if !ok {
				if combined == nil {
					combined = map[key]int{}
				}
				i = len(parts)
				combined[k] = i
				parts = append(parts, part{lang: inj.lang})
			}
			parts[i].pieces = inj.appendPieces(parts[i].pieces, 0)
			continue
		}
		if inj.start >= to || inj.end <= from {
			continue
		}
		n := len(pieces)
		if pieces = inj.appendPieces(pieces, n); len(pieces) > n {
			parts = append(parts, part{lang: inj.lang, pieces: pieces[n:len(pieces):len(pieces)]})
		}
	}
	for i := range parts {
		p := &parts[i]
		if len(p.pieces) == 1 {
			p.text = src[p.pieces[0].start:p.pieces[0].end]
			continue
		}
		var b strings.Builder
		for _, r := range p.pieces {
			b.WriteString(src[r.start:r.end])
		}
		p.text = b.String()
	}
	if combined != nil {
		parts = slices.DeleteFunc(parts, func(p part) bool {
			return p.text == "" || !slices.ContainsFunc(p.pieces, func(r textRange) bool { return r.start < to && r.end > from })
		})
	}
	return parts, pieces
}

// appendPieces appends the range without its holes to pieces. Those from first
// on belong to the same part and stay in order.
func (r *injectionRange) appendPieces(pieces []textRange, first int) []textRange {
	at := r.start
	add := func(end int) {
		if len(pieces) > first {
			at = max(at, pieces[len(pieces)-1].end)
		}
		if at < end {
			if n := len(pieces); n > first && pieces[n-1].end == at {
				pieces[n-1].end = end
			} else {
				pieces = append(pieces, textRange{at, end})
			}
		}
	}
	for _, h := range r.holes {
		add(r.start + h.start)
		at = max(at, r.start+h.end)
	}
	add(r.end)
	return pieces
}

// matchParts returns a document for each part: an old one with the same text
// if possible, else one with a similar text, else a new one. All but the first
// kind are invalid.
func matchParts(old []*document, parts []part, dst []*document) []*document {
	out := dst[:0]
	if cap(out) < len(parts) {
		out = make([]*document, len(parts))
	} else {
		out = out[:len(parts)]
	}
	same := func(d *document, p part) bool { return d.valid && d.lang == p.lang && d.src == p.text }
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
	out   []syntax.Span
	end   int
}

// add adds the spans of a part that consists of the given pieces.
func (o *overlay) add(outer, inner []syntax.Span, pieces []textRange) []syntax.Span {
	if len(inner) == 0 {
		return outer
	}
	if pieces[0].start < o.end {
		// It overlaps an earlier one.
		outer = o.flush(outer)
	}
	begin := 0 // of the piece, in the part
	for _, s := range inner {
		for {
			r := pieces[0]
			end := begin + r.end - r.start
			if s.Start < end {
				o.spans = append(o.spans, syntax.Span{Start: s.Start - begin + r.start, End: min(s.End, end) - begin + r.start, Token: s.Token})
				if s.End <= end {
					break
				}
				s.Start = end
			}
			begin, pieces = end, pieces[1:]
		}
	}
	o.end = o.spans[len(o.spans)-1].End
	return outer
}

// flush merges buffered inner spans over outer in sorted, non-overlapping
// order and swaps the output buffer so repeated flushes reuse both slices.
func (o *overlay) flush(outer []syntax.Span) []syntax.Span {
	if len(o.spans) == 0 {
		return outer
	}
	merged := overlaySpansInto(o.out[:0], outer, o.spans)
	o.out = outer[:0]
	o.spans = o.spans[:0]
	o.end = 0
	return merged
}

// highlightAgain is highlight for a document that has been parsed before.
func (w *worker) highlightAgain(set *langSet, b *budget, d *document, src string, wantInjections bool) (spans []syntax.Span, injs []injectionRange, err error) {
	if err := b.check(0); err != nil {
		return nil, nil, err
	}
	p := d.parsed
	p.parser.Check, w.matcher.Check = b.fn, b.fn
	parsing := true
	defer func() {
		p.parser.Check, w.matcher.Check = nil, nil
		if r := recover(); r != nil {
			*w = worker{}
			parsing = false
			spans, injs, err = nil, nil, trapError(set, d.lang, r)
		}
		if err != nil && !parsing {
			// The tree and the matches do not belong together any more.
			d.parsed = nil
		}
	}()

	g := set.grammar(d.lang)
	highlights, injections, err := g.loadQueries(set.config(d.lang))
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

	k := 0
	captures, err := w.runHighlights(highlights, tree, src, 0, len(src), segments, func(s lr.Segment) {
		endRoot := s.Old + s.To - s.From
		for k < len(p.captures) && p.captures[k].root < s.Old {
			k++
		}
		start := k
		for k < len(p.captures) && p.captures[k].root < endRoot {
			k++
		}
		if count := k - start; count > 0 {
			base := len(w.runCaps)
			if cap(w.runCaps) < base+count {
				w.runCaps = slices.Grow(w.runCaps, count)
			}
			w.runCaps = w.runCaps[:base+count]
			off := uint32(s.Offset)
			shift16.Copy(w.runCaps[base:], p.captures[start:k], off, off, s.From-s.Old)
		}
	}, p.spareCaps[:0])
	if err != nil {
		return nil, nil, err
	}
	p.captures, p.spareCaps = captures, p.captures

	if wantInjections && injections != nil {
		k := 0
		injs, err = w.runInjections(set, injections, tree, src, 0, len(src), segments, func(s lr.Segment) {
			for k < len(p.injections) && p.injections[k].root < s.Old {
				k++
			}
			for ; k < len(p.injections) && p.injections[k].root < s.Old+s.To-s.From; k++ {
				i := p.injections[k]
				i.start, i.end, i.root = i.start+s.Offset, i.end+s.Offset, i.root-s.Old+s.From
				w.runInjs = append(w.runInjs, i)
			}
		}, p.spareInjs[:0])
		if err != nil {
			return nil, nil, err
		}
		p.injections, p.spareInjs = injs, p.injections
	}
	p.sorted = append(p.sorted[:0], captures...)
	return w.resolve(p.sorted, highlights.tokens), injs, nil
}
