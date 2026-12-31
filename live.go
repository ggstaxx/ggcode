package ggcode

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ironpark/ggui"
)

const defaultSyncBytes = 4096

// LiveOptions configures synchronous fast-path behavior for NewLive.
type LiveOptions struct {
	// SyncBytes is the maximum source length (in bytes) eligible for
	// synchronous first-frame highlighting on the UI thread when idle.
	// Zero defaults to 4096 bytes; a negative value disables the synchronous
	// fast path and forces all highlighting onto a background worker.
	SyncBytes int
	// SyncBudget optionally caps how long a synchronous fast-path parse may
	// run before falling back to the background worker. Zero disables the
	// extra sync deadline (the engine's own limits still apply).
	SyncBudget time.Duration
}

// Live drives a syntax.Session for a single ggui mount (Port), handling
// synchronous fast-path highlighting, single-worker asynchronous coalescing,
// cancellation, session lifetime serialization, and reactive revision updates
// using only ggui's public Port/State API.
//
// SetLanguage, SetText, Edit, and Close are intended to be called from the UI
// goroutine owning port (Close is also safe from cleanup callbacks).
// Current, Revision, Busy, and BusySignal are safe to read from UI callbacks.
type Live struct {
	port       ggui.Port
	hasPort    bool
	syncBytes  int
	syncBudget time.Duration

	rev     *ggui.StateValue[uint64]
	busySig *ggui.StateValue[bool]
	busy    atomic.Bool

	mu         sync.Mutex
	closed     bool
	gen        uint64
	lang       syntax.Language
	sess       syntax.Session
	current    syntax.Highlights
	inFlight   bool
	cancel     context.CancelFunc
	postQueued bool
	busyQueued bool
	postedBusy bool

	// Last text attempted or completed for deduplication (prevents infinite
	// retries when a parse fails or the same text is re-submitted every frame).
	hasLastText  bool
	lastText     string
	hasSucceeded bool

	// Single coalesced pending job.
	pending      bool
	pendingGen   uint64
	pendingText  syntax.Text
	pendingEdits []syntax.InputEdit
	editsValid   bool // true iff pendingEdits start from the last successful Update
}

// NewLive creates a syntax highlighting driver bound to port. Register
// l.Close with Build.OnCleanup or Mount.OnCleanup so the underlying session
// and any background parse are disposed when the widget unmounts.
func NewLive(port ggui.Port, opt LiveOptions) *Live {
	sb := opt.SyncBytes
	if sb == 0 {
		sb = defaultSyncBytes
	}
	return &Live{
		port:       port,
		hasPort:    !reflect.ValueOf(port).IsZero(),
		syncBytes:  sb,
		syncBudget: opt.SyncBudget,
		rev:        ggui.State(uint64(0)),
		busySig:    ggui.State(false),
	}
}

// Revision returns a reactive counter that increments on the UI thread
// whenever an asynchronous parse completes. Subscribe via Layout.Get for
// layout-affecting widgets (such as CodeBlock) or Paint.Get for paint-only
// partial repaint (such as CodeEditor).
func (l *Live) Revision() ggui.Readable[uint64] { return l.rev }

// Busy reports whether a background parse is currently running.
func (l *Live) Busy() bool { return l.busy.Load() }

// BusySignal returns a reactive boolean tracking background parse activity.
func (l *Live) BusySignal() ggui.Readable[bool] { return l.busySig }

// Current returns the latest immutable Highlights snapshot (nil before the
// first highlight completes or when no language is active).
func (l *Live) Current() syntax.Highlights {
	l.mu.Lock()
	hl := l.current
	l.mu.Unlock()
	return hl
}

// SetLanguage switches the active syntax.Language (nil disables highlighting).
// Changing the language cancels any in-flight parse and closes the previous
// session safely after its active Update returns.
func (l *Live) SetLanguage(lang syntax.Language) {
	var toClose syntax.Session

	l.mu.Lock()
	if l.closed || sameInterface(l.lang, lang) {
		l.mu.Unlock()
		return
	}
	l.gen++
	l.lang = lang
	l.current = nil
	l.hasLastText = false
	l.lastText = ""
	l.hasSucceeded = false
	l.pending = false
	l.pendingText = nil
	l.pendingEdits = nil
	l.editsValid = false

	if l.inFlight {
		if l.cancel != nil {
			l.cancel()
		}
		// Worker owns the old session until Update returns; setting l.sess=nil
		// tells the worker to close the old session when it checks back in.
		l.sess = nil
	} else {
		toClose = l.sess
		l.sess = nil
	}
	l.mu.Unlock()

	if toClose != nil {
		_ = toClose.Close()
	}
}

