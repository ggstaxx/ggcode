package treesitter

import (
	"context"
	"errors"
	"flag"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
)

var (
	sessionTime = flag.Duration("sessiontime", 500*time.Millisecond, "time limit of TestSessionUpdates for each language")
	sessionSeed = flag.Uint64("sessionseed", 1, "seed for TestSessionUpdates")
)

// texts returns HIGHLIGHT_CORPUS/LANG/*.src or a sample.
func texts(key string) []string {
	out := []string{strings.Repeat(samples[key], 3)}
	files, _ := filepath.Glob(filepath.Join(os.Getenv("HIGHLIGHT_CORPUS"), key, "*.src"))
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && len(b) > 0 && len(b) < 20000 {
			out = append(out, string(b))
		}
	}
	return out
}

// TestSessionUpdates checks that a session finds the same highlights after a
// series of changes as when the text is highlighted from scratch, also when
// some updates fail.
func TestSessionUpdates(t *testing.T) {
	ctx := context.Background()
	for id := range langCount {
		key := catalog[id].Key
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			e := NewEngine(WithTimeout(0), WithStepBudget(1e7), WithWorkers(1))
			defer e.Close()
			failing := NewEngine(WithTimeout(0), WithStepBudget(3000), WithWorkers(1))
			defer failing.Close()
			r := rand.New(rand.NewPCG(*sessionSeed, 7))
			sources := texts(key)
			updates, failures := 0, 0
			for limit := time.Now().Add(*sessionTime); time.Now().Before(limit); {
				src := sources[r.IntN(len(sources))]
				s := &tsSession{engine: e, doc: document{lang: id}}
				for range 15 {
					if r.IntN(4) == 0 {
						s.engine = failing
						if _, err := s.Update(ctx, syntax.String(src), nil); errors.Is(err, ErrStepLimit) {
							failures++
						} else if err != nil {
							t.Fatal(err)
						}
						s.engine = e
						if r.IntN(2) == 0 {
							from := r.IntN(len(src) + 1)
							src = src[:from] + "x" + src[from:]
						}
					}
					got, err := s.Update(ctx, syntax.String(src), nil)
					want, err2 := e.highlightWithLang(ctx, id, src, 0, len(src), 0)
					if err != nil || err2 != nil {
						if errors.Is(err2, ErrStepLimit) {
							break
						}
						t.Fatal(err, err2)
					}
					updates++
					if spans := got.Spans(nil, 0, len(src)); !slices.Equal(spans, want) {
						i := 0
						for i < min(len(spans), len(want)) && spans[i] == want[i] {
							i++
						}
						t.Fatalf("%q:\ngot  %v\nwant %v", src, spans[i:min(len(spans), i+3)], want[i:min(len(want), i+3)])
					}
					from := r.IntN(len(src) + 1)
					to := min(len(src), from+r.IntN(2)*r.IntN(30))
					o := sources[r.IntN(len(sources))]
					k := r.IntN(len(o) + 1)
					insert := o[k:min(len(o), k+r.IntN(2)*r.IntN(40))]
					if r.IntN(2) == 0 {
						insert = []string{"x", " ", "\n", "\"", "`", "{", ")", "/*", "```\n", "<", "\n\n", "*", "\xff"}[r.IntN(13)]
					}
					src = src[:from] + insert + src[to:]
				}
			}
			t.Logf("%d updates, %d failures", updates, failures)
		})
	}
}

// TestSessionKeepsLittle checks that a text that never changes costs no more
// than its highlights.
func TestSessionKeepsLittle(t *testing.T) {
	e := NewEngine()
	defer e.Close()
	s := &tsSession{engine: e, doc: document{lang: LangGo}}
	for range 2 {
		if _, err := s.Update(context.Background(), syntax.String(samples["go"]), nil); err != nil {
			t.Fatal(err)
		}
	}
	if s.doc.parsed != nil {
		t.Error("the syntax tree is kept")
	}

	// Editing allocates parsed state; clearing to empty releases it again.
	if _, err := s.Update(context.Background(), syntax.String(samples["go"]+"// edit\n"), nil); err != nil {
		t.Fatal(err)
	}
	if s.doc.parsed == nil {
		t.Fatal("expected parsed state after edit")
	}
	if _, err := s.Update(context.Background(), syntax.String(""), nil); err != nil {
		t.Fatal(err)
	}
	if s.doc.parsed != nil || s.doc.src != "" || len(s.doc.inner) != 0 {
		t.Errorf("empty update retained document state: src=%d parsed=%v inner=%d", len(s.doc.src), s.doc.parsed != nil, len(s.doc.inner))
	}
}

