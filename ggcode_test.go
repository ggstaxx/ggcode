package ggcode_test

import (
	"context"
	"errors"
	"image/color"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ggstaxx/ggcode"
	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter"
	"github.com/ironpark/ggui"
	"github.com/ironpark/ggui/ui"
	"github.com/ironpark/ggui/ui/theme"
	"github.com/ironpark/ggui/widget"
)

func TestThemePaletteLightAndDark(t *testing.T) {
	t.Parallel()
	light := ggcode.ThemePalette(*theme.Default())
	dark := ggcode.ThemePalette(*theme.Dark())

	if !light.SyntaxStyle(syntax.TokenPlain).IsZero() || !dark.SyntaxStyle(syntax.TokenPlain).IsZero() {
		t.Fatal("TokenPlain must return zero Style")
	}
	for _, tok := range []syntax.Token{
		syntax.TokenComment, syntax.TokenKeyword, syntax.TokenString,
		syntax.TokenNumber, syntax.TokenType, syntax.TokenFunction,
		syntax.TokenDiffAdd, syntax.TokenDiffDelete, syntax.TokenHeading,
	} {
		ls, ds := light.SyntaxStyle(tok), dark.SyntaxStyle(tok)
		if ls.Color == nil || ds.Color == nil {
			t.Fatalf("missing color for %v: light=%+v dark=%+v", tok, ls, ds)
		}
		if ls.Color == ds.Color {
			t.Errorf("light and dark colors for %v should differ: %v", tok, ls.Color)
		}
	}
	if !light.SyntaxStyle(syntax.TokenStrong).Bold || !light.SyntaxStyle(syntax.TokenEmphasis).Italic {
		t.Fatal("expected Bold on TokenStrong and Italic on TokenEmphasis")
	}
	if !light.SyntaxStyle(syntax.TokenLink).Underline {
		t.Fatal("expected Underline on TokenLink")
	}
}

func TestCodeBlockSyncAsyncEnvAndCopy(t *testing.T) {
	t.Parallel()
	code := "SELECT id, name FROM users WHERE active = TRUE;\n"

	// 1. Sync fast path via Env Registry renders highlighted on frame 1 and preserves copy.
	block := ggcode.CodeBlock(code).Language("sql")
	p := ggui.NewProbe(
		ggcode.WithRegistry(treesitter.Registry(), widget.Column(block)),
		ggui.Sz(420, 180),
	)
	defer p.Close()
	if _, ok := p.Semantics().Find(ggui.RoleText, code); !ok {
		t.Fatalf("CodeBlock text missing:\n%s", p.Semantics())
	}
	p.Tap("Copy code")
	if got := p.Clipboard().Read(); got != code {
		t.Fatalf("copied %q, want %q", got, code)
	}

	// 2. Async path (SyncBytes < 0) parses on worker and updates via Port.Post.
	goCode := "package main\nfunc main() { println(\"ok\") }\n"
	var palCalls atomic.Int32
	pal := syntax.PaletteFunc(func(tok syntax.Token) syntax.Style {
		palCalls.Add(1)
		if tok == syntax.TokenKeyword {
			return syntax.Style{Color: color.RGBA{R: 0xdd, G: 0x22, B: 0x88, A: 0xff}, Bold: true}
		}
		return syntax.Style{}
	})
	ablock := ggcode.CodeBlock(goCode).
		Language("go").
		Registry(treesitter.Registry()).
		Palette(pal).
		LiveOptions(ggcode.LiveOptions{SyncBytes: -1})
	p2 := ggui.NewProbe(widget.Column(ablock), ggui.Sz(420, 180))
	defer p2.Close()
	p2.Frame()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p2.Frame()
		if palCalls.Load() > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if palCalls.Load() == 0 {
		t.Fatal("async CodeBlock did not complete and invoke Palette before deadline")
	}
	if _, ok := p2.Semantics().Find(ggui.RoleText, goCode); !ok {
		t.Fatalf("async CodeBlock text missing:\n%s", p2.Semantics())
	}
}

