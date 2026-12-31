package treesitter

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter/internal/tswasm"
	tsbase "github.com/ggstaxx/ggcode/treesitter/internal/tswasm/base"
)

var (
	// ErrStepLimit reports that a parse or query exceeded the engine's step budget.
	ErrStepLimit = errors.New("treesitter: step limit exceeded")
	// ErrTimeout reports that a parse or query exceeded the engine's wall-clock timeout.
	ErrTimeout = errors.New("treesitter: highlight timed out")
	// ErrTrap reports an unexpected Wasm runtime trap (e.g. out-of-bounds access).
	ErrTrap = errors.New("treesitter: wasm trap")
	// ErrClosed reports that the engine has been closed.
	ErrClosed = errors.New("treesitter: engine closed")
	// ErrUnknownLanguage reports an unrecognized language key or alias.
	ErrUnknownLanguage = errors.New("treesitter: unknown language")
)

const (
	defaultStepBudget uint64 = 250_000_000
	defaultTimeout           = 500 * time.Millisecond
	defaultMatchLimit uint32 = 1 << 16
	maxInjectionDepth        = 2
)

// Option configures an Engine created by NewEngine.
type Option func(*engineConfig)

type engineConfig struct {
	workers    int
	stepBudget uint64
	timeout    time.Duration
	matchLimit uint32
}

// WithWorkers sets the number of concurrent Wasm parser workers in the pool.
func WithWorkers(n int) Option {
	return func(c *engineConfig) {
		if n > 0 {
			c.workers = n
		}
	}
}

// WithStepBudget sets the deterministic step limit per parse or query call (0
// disables the step limit). A step is a Wasm instruction block or, in
// languages with a generated Go parser, a parser action, which does more.
func WithStepBudget(steps uint64) Option {
	return func(c *engineConfig) { c.stepBudget = steps }
}

// WithTimeout sets the wall-clock timeout per parse or query call via
// Module.Interrupt (0 disables the engine timer; context deadlines still apply).
func WithTimeout(d time.Duration) Option {
	return func(c *engineConfig) { c.timeout = d }
}

// WithMatchLimit sets the tree-sitter query cursor match cap.
func WithMatchLimit(limit uint32) Option {
	return func(c *engineConfig) {
		if limit > 0 {
			c.matchLimit = limit
		}
	}
}

var _ syntax.Registry = (*Engine)(nil)

// Engine executes tree-sitter parsing and query highlighting across a pool of
// isolated wasm2go Module instances. Engine implements syntax.Registry and is
// safe for concurrent use by multiple goroutines.
type Engine struct {
	cfg   engineConfig
	pool  chan *tsWorker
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
		matchLimit: defaultMatchLimit,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	e := &Engine{
		cfg:  cfg,
		pool: make(chan *tsWorker, cfg.workers),
		done: make(chan struct{}),
	}
	for i := range langCount {
		e.langs[i] = &tsLanguage{engine: e, cfg: catalog[i]}
	}
	for range cfg.workers {
		e.pool <- &tsWorker{engine: e}
	}
	return e
}

// Close releases all idle worker Wasm linear memory reservations and wakes any
// goroutines blocked waiting for a worker. In-flight workers release their
// memory as soon as they finish their current call.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	close(e.done)
	var idle []*tsWorker
	for {
		select {
		case w := <-e.pool:
			idle = append(idle, w)
		default:
			goto drained
		}
	}
drained:
	e.mu.Unlock()

	for _, w := range idle {
		w.reset()
	}
	return nil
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

func (e *Engine) acquireWorker(ctx context.Context) (*tsWorker, error) {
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
			w.reset()
			return nil, ErrClosed
		}
		return w, nil
	}
}

