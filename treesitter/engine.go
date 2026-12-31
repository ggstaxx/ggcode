package treesitter

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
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
	pool  chan *worker
	done  chan struct{}
	langs [langCount]*tsLanguage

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
	e := &Engine{
		cfg:  cfg,
		pool: make(chan *worker, cfg.workers),
		done: make(chan struct{}),
	}
	for i := range langCount {
		e.langs[i] = &tsLanguage{engine: e, cfg: catalog[i]}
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

// Resolve implements syntax.Registry.
func (e *Engine) Resolve(spec syntax.DocumentSpec) (syntax.Language, bool) {
	cfg, ok := Lookup(spec)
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
	cfg, ok := Lookup(syntax.DocumentSpec{Language: language})
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownLanguage, language)
	}
	return e.highlightWithLang(ctx, cfg.ID, []byte(src), from, to, 0)
}

type tsLanguage struct {
	engine *Engine
	cfg    LanguageConfig
}

func (l *tsLanguage) Info() syntax.LanguageInfo { return l.cfg.Info }

func (l *tsLanguage) Open() syntax.Session {
	return &tsSession{engine: l.engine, langID: l.cfg.ID}
}

type tsSession struct {
	engine *Engine
	langID LanguageID
	closed bool
}

func (s *tsSession) Update(ctx context.Context, text syntax.Text, _ []syntax.InputEdit) (syntax.Highlights, error) {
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
		return syntax.SpansOf(0, nil), nil
	}
	src := []byte(syntax.TextString(text))
	spans, err := s.engine.highlightWithLang(ctx, s.langID, src, 0, len(src), 0)
	if err != nil {
		return nil, err
	}
	return syntax.SpansOf(len(src), spans), nil
}

func (s *tsSession) Close() error {
	s.closed = true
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

func (e *Engine) highlightWithLang(ctx context.Context, langID LanguageID, src []byte, from, to, depth int) ([]syntax.Span, error) {
	if len(src) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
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
	spans, injs, err := w.highlight(ctx, &e.cfg, langID, src, from, to, depth < maxInjectionDepth)
	e.releaseWorker(w)
	if err != nil {
		return nil, err
	}
	if len(injs) == 0 || depth >= maxInjectionDepth {
		return syntax.NormalizeSpans(spans, len(src)), nil
	}

	// Recursively highlight injected sub-ranges and overlay them onto outer spans.
	for _, inj := range injs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if inj.end <= inj.start || inj.start >= to || inj.end <= from {
			continue
		}
		target, ok := Lookup(syntax.DocumentSpec{Language: inj.language})
		if !ok || target.ID == langID {
			continue
		}
		subSrc := src[inj.start:inj.end]
		subFrom := max(0, from-inj.start)
		subTo := min(len(subSrc), to-inj.start)
		subSpans, subErr := e.highlightWithLang(ctx, target.ID, subSrc, subFrom, subTo, depth+1)
		if subErr != nil {
			if errors.Is(subErr, context.Canceled) || errors.Is(subErr, context.DeadlineExceeded) {
				return nil, subErr
			}
			continue
		}
		if len(subSpans) == 0 {
			continue
		}
		for i := range subSpans {
			subSpans[i].Start += inj.start
			subSpans[i].End += inj.start
		}
		spans = overlaySpans(spans, subSpans)
	}
	return syntax.NormalizeSpans(spans, len(src)), nil
}

// overlaySpans replaces any outer span bytes covered by inner spans with the
// inner spans (preserving outer spans outside inner ranges).
func overlaySpans(outer, inner []syntax.Span) []syntax.Span {
	if len(inner) == 0 {
		return outer
	}
	if len(outer) == 0 {
		return inner
	}
	out := make([]syntax.Span, 0, len(outer)+len(inner))
	j := 0
	for _, o := range outer {
		cur := o.Start
		for j < len(inner) && inner[j].End <= o.Start {
			j++
		}
		for k := j; k < len(inner) && inner[k].Start < o.End; k++ {
			in := inner[k]
			if in.Start > cur {
				out = append(out, syntax.Span{Start: cur, End: in.Start, Token: o.Token})
			}
			cur = max(cur, in.End)
		}
		if cur < o.End {
			out = append(out, syntax.Span{Start: cur, End: o.End, Token: o.Token})
		}
	}
	out = append(out, inner...)
	return out
}