func TestCodeBlockUnmountsAndClosesSession(t *testing.T) {
	t.Parallel()
	var opened, closed atomic.Int32
	lang := &countingLang{opened: &opened, closed: &closed}

	show := ggui.State(true)
	root := ggui.Component(func(b ggui.Build) ggui.Widget {
		return ggui.If(show, func() ggui.Widget {
			return ggcode.CodeBlock("func f() {}").Language("go").Highlight(lang)
		})
	})
	p := ggui.NewProbe(root, ggui.Sz(320, 160))
	defer p.Close()
	p.Frame()

	if opened.Load() != 1 {
		t.Fatalf("opened = %d, want 1", opened.Load())
	}
	if closed.Load() != 0 {
		t.Fatalf("closed = %d while mounted, want 0", closed.Load())
	}

	// Unmount the CodeBlock: Build.OnCleanup must close the syntax.Session.
	p.Set(show, false)
	p.Frame()
	if closed.Load() != 1 {
		t.Fatalf("closed = %d after unmount, want 1", closed.Load())
	}
}

func TestLiveCoalescingCancelAndSerialization(t *testing.T) {
	t.Parallel()

	started := make(chan string, 4)
	release := make(chan struct{})
	var active atomic.Int32
	var overlaps atomic.Int32
	var closed atomic.Int32

	lang := &barrierLang{
		started:  started,
		release:  release,
		active:   &active,
		overlaps: &overlaps,
		closed:   &closed,
	}

	var live *ggcode.Live
	root := ggui.Component(func(b ggui.Build) ggui.Widget {
		live = ggcode.NewLive(b.Port(), ggcode.LiveOptions{SyncBytes: -1})
		b.OnCleanup(live.Close)
		return widget.Text("host")
	})
	p := ggui.NewProbe(root, ggui.Sz(200, 100))
	defer p.Close()
	p.Frame()

	live.SetLanguage(lang)
	live.SetText(syntax.String("first"))
	if got := <-started; got != "first" {
		t.Fatalf("started = %q, want first", got)
	}

	// While "first" is blocked in Update, submit "second" then "third" (coalesced).
	live.SetText(syntax.String("second"))
	live.SetText(syntax.String("third"))
	close(release)

	// Wait for "third" to finish and publish on UI thread.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.Frame()
		if hl := live.Current(); hl != nil && hl.Len() == len("third") && !live.Busy() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if hl := live.Current(); hl == nil || hl.Len() != len("third") {
		t.Fatalf("expected final snapshot for 'third', got %+v", hl)
	}

	// Incremental Edit shifts immediately and then reparses cleanly.
	ed := syntax.EditOf(syntax.String("third"), 0, 0, "// ")
	live.Edit(syntax.String("// third"), ed)
	if shifted := live.Current(); shifted == nil || shifted.Len() != len("// third") {
		t.Fatalf("Edit did not immediately shift snapshot length: %v", shifted)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.Frame()
		if !live.Busy() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	live.Close()
	if overlaps.Load() != 0 {
		t.Fatalf("detected %d concurrent Update/Close overlaps", overlaps.Load())
	}
	if closed.Load() != 1 {
		t.Fatalf("session closed %d times, want 1", closed.Load())
	}
}

// replayLang is a language whose sessions rebuild the text from the edits.
type replayLang struct {
	started chan struct{} // receives when an update with edits begins
	texts   chan string   // what the edits led to, per successful update
}

func (l *replayLang) Info() syntax.LanguageInfo { return syntax.LanguageInfo{ID: "replay"} }
func (l *replayLang) Open() syntax.Session      { return &replaySess{l: l} }

type replaySess struct {
	l     *replayLang
	text  string
	calls int
}

func (s *replaySess) Close() error { return nil }
func (s *replaySess) Update(ctx context.Context, text syntax.Text, edits []syntax.InputEdit) (syntax.Highlights, error) {
	s.calls++
	got, want := s.text, syntax.TextString(text)
	if edits == nil {
		got = want
	}
	for _, e := range edits {
		// The tests only insert "x".
		got = got[:e.Start] + strings.Repeat("x", e.NewEnd-e.Start) + got[e.OldEnd:]
	}
	if s.calls == 2 {
		s.l.started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.text = got
	s.l.texts <- got
	return syntax.SpansOf(len(want), nil), nil
}

func TestLiveKeepsEditsOfCanceledUpdate(t *testing.T) {
	t.Parallel()
	lang := &replayLang{started: make(chan struct{}, 1), texts: make(chan string, 4)}
	var live *ggcode.Live
	p := ggui.NewProbe(ggui.Component(func(b ggui.Build) ggui.Widget {
		live = ggcode.NewLive(b.Port(), ggcode.LiveOptions{SyncBytes: -1})
		b.OnCleanup(live.Close)
		return widget.Text("host")
	}), ggui.Sz(200, 100))
	defer p.Close()
	p.Frame()

	live.SetLanguage(lang)
	live.SetText(syntax.String("abc"))
	<-lang.texts
	for deadline := time.Now().Add(3 * time.Second); live.Busy() && time.Now().Before(deadline); {
		p.Frame()
		time.Sleep(time.Millisecond)
	}
	live.Edit(syntax.String("axbc"), syntax.EditOf(syntax.String("abc"), 1, 1, "x"))
	<-lang.started
	live.Edit(syntax.String("axbxc"), syntax.EditOf(syntax.String("axbc"), 3, 3, "x"))
	if got := <-lang.texts; got != "axbxc" {
		t.Errorf("the edits lead to %q, want %q", got, "axbxc")
	}
}

func TestLiveDoesNotRetryErrorInfinitely(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	failLang := syntax.LanguageFunc(syntax.LanguageInfo{ID: "fail", Name: "Fail"},
		func(_ context.Context, _ string) ([]syntax.Span, error) {
			calls.Add(1)
			return nil, errors.New("boom")
		})
	live := ggcode.NewLive(ggui.Port{}, ggcode.LiveOptions{})
	defer live.Close()

	live.SetLanguage(failLang)
	for range 5 {
		live.SetText(syntax.String("same source"))
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 parse attempt for unchanged failing text, got %d", calls.Load())
	}
}

func TestLiveAsyncSetTextClearsStaleEqualLengthHighlights(t *testing.T) {
	t.Parallel()

	started := make(chan string, 2)
	release := make(chan struct{})
	var first atomic.Bool
	lang := syntax.LanguageFunc(syntax.LanguageInfo{ID: "test", Name: "Test"},
		func(ctx context.Context, src string) ([]syntax.Span, error) {
			if first.CompareAndSwap(false, true) {
				// First call completes immediately with a span ending at byte 4.
				return []syntax.Span{{Start: 0, End: 4, Token: syntax.TokenKeyword}}, nil
			}
			started <- src
			select {
			case <-release:
				return []syntax.Span{{Start: 0, End: len(src), Token: syntax.TokenComment}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})

	var live *ggcode.Live
	p := ggui.NewProbe(ggui.Component(func(b ggui.Build) ggui.Widget {
		live = ggcode.NewLive(b.Port(), ggcode.LiveOptions{SyncBytes: -1})
		b.OnCleanup(live.Close)
		return widget.Text("host")
	}), ggui.Sz(200, 100))
	defer p.Close()
	p.Frame()

	live.SetLanguage(lang)
	live.SetText(syntax.String("func a"))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.Frame()
		if hl := live.Current(); hl != nil && !live.Busy() {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if live.Current() == nil {
		t.Fatal("expected initial async highlights")
	}

	// Replace with an equal-length (6 bytes) UTF-8 string whose rune boundary
	// falls at byte 3 (not byte 4). Old highlights must be cleared immediately.
	live.SetText(syntax.String("한글"))
	<-started
	if got := live.Current(); got != nil {
		t.Fatalf("stale equal-length highlights were not cleared on async SetText: %+v", got)
	}
	close(release)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.Frame()
		if hl := live.Current(); hl != nil && !live.Busy() {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if hl := live.Current(); hl == nil || hl.Len() != len("한글") {
		t.Fatalf("expected updated highlights for UTF-8 text, got %v", hl)
	}
}

func TestCodeBlockOfReactiveUpdate(t *testing.T) {
	t.Parallel()
	src := ggui.State("func first() {}\n")
	block := ggcode.CodeBlockOf(src).Language("go")
	p := ggui.NewProbe(
		ggcode.WithRegistry(treesitter.Registry(), widget.Column(block)),
		ggui.Sz(420, 180),
	)
	defer p.Close()
	if _, ok := p.Semantics().Find(ggui.RoleText, "func first() {}\n"); !ok {
		t.Fatalf("initial reactive code missing:\n%s", p.Semantics())
	}

	p.Set(src, "func second() {}\n")
	p.Frame()
	if _, ok := p.Semantics().Find(ggui.RoleText, "func second() {}\n"); !ok {
		t.Fatalf("updated reactive code missing:\n%s", p.Semantics())
	}
}

func TestMarkdownOnCodeIntegration(t *testing.T) {
	t.Parallel()
	md := "# Title\n\n```go\nfunc hello() {}\n```\n"
	view := ggcode.WithRegistry(
		treesitter.Registry(),
		ui.Markdown(md).OnCode(ggcode.MarkdownCode),
	)
	p := ggui.NewProbe(widget.Column(view), ggui.Sz(480, 320))
	defer p.Close()
	p.Frame()

	if _, ok := p.Semantics().Find(ggui.RoleText, "func hello() {}"); !ok {
		if !strings.Contains(p.Semantics().String(), "func hello()") {
			t.Fatalf("markdown fenced code block missing:\n%s", p.Semantics())
		}
	}
}

func TestPackageDependencyBoundaries(t *testing.T) {
	if testing.Short() {
		t.Skip("lists package dependencies")
	}
	t.Parallel()
	check := func(pkg, forbidden string) {
		t.Helper()
		out, err := exec.Command("go", "list", "-deps", pkg).Output()
		if err != nil {
			t.Fatalf("go list -deps %s: %v", pkg, err)
		}
		for dep := range strings.FieldsSeq(string(out)) {
			if dep == forbidden || strings.HasPrefix(dep, forbidden+"/") {
				t.Errorf("package %s must not depend on %s", pkg, dep)
			}
		}
	}
	check(".", "github.com/ggstaxx/ggcode/treesitter")
	check("./syntax", "github.com/ironpark/ggui")
	check("./treesitter", "github.com/ironpark/ggui")
	check("./treesitter", "github.com/ggstaxx/ggcode/treesitter/helix")
	check("./treesitter", "github.com/ggstaxx/ggcode/treesitter/internal/helix")
	check("./treesitter/helix", "github.com/ironpark/ggui")
}

type countingLang struct {
	opened, closed *atomic.Int32
}

func (l *countingLang) Info() syntax.LanguageInfo { return syntax.LanguageInfo{ID: "go", Name: "Go"} }
func (l *countingLang) Open() syntax.Session {
	l.opened.Add(1)
	return &countingSess{closed: l.closed}
}

type countingSess struct {
	closed *atomic.Int32
}

func (s *countingSess) Update(_ context.Context, text syntax.Text, _ []syntax.InputEdit) (syntax.Highlights, error) {
	return syntax.SpansOf(text.Len(), []syntax.Span{{Start: 0, End: min(4, text.Len()), Token: syntax.TokenKeyword}}), nil
}

func (s *countingSess) Close() error {
	s.closed.Add(1)
	return nil
}

type barrierLang struct {
	started  chan string
	release  chan struct{}
	active   *atomic.Int32
	overlaps *atomic.Int32
	closed   *atomic.Int32
}

func (l *barrierLang) Info() syntax.LanguageInfo {
	return syntax.LanguageInfo{ID: "test", Name: "Test"}
}
func (l *barrierLang) Open() syntax.Session { return &barrierSess{l: l} }

type barrierSess struct{ l *barrierLang }

func (s *barrierSess) Update(ctx context.Context, text syntax.Text, _ []syntax.InputEdit) (syntax.Highlights, error) {
	if s.l.active.Add(1) != 1 {
		s.l.overlaps.Add(1)
	}
	defer s.l.active.Add(-1)

	src := syntax.TextString(text)
	select {
	case s.l.started <- src:
	default:
	}
	select {
	case <-s.l.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return syntax.SpansOf(len(src), []syntax.Span{{Start: 0, End: min(3, len(src)), Token: syntax.TokenKeyword}}), nil
}

func (s *barrierSess) Close() error {
	if s.l.active.Add(1) != 1 {
		s.l.overlaps.Add(1)
	}
	defer s.l.active.Add(-1)
	s.l.closed.Add(1)
	return nil
}

func highlightTestCode(tb testing.TB, langKey, code string) syntax.Highlights {
	tb.Helper()
	lang, ok := treesitter.Registry().Resolve(syntax.DocumentSpec{Language: langKey})
	if !ok {
		tb.Fatalf("unknown language %q", langKey)
	}
	sess := lang.Open()
	defer sess.Close()
	hl, err := sess.Update(context.Background(), syntax.String(code), nil)
	if err != nil {
		tb.Fatal(err)
	}
	return hl
}

func TestTextSpansRange(t *testing.T) {
	t.Parallel()
	code := "package main\nfunc add(a, b int) int { return a + b }\n"
	hl := highlightTestCode(t, "go", code)
	pal := ggcode.ThemePalette(*theme.Dark())

	// Full range matches TextSpans identically.
	full := ggcode.TextSpans(code, hl, pal)
	byRange := ggcode.TextSpansRange(code, hl, pal, 0, len(code))
	if len(full) != len(byRange) {
		t.Fatalf("full len %d != range len %d", len(full), len(byRange))
	}
	var b1, b2 strings.Builder
	for i := range full {
		b1.WriteString(full[i].Text())
		b2.WriteString(byRange[i].Text())
	}
	if b1.String() != code || b2.String() != code {
		t.Fatalf("reconstructed text mismatch: %q vs %q", b1.String(), b2.String())
	}

	// Sub-range reconstructs the exact slice code[from:to].
	from := strings.Index(code, "func")
	to := strings.Index(code, "return") + len("return")
	sub := ggcode.TextSpansRange(code, hl, pal, from, to)
	if len(sub) == 0 {
		t.Fatal("expected non-empty sub-range spans")
	}
	var subText strings.Builder
	for _, sp := range sub {
		subText.WriteString(sp.Text())
	}
	if subText.String() != code[from:to] {
		t.Fatalf("sub-range text = %q, want %q", subText.String(), code[from:to])
	}

	// Empty/out-of-bounds ranges return nil.
	if got := ggcode.TextSpansRange(code, hl, pal, 10, 10); got != nil {
		t.Fatalf("empty range returned %v, want nil", got)
	}
	if got := ggcode.TextSpansRange(code, hl, pal, len(code), len(code)+10); got != nil {
		t.Fatalf("past-end range returned %v, want nil", got)
	}
}

func BenchmarkTextSpans(b *testing.B) {
	sample := "package main\nfunc add(a, b int) int {\n\t// compute sum\n\treturn a + b\n}\n"
	code := strings.Repeat(sample, 100_000/len(sample))
	hl := highlightTestCode(b, "go", code)
	pal := ggcode.ThemePalette(*theme.Dark())

	b.Run("full_100KB", func(b *testing.B) {
		b.SetBytes(int64(len(code)))
		b.ReportAllocs()
		for range b.N {
			_ = ggcode.TextSpans(code, hl, pal)
		}
	})
	b.Run("viewport_4KB", func(b *testing.B) {
		mid := len(code) / 2
		b.SetBytes(4096)
		b.ReportAllocs()
		for range b.N {
			_ = ggcode.TextSpansRange(code, hl, pal, mid, mid+4096)
		}
	})
}
