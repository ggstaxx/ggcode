package treesitter

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	load    func() *lr.Language
	queryFS fs.FS
	queries string // directory under "queries/" if not Key

	once       sync.Once
	highlights *grammarQuery
	injections *grammarQuery // may be nil
	err        error
}

type grammarQuery struct {
	*lr.Query
	compiledQuery
}

func (l *grammar) loadQueries(cfg *LanguageConfig) (highlights, injections *grammarQuery, err error) {
	l.once.Do(func() {
		fsys := l.queryFS
		if fsys == nil {
			fsys = queryFS
		}
		dir := l.queries
		if dir == "" {
			dir = cfg.Key
		}
		src, ok := readQuery(fsys, dir, "highlights.scm", nil)
		if !ok {
			l.err = fmt.Errorf("treesitter: missing highlights.scm for %s", cfg.Key)
			return
		}
		if l.highlights, l.err = compileQuery(l.load(), src); l.err != nil {
			l.err = fmt.Errorf("treesitter: compile %s highlights: %w", cfg.Key, l.err)
			return
		}
		if src, ok := readQuery(fsys, dir, "injections.scm", nil); ok {
			// A broken injection query only disables injections.
			if l.injections, _ = compileQuery(l.load(), src); l.injections != nil {
				l.injections.helix = strings.HasPrefix(dir, "helix/")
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
	out     []rawCapture
	sortBuf []rawCapture
	open    []int32
	spans   []syntax.Span

	// Per-run matching state and bound callbacks avoid allocating escaping
	// closures on every Matcher.Run call.
	hlReport  func(int, uint32, []lr.Capture) error
	injReport func(int, uint32, []lr.Capture) error
	runQuery  *grammarQuery
	runTree   *lr.Tree
	runSrc    string
	runFrom   int
	runTo     int
	runSet    *langSet
	runCaps   []rawCapture
	runInjs   []injectionRange
}

// budget enforces the step limit, wall-clock timeout, and context cancellation
// shared across a highlight call and all of its nested language injections.
// Safe for concurrent use by parallel injection workers.
type budget struct {
	ctx      context.Context
	limit    uint64
	used     atomic.Uint64
	deadline time.Time
	err      atomic.Pointer[error]
	fn       func(int) error
}

func newBudget(ctx context.Context, cfg *engineConfig) *budget {
	var deadline time.Time
	if cfg.timeout > 0 {
		deadline = time.Now().Add(cfg.timeout)
	}
	b := &budget{ctx: ctx, limit: cfg.stepBudget, deadline: deadline}
	b.fn = b.check
	return b
}

func (b *budget) setErr(err error) error {
	e := err
	b.err.CompareAndSwap(nil, &e)
	return *b.err.Load()
}

func (b *budget) check(steps int) error {
	if ep := b.err.Load(); ep != nil {
		return *ep
	}
	if steps > 0 {
		if used := b.used.Add(uint64(steps)); b.limit > 0 && used > b.limit {
			return b.setErr(ErrStepLimit)
		}
	}
	if err := b.ctx.Err(); err != nil {
		return b.setErr(err)
	}
	if !b.deadline.IsZero() && time.Now().After(b.deadline) {
		return b.setErr(ErrTimeout)
	}
	return nil
}

// trapError is the error for a panic. Translated C scanners panic where C
// would read outside an array.
func trapError(set *langSet, id LanguageID, r any) error {
	return fmt.Errorf("%w: %s: %v", ErrTrap, set.config(id).Key, r)
}

func (w *worker) resolve(caps []rawCapture, tokens []syntax.Token) []syntax.Span {
	w.sortBuf = sortCaptures(caps, w.sortBuf)
	w.spans, w.open = resolveSpans(caps, tokens, w.spans, w.open)
	return w.spans
}

func (w *worker) highlight(ctx context.Context, cfg *engineConfig, id LanguageID, src string, from, to int, wantInjections bool) ([]syntax.Span, []injectionRange, error) {
	spans, injs, err := w.highlightInto(coreLangSet(), newBudget(ctx, cfg), id, src, from, to, wantInjections)
	if err != nil {
		return nil, nil, err
	}
	return slices.Clone(spans), injs, nil
}

// highlightInto highlights src into w.spans; callers must copy the returned
// slice before releasing w or calling w again.
func (w *worker) highlightInto(set *langSet, b *budget, id LanguageID, src string, from, to int, wantInjections bool) (spans []syntax.Span, injs []injectionRange, err error) {
	if err := b.check(0); err != nil {
		return nil, nil, err
	}
	w.parser.Check, w.matcher.Check = b.fn, b.fn
	defer func() {
		w.parser.Check, w.matcher.Check = nil, nil
		if r := recover(); r != nil {
			*w = worker{}
			spans, injs, err = nil, nil, trapError(set, id, r)
		}
	}()

	l := set.grammar(id)
	highlights, injections, err := l.loadQueries(set.config(id))
	if err != nil {
		return nil, nil, err
	}
	if err := w.parser.Parse(l.load(), src, &w.tree); err != nil {
		return nil, nil, err
	}
	w.out, err = w.runHighlights(highlights, &w.tree, src, from, to, nil, nil, w.out[:0])
	if err != nil {
		return nil, nil, err
	}
	spans = w.resolve(w.out, highlights.tokens)
	if wantInjections && injections != nil {
		injs, err = w.runInjections(set, injections, &w.tree, src, from, to, nil, nil, nil)
		if err != nil {
			return nil, nil, err
		}
	}
	return spans, injs, nil
}

func (w *worker) onHighlightMatch(pattern int, root uint32, captures []lr.Capture) error {
	w.caps = w.caps[:0]
	nodes := w.runTree.Nodes
	for _, c := range captures {
		n := &nodes[c.Node]
		w.caps = append(w.caps, rawCapture{start: n.Start, end: n.End, root: root, index: c.ID, pattern: uint16(pattern)})
	}
	if w.runQuery.compiledQuery.patterns[pattern].holds(w.caps, w.runSrc) {
		w.runCaps = w.runQuery.appendCaptures(w.runCaps, w.caps, w.runFrom, w.runTo)
	}
	return nil
}

func (w *worker) onInjectionMatch(pattern int, root uint32, captures []lr.Capture) error {
	w.caps = w.caps[:0]
	nodes := w.runTree.Nodes
	for _, c := range captures {
		n := &nodes[c.Node]
		w.caps = append(w.caps, rawCapture{start: n.Start, end: n.End, root: root, index: c.ID, pattern: uint16(pattern)})
	}
	if w.runQuery.compiledQuery.patterns[pattern].holds(w.caps, w.runSrc) {
		w.runInjs = w.runQuery.appendInjections(w.runSet, w.runInjs, pattern, root, w.caps, captures, w.runTree, w.runSrc)
	}
	return nil
}

// runHighlights runs a highlight query, appending matches into dst (and
// w.runCaps during any skip callback).
func (w *worker) runHighlights(q *grammarQuery, tree *lr.Tree, src string, from, to int, segments []lr.Segment, skip func(lr.Segment), dst []rawCapture) ([]rawCapture, error) {
	if !q.Local() {
		segments = nil
	}
	if w.hlReport == nil {
		w.hlReport = w.onHighlightMatch
	}
	w.runQuery, w.runTree, w.runSrc = q, tree, src
	w.runFrom, w.runTo, w.runCaps = from, to, dst
	err := w.matcher.Run(q.Query, tree, from, to, segments, skip, w.hlReport)
	out := w.runCaps
	w.runQuery, w.runTree, w.runSrc, w.runCaps = nil, nil, "", nil
	return out, err
}

// runInjections runs an injection query, appending matches into dst (and
// w.runInjs during any skip callback).
func (w *worker) runInjections(set *langSet, q *grammarQuery, tree *lr.Tree, src string, from, to int, segments []lr.Segment, skip func(lr.Segment), dst []injectionRange) ([]injectionRange, error) {
	if !q.Local() {
		segments = nil
	}
	if w.injReport == nil {
		w.injReport = w.onInjectionMatch
	}
	w.runSet, w.runQuery, w.runTree, w.runSrc = set, q, tree, src
	w.runInjs = dst
	err := w.matcher.Run(q.Query, tree, from, to, segments, skip, w.injReport)
	out := w.runInjs
	w.runSet, w.runQuery, w.runTree, w.runSrc, w.runInjs = nil, nil, nil, "", nil
	return out, err
}
