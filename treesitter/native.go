package treesitter

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/bashlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/clang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/cpplang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/csslang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/difflang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/golang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/htmllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/jslang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/jsonlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/mdinline"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/mdlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/pylang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/rustlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/sqllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/tomllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/tslang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/tsxlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/yamllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

// natives holds the generated Go parsers.
var natives = [langCount]*nativeLanguage{
	LangGo:             {load: golang.Language},
	LangRust:           {load: rustlang.Language},
	LangPython:         {load: pylang.Language},
	LangJavaScript:     {load: jslang.Language},
	LangTypeScript:     {load: tslang.Language},
	LangTSX:            {load: tsxlang.Language},
	LangJSON:           {load: jsonlang.Language},
	LangYAML:           {load: yamllang.Language},
	LangTOML:           {load: tomllang.Language},
	LangSQL:            {load: sqllang.Language},
	LangBash:           {load: bashlang.Language},
	LangCSS:            {load: csslang.Language},
	LangHTML:           {load: htmllang.Language},
	LangC:              {load: clang.Language},
	LangCPP:            {load: cpplang.Language},
	LangMarkdown:       {load: mdlang.Language},
	LangMarkdownInline: {load: mdinline.Language},
	LangDiff:           {load: difflang.Language},
}

// nativeLanguage is a grammar with its queries, shared by all workers.
type nativeLanguage struct {
	load func() *lr.Language

	once       sync.Once
	highlights *nativeQuery
	injections *nativeQuery // may be nil
	err        error
}

type nativeQuery struct {
	*lr.Query
	compiledQuery
}

func (l *nativeLanguage) queries(id LanguageID) (highlights, injections *nativeQuery, err error) {
	l.once.Do(func() {
		key := catalog[id].Key
		src, ok := readQueryFile(key, "highlights.scm")
		if !ok {
			l.err = fmt.Errorf("treesitter: missing highlights.scm for %s", key)
			return
		}
		if l.highlights, l.err = compileNative(l.load(), src); l.err != nil {
			l.err = fmt.Errorf("treesitter: compile %s highlights: %w", key, l.err)
			return
		}
		if src, ok := readQueryFile(key, "injections.scm"); ok {
			// As with the Wasm parsers, a broken injection query only disables
			// injections.
			l.injections, _ = compileNative(l.load(), src)
		}
	})
	return l.highlights, l.injections, l.err
}

func compileNative(l *lr.Language, src string) (*nativeQuery, error) {
	c, err := lr.NewQuery(l, src)
	if err != nil {
		return nil, err
	}
	q := &nativeQuery{Query: c}
	q.names = c.Captures
	for _, name := range c.Captures {
		q.tokens = append(q.tokens, syntax.MapCapture(name))
	}
	q.patterns = make([]patternInfo, len(c.Patterns))
	for i, p := range c.Patterns {
		for _, pred := range p.Predicates {
			args := make([]predArg, len(pred))
			for j, a := range pred {
				if a.Capture >= 0 {
					args[j] = predArg{capture: true, id: uint32(a.Capture)}
				} else {
					args[j] = predArg{str: a.Text}
				}
			}
			q.addPredicate(i, args)
		}
	}
	return q, nil
}

// nativeWorker is the reusable memory of one worker.
type nativeWorker struct {
	parser  lr.Parser
	matcher lr.Matcher
	tree    lr.Tree
	caps    []rawCapture
}

func (w *nativeWorker) highlight(ctx context.Context, cfg *engineConfig, id LanguageID, src []byte, from, to int, wantInjections bool) (spans []syntax.Span, injs []injectionRange, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var deadline time.Time
	if cfg.timeout > 0 {
		deadline = time.Now().Add(cfg.timeout)
	}
	used := uint64(0)
	check := func(steps int) error {
		if used += uint64(steps); cfg.stepBudget > 0 && used > cfg.stepBudget {
			return ErrStepLimit
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return ErrTimeout
		}
		return nil
	}
	w.parser.Check, w.matcher.Check = check, check
	defer func() {
		w.parser.Check, w.matcher.Check = nil, nil
		// Translated C scanners panic where C would read outside an array.
		if r := recover(); r != nil {
			*w = nativeWorker{}
			spans, injs, err = nil, nil, fmt.Errorf("treesitter: parse %s: %v", catalog[id].Key, r)
		}
	}()

	l := natives[id]
	highlights, injections, err := l.queries(id)
	if err != nil {
		return nil, nil, err
	}
	if err := w.parser.Parse(l.load(), string(src), &w.tree); err != nil {
		return nil, nil, err
	}
	var out []rawCapture
	err = w.matches(highlights, src, from, to, func(_ int, caps []rawCapture) {
		out = highlights.appendCaptures(out, caps, from, to)
	})
	if err != nil {
		return nil, nil, err
	}
	slices.SortStableFunc(out, byPosition)
	spans = resolveSpans(out, highlights.tokens)
	if wantInjections && injections != nil {
		err = w.matches(injections, src, from, to, func(pattern int, caps []rawCapture) {
			injs = injections.appendInjections(injs, pattern, caps, src)
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return spans, injs, nil
}

// matches calls f for the matches whose predicates hold.
func (w *nativeWorker) matches(q *nativeQuery, src []byte, from, to int, f func(pattern int, caps []rawCapture)) error {
	return w.matcher.Run(q.Query, &w.tree, from, to, func(pattern int, captures []lr.Capture) error {
		w.caps = w.caps[:0]
		for _, c := range captures {
			n := &w.tree.Nodes[c.Node]
			w.caps = append(w.caps, rawCapture{start: int(n.Start), end: int(n.End), index: int(c.ID), pattern: pattern})
		}
		if q.compiledQuery.patterns[pattern].holds(w.caps, src) {
			f(pattern, w.caps)
		}
		return nil
	})
}