func (e *Engine) releaseWorker(w *tsWorker) {
	e.mu.Lock()
	closed := e.closed
	if !closed {
		e.pool <- w
		e.mu.Unlock()
		return
	}
	e.mu.Unlock()
	w.reset()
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
	spans, injs, err := w.highlightAndCollectInjections(ctx, langID, src, from, to, depth < maxInjectionDepth)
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

type tsWorker struct {
	engine  *Engine
	mod     *tsbase.Module
	langs   [langCount]int32 // const TSLanguage*
	parsers [langCount]int32 // TSParser*
	hlQ     [langCount]*compiledQuery
	injQ    [langCount]*compiledQuery
	injInit [langCount]bool

	native nativeWorker
}

func (w *tsWorker) ensureMod() *tsbase.Module {
	if w.mod == nil {
		m := tswasm.New()
		tswasm.Initialize(m)
		w.mod = m
	}
	return w.mod
}

func (w *tsWorker) reset() {
	if w.mod != nil {
		tswasm.ReleaseMemory(w.mod)
		w.mod = nil
	}
	w.langs = [langCount]int32{}
	w.parsers = [langCount]int32{}
	w.hlQ = [langCount]*compiledQuery{}
	w.injQ = [langCount]*compiledQuery{}
	w.injInit = [langCount]bool{}
	w.native = nativeWorker{}
}

func (w *tsWorker) callWithin(ctx context.Context, fn func()) (err error) {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	m := w.ensureMod()
	if limit := w.engine.cfg.stepBudget; limit > 0 {
		m.SetStepLimit(limit)
	} else {
		m.SetStepLimit(0)
	}

	var timedOut atomic.Bool
	var canceled atomic.Bool
	var stopWatch chan struct{}
	var watchDone chan struct{}

	needWatch := w.engine.cfg.timeout > 0 || ctx.Done() != nil
	if needWatch {
		stopWatch = make(chan struct{})
		watchDone = make(chan struct{})
		timeout := w.engine.cfg.timeout
		go func() {
			defer close(watchDone)
			var timer *time.Timer
			var timerCh <-chan time.Time
			if timeout > 0 {
				timer = time.NewTimer(timeout)
				defer timer.Stop()
				timerCh = timer.C
			}
			select {
			case <-stopWatch:
				return
			case <-ctx.Done():
				canceled.Store(true)
				m.Interrupt()
			case <-timerCh:
				timedOut.Store(true)
				m.Interrupt()
			}
		}()
	}

	defer func() {
		// Wait for the watcher goroutine to finish before returning or reusing
		// w.mod so a late Interrupt() can never spill into a subsequent call.
		if needWatch {
			close(stopWatch)
			<-watchDone
		}
		if r := recover(); r != nil {
			// Any trap or interruption may leave C heap/parser state midway
			// through an allocation; discard and recreate the instance cleanly.
			w.reset()
			if rerr, ok := r.(error); ok {
				switch {
				case errors.Is(rerr, tsbase.ErrStepLimit):
					err = ErrStepLimit
				case errors.Is(rerr, tsbase.ErrInterrupted):
					if canceled.Load() && ctx.Err() != nil {
						err = ctx.Err()
					} else if timedOut.Load() {
						err = ErrTimeout
					} else if cerr := ctx.Err(); cerr != nil {
						err = cerr
					} else {
						err = ErrTimeout
					}
				default:
					err = fmt.Errorf("%w: %v", ErrTrap, rerr)
				}
			} else {
				err = fmt.Errorf("%w: %v", ErrTrap, r)
			}
			return
		}
		// If an interrupt raced right as fn finished cleanly, reset so the
		// interrupted flag never leaks into the next call on this module.
		if canceled.Load() || timedOut.Load() {
			w.reset()
			if canceled.Load() && ctx.Err() != nil {
				err = ctx.Err()
			} else {
				err = ErrTimeout
			}
			return
		}
		m.SetStepLimit(0)
	}()
	fn()
	return nil
}

func (w *tsWorker) allocCopy(b []byte) int32 {
	m := w.mod
	if len(b) == 0 {
		return tswasm.ShimMalloc(m, 1)
	}
	ptr := tswasm.ShimMalloc(m, int32(len(b)))
	if ptr == 0 {
		panic(errors.New("malloc returned null"))
	}
	copy(tswasm.Memory(m)[ptr:int(ptr)+len(b)], b)
	return ptr
}

func (w *tsWorker) readUint32(ptr int32) uint32 {
	mem := tswasm.Memory(w.mod)
	return binary.LittleEndian.Uint32(mem[ptr : ptr+4])
}

func (w *tsWorker) readString(ptr int32, n uint32) string {
	if ptr == 0 || n == 0 {
		return ""
	}
	mem := tswasm.Memory(w.mod)
	return string(mem[ptr : int(ptr)+int(n)])
}

func (w *tsWorker) ensureLanguage(id LanguageID) (langPtr, parserPtr int32, hl *compiledQuery, err error) {
	if w.parsers[id] != 0 && w.hlQ[id] != nil {
		return w.langs[id], w.parsers[id], w.hlQ[id], nil
	}
	m := w.mod
	lp := tswasm.ShimLang(m, int32(id))
	if lp == 0 {
		return 0, 0, nil, fmt.Errorf("%w: id=%d", ErrUnknownLanguage, id)
	}
	pp := tswasm.ShimParserNew(m, lp)
	if pp == 0 {
		return 0, 0, nil, fmt.Errorf("treesitter: failed to create parser for %s", catalog[id].Key)
	}
	scm, ok := readQueryFile(catalog[id].Key, "highlights.scm")
	if !ok {
		tswasm.ShimParserDelete(m, pp)
		return 0, 0, nil, fmt.Errorf("treesitter: missing highlights.scm for %s", catalog[id].Key)
	}
	q, qerr := w.compileQuery(lp, scm)
	if qerr != nil {
		tswasm.ShimParserDelete(m, pp)
		return 0, 0, nil, fmt.Errorf("treesitter: compile %s highlights: %w", catalog[id].Key, qerr)
	}
	w.langs[id] = lp
	w.parsers[id] = pp
	w.hlQ[id] = q
	return lp, pp, q, nil
}

func (w *tsWorker) ensureInjections(id LanguageID, langPtr int32) *compiledQuery {
	if w.injInit[id] {
		return w.injQ[id]
	}
	w.injInit[id] = true
	scm, ok := readQueryFile(catalog[id].Key, "injections.scm")
	if !ok {
		return nil
	}
	q, err := w.compileQuery(langPtr, scm)
	if err != nil {
		return nil
	}
	w.injQ[id] = q
	return q
}

func (w *tsWorker) highlightAndCollectInjections(ctx context.Context, id LanguageID, src []byte, from, to int, wantInjections bool) ([]syntax.Span, []injectionRange, error) {
	if natives[id] != nil {
		return w.native.highlight(ctx, &w.engine.cfg, id, src, from, to, wantInjections)
	}
	return w.highlightWasm(ctx, id, src, from, to, wantInjections)
}

func (w *tsWorker) highlightWasm(ctx context.Context, id LanguageID, src []byte, from, to int, wantInjections bool) ([]syntax.Span, []injectionRange, error) {
	var (
		spans []syntax.Span
		injs  []injectionRange
		opErr error
	)
	callErr := w.callWithin(ctx, func() {
		langPtr, parserPtr, hlQ, err := w.ensureLanguage(id)
		if err != nil {
			opErr = err
			return
		}
		m := w.mod
		srcPtr := w.allocCopy(src)
		defer tswasm.ShimFree(m, srcPtr)

		treePtr := tswasm.ShimParse(m, parserPtr, 0, srcPtr, int32(len(src)))
		if treePtr == 0 {
			opErr = errors.New("treesitter: parse returned null")
			return
		}
		defer tswasm.ShimTreeDelete(m, treePtr)

		caps := w.runCaptures(hlQ, treePtr, src, from, to)
		spans = resolveSpans(caps, hlQ.tokens)

		if wantInjections {
			if injQ := w.ensureInjections(id, langPtr); injQ != nil {
				injs = w.extractInjections(injQ, treePtr, src, from, to)
			}
		}
	})
	if callErr != nil {
		return nil, nil, callErr
	}
	if opErr != nil {
		return nil, nil, opErr
	}
	return spans, injs, nil
}