// SetText submits a full immutable text snapshot for highlighting. Calling
// SetText repeatedly with identical text is a fast no-op.
func (l *Live) SetText(text syntax.Text) {
	if text == nil {
		text = syntax.String("")
	}
	src := syntax.TextString(text)

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	if l.lang == nil {
		l.current = nil
		l.hasLastText = true
		l.lastText = src
		l.mu.Unlock()
		return
	}
	if l.hasLastText && l.lastText == src {
		l.mu.Unlock()
		return
	}
	l.gen++
	gen := l.gen
	l.hasLastText = true
	l.lastText = src
	l.hasSucceeded = false
	l.pendingEdits = nil
	l.editsValid = false

	if len(src) == 0 {
		l.current = syntax.SpansOf(0, nil)
		l.pending = false
		l.pendingText = nil
		if l.inFlight && l.cancel != nil {
			l.cancel()
		}
		l.mu.Unlock()
		return
	}

	// Synchronous fast path when idle and eligible (or when no Port exists to
	// post async completions).
	canSync := !l.inFlight && (!l.hasPort || (l.syncBytes > 0 && len(src) <= l.syncBytes))
	if canSync {
		sess := l.ensureSessionLocked()
		l.inFlight = true
		var ctx context.Context
		var cancel context.CancelFunc
		if l.syncBudget > 0 && l.hasPort {
			ctx, cancel = context.WithTimeout(context.Background(), l.syncBudget)
		} else {
			ctx, cancel = context.WithCancel(context.Background())
		}
		l.cancel = cancel
		l.mu.Unlock()

		hl, err := sess.Update(ctx, text, nil)
		cancel()

		var closeStale syntax.Session
		l.mu.Lock()
		l.inFlight = false
		l.cancel = nil
		if l.closed || l.sess != sess {
			closeStale = sess
		} else if err == nil && l.gen == gen {
			l.current = hl
			l.hasSucceeded = true
		} else if err != nil && l.syncBudget > 0 && l.hasPort && ctx.Err() != nil && l.gen == gen {
			// Sync budget exceeded: hand off cleanly to background worker.
			l.current = nil
			l.enqueueLocked(gen, text, nil, false)
		} else if l.gen == gen {
			l.current = nil
		}
		l.mu.Unlock()

		if closeStale != nil {
			_ = closeStale.Close()
		}
		return
	}

	// Asynchronous worker path: discard highlights from the previous snapshot
	// (an equal-length replacement would otherwise apply stale byte offsets and
	// could split a multi-byte UTF-8 rune), coalesce into the single pending
	// slot, and cancel any stale in-flight parse so the worker picks up this
	// text next.
	l.current = nil
	if l.inFlight && l.cancel != nil {
		l.cancel()
	}
	l.enqueueLocked(gen, text, nil, false)
	l.mu.Unlock()
}

// Edit notifies Live of an incremental edit producing text, immediately
// shifting cached highlights for zero-flash editing and queuing an
// asynchronous incremental re-parse.
func (l *Live) Edit(text syntax.Text, edit syntax.InputEdit) {
	if text == nil {
		text = syntax.String("")
	}
	src := syntax.TextString(text)

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	if l.lang == nil {
		l.current = nil
		l.hasLastText = true
		l.lastText = src
		l.mu.Unlock()
		return
	}
	l.gen++
	gen := l.gen
	l.hasLastText = true
	l.lastText = src

	if l.current != nil {
		l.current = syntax.Shift(l.current, edit)
	}
	if len(src) == 0 {
		l.current = syntax.SpansOf(0, nil)
		l.hasSucceeded = false
		l.pending = false
		l.pendingText = nil
		l.pendingEdits = nil
		l.editsValid = false
		if l.inFlight && l.cancel != nil {
			l.cancel()
		}
		l.mu.Unlock()
		return
	}

	if !l.hasPort {
		// Bare/headless fallback without Port: run synchronously.
		sess := l.ensureSessionLocked()
		var edits []syntax.InputEdit
		if l.hasSucceeded {
			edits = []syntax.InputEdit{edit}
		}
		ctx, cancel := context.WithCancel(context.Background())
		l.inFlight = true
		l.cancel = cancel
		l.mu.Unlock()

		hl, err := sess.Update(ctx, text, edits)
		cancel()

		var closeStale syntax.Session
		l.mu.Lock()
		l.inFlight = false
		l.cancel = nil
		if l.closed || l.sess != sess {
			closeStale = sess
		} else if err == nil && l.gen == gen {
			l.current = hl
			l.hasSucceeded = true
		} else if err != nil {
			l.hasSucceeded = false
		}
		l.mu.Unlock()
		if closeStale != nil {
			_ = closeStale.Close()
		}
		return
	}

	if l.inFlight && l.cancel != nil {
		l.cancel()
	}
	if l.hasSucceeded {
		if !l.pending {
			l.editsValid = true
			l.pendingEdits = append(l.pendingEdits[:0], edit)
		} else if l.editsValid {
			l.pendingEdits = append(l.pendingEdits, edit)
		}
	} else {
		l.editsValid = false
		l.pendingEdits = nil
	}
	l.enqueueLocked(gen, text, l.pendingEdits, l.editsValid)
	l.mu.Unlock()
}