func TestSharedBudgetAcrossInjections(t *testing.T) {
	// A markdown document with many fenced Go blocks must hit the shared
	// step budget and timeout rather than giving each injection a fresh budget.
	var sb strings.Builder
	for range 80 {
		sb.WriteString("```go\npackage p\nfunc f(x int) int { return x + 1 }\n```\n\n")
	}
	md := sb.String()

	e := NewEngine(WithWorkers(1), WithTimeout(0), WithStepBudget(5_000))
	defer e.Close()
	if _, err := e.Highlight("markdown", md); !errors.Is(err, ErrStepLimit) {
		t.Fatalf("expected shared ErrStepLimit across injections, got %v", err)
	}

	eTimeout := NewEngine(WithWorkers(1), WithStepBudget(0), WithTimeout(time.Nanosecond))
	defer eTimeout.Close()
	if _, err := eTimeout.Highlight("markdown", md); !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected shared ErrTimeout across injections, got %v", err)
	}
}

func TestPredicateAnyOfAndEqCapture(t *testing.T) {
	src := "foo bar baz"
	caps := []rawCapture{
		{start: 0, end: 3, index: 0},  // foo
		{start: 4, end: 7, index: 0},  // bar
		{start: 0, end: 3, index: 1},  // foo
		{start: 8, end: 11, index: 1}, // baz
	}

	// #any-any-of? @0 "bar" "qux" -> true (second @0 matches)
	p := predicate{kind: predAnyOf, any: true, capture: 0, other: -1, set: map[string]bool{"bar": true, "qux": true}}
	if !p.holds(caps, src) {
		t.Error("#any-any-of? should hold when any capture is in set")
	}
	p.set = map[string]bool{"qux": true}
	if p.holds(caps, src) {
		t.Error("#any-any-of? should fail when no capture is in set")
	}
	// #any-not-any-of? @0 "foo" -> true ("bar" is not in set)
	p = predicate{kind: predAnyOf, any: true, neg: true, capture: 0, other: -1, set: map[string]bool{"foo": true}}
	if !p.holds(caps, src) {
		t.Error("#any-not-any-of? should hold when any capture is outside set")
	}
	p.set = map[string]bool{"foo": true, "bar": true}
	if p.holds(caps, src) {
		t.Error("#any-not-any-of? should fail when all captures are in set")
	}

	// #eq? @0 @1 with unequal counts: @0 has 1 ("foo"), @1 has 2 ("foo", "baz") -> false.
	unequal := []rawCapture{
		{start: 0, end: 3, index: 0},
		{start: 0, end: 3, index: 1},
		{start: 8, end: 11, index: 1},
	}
	eq := predicate{kind: predEq, capture: 0, other: 1}
	if eq.holds(unequal, src) {
		t.Error("#eq? @0 @1 should fail when @1 has extra unmatched captures")
	}
}

func TestSortCapturesMatchesStableReference(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(42, 99))
	// Test both nearly-sorted (fast path) and random reversed (merge sort fallback).
	for _, random := range []bool{false, true} {
		caps := make([]rawCapture, 200)
		for i := range caps {
			start := uint32(i * 2)
			if random {
				start = uint32(r.IntN(40))
			} else if i%7 == 0 && i > 0 {
				start -= 4
			}
			caps[i] = rawCapture{
				start:   start,
				end:     start + uint32(1+r.IntN(10)),
				root:    uint32(i), // unique tiebreaker to verify stability
				index:   uint16(r.IntN(8)),
				pattern: uint16(r.IntN(4)),
			}
		}
		want := slices.Clone(caps)
		slices.SortStableFunc(want, func(a, b rawCapture) int {
			if a.start != b.start {
				if a.start < b.start {
					return -1
				}
				return 1
			}
			if a.end != b.end {
				if a.end > b.end {
					return -1
				}
				return 1
			}
			if a.pattern != b.pattern {
				if a.pattern < b.pattern {
					return -1
				}
				return 1
			}
			return 0
		})
		sortCaptures(caps, nil)
		if !slices.Equal(caps, want) {
			t.Fatalf("random=%v: sortCaptures mismatch", random)
		}
	}
}

