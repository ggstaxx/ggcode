package treesitter

import (
	"context"
	"fmt"
	"slices"
	"strings"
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

// grammars holds the generated parsers.
var grammars = [langCount]*grammar{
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

// grammar is a grammar with its queries, shared by all workers.
type grammar struct {
	load func() *lr.Language

	once       sync.Once
	highlights *grammarQuery
	injections *grammarQuery // may be nil
	err        error
}

type grammarQuery struct {
	*lr.Query
	compiledQuery
}

func (l *grammar) queries(id LanguageID) (highlights, injections *grammarQuery, err error) {
	l.once.Do(func() {
		cfg := id.config()
		key := cfg.Key
		src, ok := cfg.readQueryFile("highlights.scm")
		if !ok {
			l.err = fmt.Errorf("treesitter: missing highlights.scm for %s", key)
			return
		}
		if l.highlights, l.err = compileQuery(l.load(), src); l.err != nil {
			l.err = fmt.Errorf("treesitter: compile %s highlights: %w", key, l.err)
			return
		}
		if src, ok := cfg.readQueryFile("injections.scm"); ok {
			// A broken injection query only disables injections.
			if l.injections, _ = compileQuery(l.load(), src); l.injections != nil {
				l.injections.helix = strings.HasPrefix(cfg.queries, "helix/")
			}
		}
	})
	return l.highlights, l.injections, l.err
}

func compileQuery(l *lr.Language, src string) (*grammarQuery, error) {
	c, err := lr.NewQuery(l, src)
	if err != nil {
		return nil, err
	}
	q := &grammarQuery{Query: c}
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

// worker highlights one text at a time and reuses its memory.
type worker struct {
	parser  lr.Parser
	matcher lr.Matcher
	tree    lr.Tree
	caps    []rawCapture
}

// newCheck returns a function that enforces the limits of an update, given the
// steps since its last call.
func newCheck(ctx context.Context, cfg *engineConfig) func(steps int) error {
	var deadline time.Time
	if cfg.timeout > 0 {
		deadline = time.Now().Add(cfg.timeout)
	}
	used := uint64(0)
	return func(steps int) error {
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
}

// trapError is the error for a panic. Translated C scanners panic where C
// would read outside an array.
func trapError(id LanguageID, r any) error {
	return fmt.Errorf("%w: %s: %v", ErrTrap, id.config().Key, r)
}

func (w *worker) highlight(ctx context.Context, cfg *engineConfig, id LanguageID, src string, from, to int, wantInjections bool) (spans []syntax.Span, injs []injectionRange, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	check := newCheck(ctx, cfg)
	w.parser.Check, w.matcher.Check = check, check
	defer func() {
		w.parser.Check, w.matcher.Check = nil, nil
		if r := recover(); r != nil {
			*w = worker{}
			spans, injs, err = nil, nil, trapError(id, r)
		}
	}()

	l := id.grammar()
	highlights, injections, err := l.queries(id)
	if err != nil {
		return nil, nil, err
	}
	if err := w.parser.Parse(l.load(), src, &w.tree); err != nil {
		return nil, nil, err
	}
	var out []rawCapture
	err = w.run(highlights, &w.tree, src, from, to, nil, nil, func(_ int, _ uint32, caps []rawCapture, _ []lr.Capture) {
		out = highlights.appendCaptures(out, caps, from, to)
	})
	if err != nil {
		return nil, nil, err
	}
	slices.SortStableFunc(out, byPosition)
	spans = resolveSpans(out, highlights.tokens)
	if wantInjections && injections != nil {
		err = w.run(injections, &w.tree, src, from, to, nil, nil, func(pattern int, root uint32, caps []rawCapture, nodes []lr.Capture) {
			injs = injections.appendInjections(injs, pattern, root, caps, nodes, &w.tree, src)
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return spans, injs, nil
}

// run calls f for the matches whose predicates hold. See lr.Matcher.Run for
// segments and skip.
func (w *worker) run(q *grammarQuery, tree *lr.Tree, src string, from, to int, segments []lr.Segment, skip func(lr.Segment), f func(pattern int, root uint32, caps []rawCapture, nodes []lr.Capture)) error {
	if !q.Local() {
		segments = nil
	}
	return w.matcher.Run(q.Query, tree, from, to, segments, skip, func(pattern int, root uint32, captures []lr.Capture) error {
		w.caps = w.caps[:0]
		for _, c := range captures {
			n := &tree.Nodes[c.Node]
			w.caps = append(w.caps, rawCapture{start: int(n.Start), end: int(n.End), index: int32(c.ID), pattern: int32(pattern), root: root})
		}
		if q.compiledQuery.patterns[pattern].holds(w.caps, src) {
			f(pattern, root, w.caps, captures)
		}
		return nil
	})
}
