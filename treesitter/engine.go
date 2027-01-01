package treesitter

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter/internal/pack"
)

var (
	// ErrStepLimit reports that a parse or query exceeded the engine's step budget.
	ErrStepLimit = errors.New("treesitter: step limit exceeded")
	// ErrTimeout reports that a parse or query exceeded the engine's wall-clock timeout.
	ErrTimeout = errors.New("treesitter: highlight timed out")
	// ErrTrap reports a failure inside a parser, such as an access out of bounds.
	ErrTrap = errors.New("treesitter: parser failed")
	// ErrClosed reports that the engine has been closed.
	ErrClosed = errors.New("treesitter: engine closed")
	// ErrUnknownLanguage reports an unrecognized language key or alias.
	ErrUnknownLanguage = errors.New("treesitter: unknown language")
)

const (
	defaultStepBudget uint64 = 250_000_000
	defaultTimeout           = 500 * time.Millisecond
	maxInjectionDepth        = 2
)

// Option configures an Engine created by NewEngine.
type Option func(*engineConfig)

type engineConfig struct {
	workers    int
	stepBudget uint64
	timeout    time.Duration
	packs      []*pack.Pack
}

// WithPack registers an opt-in grammar pack (such as treesitter/helix.Pack())
// with the Engine, making its languages available for Lookup, Resolve,
// Highlight, and cross-language injections.
func WithPack(p Pack) Option {
	return func(c *engineConfig) {
		if prov, ok := p.(pack.Provider); ok {
			if pk := prov.TreesitterPack(); pk != nil {
				c.packs = append(c.packs, pk)
			}
		}
	}
}

// WithWorkers sets the number of concurrent parser workers in the pool.
func WithWorkers(n int) Option {
	return func(c *engineConfig) {
		if n > 0 {
			c.workers = n
		}
	}
}

// WithStepBudget sets the deterministic step limit per parse or query call (0
// disables the step limit). A step is an action of the parser or an attempt to
// match a node with a query pattern.
func WithStepBudget(steps uint64) Option {
	return func(c *engineConfig) { c.stepBudget = steps }
}

// WithTimeout sets the wall-clock timeout per highlighted text
// (0 disables the engine timer; context deadlines still apply).
func WithTimeout(d time.Duration) Option {
	return func(c *engineConfig) { c.timeout = d }
}

// WithMatchLimit has no effect: queries keep no list of unfinished matches
// that could need a limit.
//
// Deprecated: use WithStepBudget to limit the work.
func WithMatchLimit(uint32) Option { return func(*engineConfig) {} }

var _ syntax.Registry = (*Engine)(nil)

// Engine executes tree-sitter parsing and query highlighting across a pool of
// workers that reuse their memory. Engine implements syntax.Registry and is
// safe for concurrent use by multiple goroutines.
type Engine struct {
	cfg   engineConfig
	set   *langSet
	pool  chan *worker
	done  chan struct{}
	langs []*tsLanguage

	mu     sync.Mutex
	closed bool
}

// NewEngine creates a tree-sitter highlighting engine. Call Close when an
// ephemeral engine is no longer needed; the shared Registry() lives for the
// process lifetime.
func NewEngine(opts ...Option) *Engine {
	cfg := engineConfig{
		workers:    min(max(runtime.NumCPU(), 1), 4),
		stepBudget: defaultStepBudget,
		timeout:    defaultTimeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	set := resolveLangSet(cfg.packs)
	e := &Engine{
		cfg:   cfg,
		set:   set,
		pool:  make(chan *worker, cfg.workers),
		done:  make(chan struct{}),
		langs: make([]*tsLanguage, len(set.entries)),
	}
	for id := range set.entries {
		e.langs[id] = &tsLanguage{engine: e, id: LanguageID(id)}
	}
	for range cfg.workers {
		e.pool <- new(worker)
	}
	return e
}

// Close releases the memory of all idle workers and wakes any goroutines
// blocked waiting for a worker. In-flight workers finish their current call.
func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	close(e.done)
	for {
		select {
		case <-e.pool:
		default:
			return nil
		}
	}
}

// Languages returns the sorted canonical keys of all user-selectable languages
// registered in this engine.
func (e *Engine) Languages() []string {
	return slices.Clone(e.set.names)
}

// Lookup maps spec to one of the languages registered in this engine. The
// slices in the returned LanguageConfig are shared and must be treated as
// read-only.
func (e *Engine) Lookup(spec syntax.DocumentSpec) (LanguageConfig, bool) {
	return e.set.lookup(spec)
}

// Resolve implements syntax.Registry.
func (e *Engine) Resolve(spec syntax.DocumentSpec) (syntax.Language, bool) {
	cfg, ok := e.set.lookup(spec)
	if !ok || cfg.InternalOnly {
		return nil, false
	}
	return e.langs[cfg.ID], true
}

// Highlight synchronously parses and highlights all of src in the named
// language (or alias). It is safe for concurrent use and honors the engine's
// step budget and timeout.
func (e *Engine) Highlight(language, src string) ([]syntax.Span, error) {
	return e.HighlightContext(context.Background(), language, src, 0, len(src))
}

// HighlightRange synchronously parses src and returns normalized highlight
// spans overlapping [from, to).
func (e *Engine) HighlightRange(language, src string, from, to int) ([]syntax.Span, error) {
	return e.HighlightContext(context.Background(), language, src, from, to)
}