func TestOverlaySpansIntoMatchesReference(t *testing.T) {
	t.Parallel()
	const limit = 40
	cases := []struct {
		name  string
		outer []syntax.Span
		inner []syntax.Span
	}{
		{
			name:  "inner_before_inside_spanning_after",
			outer: []syntax.Span{{Start: 5, End: 10, Token: syntax.TokenString}, {Start: 12, End: 20, Token: syntax.TokenString}, {Start: 25, End: 35, Token: syntax.TokenComment}},
			inner: []syntax.Span{{Start: 0, End: 3, Token: syntax.TokenKeyword}, {Start: 6, End: 8, Token: syntax.TokenNumber}, {Start: 9, End: 15, Token: syntax.TokenType}, {Start: 18, End: 28, Token: syntax.TokenFunction}, {Start: 36, End: 39, Token: syntax.TokenOperator}},
		},
		{
			name:  "inner_swallows_multiple_outer",
			outer: []syntax.Span{{Start: 2, End: 5, Token: syntax.TokenString}, {Start: 6, End: 9, Token: syntax.TokenString}, {Start: 10, End: 15, Token: syntax.TokenString}},
			inner: []syntax.Span{{Start: 1, End: 12, Token: syntax.TokenKeyword}},
		},
		{
			name:  "adjacent_same_token_merges",
			outer: []syntax.Span{{Start: 0, End: 10, Token: syntax.TokenKeyword}},
			inner: []syntax.Span{{Start: 3, End: 6, Token: syntax.TokenKeyword}},
		},
		{
			name:  "empty_inner",
			outer: []syntax.Span{{Start: 1, End: 4, Token: syntax.TokenNumber}},
			inner: nil,
		},
		{
			name:  "empty_outer",
			outer: nil,
			inner: []syntax.Span{{Start: 1, End: 4, Token: syntax.TokenNumber}},
		},
	}

	for _, tc := range cases {
		// Byte-by-byte ground truth.
		var cells [limit]syntax.Token
		for _, s := range tc.outer {
			for i := s.Start; i < s.End; i++ {
				cells[i] = s.Token
			}
		}
		for _, s := range tc.inner {
			for i := s.Start; i < s.End; i++ {
				cells[i] = s.Token
			}
		}
		var want []syntax.Span
		for i := 0; i < limit; {
			if cells[i] == syntax.TokenPlain {
				i++
				continue
			}
			j := i + 1
			for j < limit && cells[j] == cells[i] {
				j++
			}
			want = append(want, syntax.Span{Start: i, End: j, Token: cells[i]})
			i = j
		}

		got := overlaySpansInto(nil, tc.outer, tc.inner)
		if !slices.Equal(got, want) {
			t.Fatalf("%s:\ngot  %v\nwant %v", tc.name, got, want)
		}
		// Must already be normalized (zero-alloc fast path in NormalizeSpans).
		norm := syntax.NormalizeSpans(got, limit)
		if len(got) > 0 && &norm[0] != &got[0] {
			t.Fatalf("%s: output was not already normalized", tc.name)
		}
	}
}

func BenchmarkSession(b *testing.B) {
	for _, key := range []string{"go", "rust", "typescript", "json", "markdown"} {
		id := slices.IndexFunc(catalog[:], func(c LanguageConfig) bool { return c.Key == key })
		src := strings.Repeat(samples[key], 100_000/len(samples[key]))
		at := strings.Index(src[len(src)/2:], "\n") + len(src)/2
		texts := []syntax.Text{syntax.String(src), syntax.String(src[:at] + "\n" + src[at:])}
		e := NewEngine()
		for name, edit := range map[string]bool{"open": false, "type": true} {
			b.Run(key+"/"+name, func(b *testing.B) {
				b.SetBytes(int64(len(src)))
				b.ReportAllocs()
				s := &tsSession{engine: e, doc: document{lang: LanguageID(id)}}
				for i := range b.N {
					if !edit {
						s.doc = document{lang: LanguageID(id)}
					}
					if _, err := s.Update(context.Background(), texts[i%2], nil); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