// Close cancels any in-flight background parse and closes the active
// syntax.Session cleanly. Close is idempotent and non-blocking.
func (l *Live) Close() {
	var toClose syntax.Session

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	l.gen++
	l.pending = false
	l.pendingText = nil
	l.pendingEdits = nil
	l.editsValid = false
	if l.cancel != nil {
		l.cancel()
	}
	if !l.inFlight {
		toClose = l.sess
		l.sess = nil
	}
	l.mu.Unlock()

	l.busy.Store(false)
	if toClose != nil {
		_ = toClose.Close()
	}
}

func (l *Live) ensureSessionLocked() syntax.Session {
	if l.sess == nil && l.lang != nil {
		l.sess = l.lang.Open()
	}
	return l.sess
}

func (l *Live) enqueueLocked(gen uint64, text syntax.Text, edits []syntax.InputEdit, editsValid bool) {
	l.pending = true
	l.pendingGen = gen
	l.pendingText = text
	l.editsValid = editsValid
	if editsValid {
		l.pendingEdits = edits
	} else {
		l.pendingEdits = nil
	}
	if !l.inFlight {
		l.inFlight = true
		l.busy.Store(true)
		go l.workerLoop()
	}
}

func (l *Live) workerLoop() {
	l.postBusy(true)
	for {
		l.mu.Lock()
		if l.closed || !l.pending || l.lang == nil {
			var toClose syntax.Session
			if l.closed {
				toClose = l.sess
				l.sess = nil
			}
			l.inFlight = false
			l.cancel = nil
			l.busy.Store(false)
			l.mu.Unlock()
			l.postBusy(false)
			if toClose != nil {
				_ = toClose.Close()
			}
			return
		}

		sess := l.ensureSessionLocked()
		gen := l.pendingGen
		text := l.pendingText
		var edits []syntax.InputEdit
		if l.editsValid && len(l.pendingEdits) > 0 {
			edits = append([]syntax.InputEdit(nil), l.pendingEdits...)
		}
		l.pending = false
		l.pendingText = nil
		l.pendingEdits = nil
		l.editsValid = false

		ctx, cancel := context.WithCancel(context.Background())
		l.cancel = cancel
		l.mu.Unlock()

		hl, err := sess.Update(ctx, text, edits)
		cancel()

		var closeRetired syntax.Session
		var needPost bool

		l.mu.Lock()
		l.cancel = nil
		if l.closed || l.sess != sess {
			closeRetired = sess
			if l.closed {
				l.inFlight = false
				l.busy.Store(false)
				l.mu.Unlock()
				_ = closeRetired.Close()
				return
			}
		} else if err == nil {
			if l.gen == gen {
				l.current = hl
				l.hasSucceeded = true
				needPost = true
			} else {
				// Newer input arrived while parsing; keep edits conservative.
				l.hasSucceeded = false
			}
		} else if ctx.Err() == nil {
			// Real parse failure (e.g. step limit or timeout): do not retry
			// the same text, and force a full parse on the next edit.
			l.hasSucceeded = false
		} else if l.pending && l.editsValid {
			// Canceled by a newer edit: the session has not seen these either.
			l.pendingEdits = append(edits, l.pendingEdits...)
		}
		l.mu.Unlock()

		if closeRetired != nil {
			_ = closeRetired.Close()
		}
		if needPost {
			if !l.postRevision() {
				// Port owner already unmounted/disposed: shut down cleanly.
				l.mu.Lock()
				l.closed = true
				l.pending = false
				toClose := l.sess
				l.sess = nil
				l.inFlight = false
				l.busy.Store(false)
				l.mu.Unlock()
				if toClose != nil {
					_ = toClose.Close()
				}
				return
			}
		}
	}
}

func (l *Live) postRevision() bool {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return false
	}
	if l.postQueued {
		l.mu.Unlock()
		return true
	}
	l.postQueued = true
	l.mu.Unlock()

	ok := l.port.Post(func(u ggui.UI) {
		l.mu.Lock()
		l.postQueued = false
		closed := l.closed
		l.mu.Unlock()
		if !closed {
			u.Update(l.rev, func(n uint64) uint64 { return n + 1 })
		}
	})
	if !ok {
		l.mu.Lock()
		l.postQueued = false
		l.mu.Unlock()
	}
	return ok
}

func (l *Live) postBusy(want bool) {
	l.mu.Lock()
	if !l.hasPort || l.closed || l.busyQueued || l.postedBusy == want {
		l.mu.Unlock()
		return
	}
	l.busyQueued = true
	l.mu.Unlock()

	ok := l.port.Post(func(u ggui.UI) {
		l.mu.Lock()
		l.busyQueued = false
		if l.closed {
			l.mu.Unlock()
			return
		}
		cur := l.busy.Load()
		l.postedBusy = cur
		l.mu.Unlock()
		u.Set(l.busySig, cur)
	})
	if !ok {
		l.mu.Lock()
		l.busyQueued = false
		l.mu.Unlock()
	}
}