// HighlightContext synchronously parses src with ctx cancellation and returns
// normalized highlight spans overlapping [from, to).
func (e *Engine) HighlightContext(ctx context.Context, language, src string, from, to int) ([]syntax.Span, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, ok := e.set.lookup(syntax.DocumentSpec{Language: language})
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownLanguage, language)
	}
	return e.highlightWithLang(ctx, cfg.ID, src, from, to, 0)
}

type tsLanguage struct {
	engine *Engine
	id     LanguageID
}

func (l *tsLanguage) Info() syntax.LanguageInfo { return l.engine.set.config(l.id).Info }

func (l *tsLanguage) Open() syntax.Session {
	return &tsSession{engine: l.engine, doc: document{lang: l.id}}
}

type tsSession struct {
	engine *Engine

	mu     sync.Mutex
	doc    document
	closed bool
}

// Update implements syntax.Session. It finds out by itself what has changed.
func (s *tsSession) Update(ctx context.Context, text syntax.Text, _ []syntax.InputEdit) (syntax.Highlights, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if text == nil || text.Len() == 0 {
		s.doc = document{lang: s.doc.lang}
		return syntax.SpansOf(0, nil), nil
	}
	if err := s.doc.update(ctx, s.engine, newBudget(ctx, &s.engine.cfg), syntax.TextString(text), 0); err != nil {
		return nil, err
	}
	return s.doc.hl, nil
}

func (s *tsSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.doc = document{}
	return nil
}

func (e *Engine) acquireWorker(ctx context.Context) (*worker, error) {
	select {
	case <-e.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	select {
	case <-e.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	case w := <-e.pool:
		e.mu.Lock()
		closed := e.closed
		e.mu.Unlock()
		if closed {
			return nil, ErrClosed
		}
		return w, nil
	}
}

func (e *Engine) releaseWorker(w *worker) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		e.pool <- w
	}
}

func isAbortError(err error) bool {
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrTimeout) ||
		errors.Is(err, ErrStepLimit)
}

func (e *Engine) highlightWithLang(ctx context.Context, langID LanguageID, src string, from, to, depth int) ([]syntax.Span, error) {
	return e.highlightWithBudget(ctx, newBudget(ctx, &e.cfg), langID, src, from, to, depth)
}

func (e *Engine) highlightWithBudget(ctx context.Context, b *budget, langID LanguageID, src string, from, to, depth int) ([]syntax.Span, error) {
	if len(src) == 0 {
		return nil, nil
	}
	if err := b.check(0); err != nil {
		return nil, err
	}
	from = max(0, min(from, len(src)))
	to = max(from, min(to, len(src)))
	if from == to {
		return nil, nil
	}

	w, err := e.acquireWorker(ctx)
	if err != nil {
		return nil, err
	}
	spans, injs, err := w.highlightInto(e.set, b, langID, src, from, to, depth < maxInjectionDepth)
	if err != nil {
		e.releaseWorker(w)
		return nil, err
	}
	spans = slices.Clone(spans)
	e.releaseWorker(w)
	if len(injs) == 0 || depth >= maxInjectionDepth {
		return syntax.NormalizeSpans(spans, len(src)), nil
	}

	// Recursively highlight injected sub-ranges and overlay them onto outer spans.
	var inner overlay
	for _, p := range injectedParts(langID, injs, src, from, to) {
		sub, err := e.highlightWithBudget(ctx, b, p.lang, p.text, p.offset(from), p.offset(to), depth+1)
		if isAbortError(err) {
			return nil, err
		}
		if err == nil {
			spans = inner.add(spans, sub, p.pieces)
		}
	}
	return syntax.NormalizeSpans(inner.flush(spans), len(src)), nil
}

// overlaySpansInto replaces any outer span bytes covered by inner spans with
// the inner spans (preserving outer spans outside inner ranges), writing the
// sorted, non-overlapping, adjacent-merged result into dst.
// Both outer and inner must be sorted and non-overlapping.
func overlaySpansInto(dst, outer, inner []syntax.Span) []syntax.Span {
	if len(inner) == 0 {
		return append(dst[:0], outer...)
	}
	if len(outer) == 0 {
		return append(dst[:0], inner...)
	}
	out := dst[:0]
	if need := len(outer) + len(inner); cap(out) < need {
		out = make([]syntax.Span, 0, need)
	}
	emit := func(start, end int, tok syntax.Token) {
		if start >= end || tok == syntax.TokenPlain {
			return
		}
		if n := len(out); n > 0 && out[n-1].End == start && out[n-1].Token == tok {
			out[n-1].End = end
			return
		}
		out = append(out, syntax.Span{Start: start, End: end, Token: tok})
	}
	j := 0
	for _, o := range outer {
		for j < len(inner) && inner[j].End <= o.Start {
			in := inner[j]
			emit(in.Start, in.End, in.Token)
			j++
		}
		cur := o.Start
		for j < len(inner) && inner[j].Start < o.End {
			in := inner[j]
			if in.Start > cur {
				emit(cur, in.Start, o.Token)
			}
			cur = max(cur, in.End)
			if in.End <= o.End {
				emit(in.Start, in.End, in.Token)
				j++
			} else {
				break
			}
		}
		if cur < o.End {
			emit(cur, o.End, o.Token)
		}
	}
	for ; j < len(inner); j++ {
		in := inner[j]
		emit(in.Start, in.End, in.Token)
	}
	return out
}
