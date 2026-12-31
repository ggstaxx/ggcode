package syntax_test

import (
	"context"
	"image/color"
	"reflect"
	"testing"

	"github.com/ggstaxx/ggcode/syntax"
)

func TestMapCaptureAndParentFallback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want syntax.Token
	}{
		{"keyword", syntax.TokenKeyword},
		{"keyword.function", syntax.TokenKeyword},
		{"@keyword.return", syntax.TokenKeyword},
		{"string.escape", syntax.TokenStringEscape},
		{"string.special.symbol", syntax.TokenString},
		{"function.method.call", syntax.TokenMethod},
		{"variable.parameter.builtin", syntax.TokenParameter},
		{"variable.member", syntax.TokenProperty},
		{"tag.attribute", syntax.TokenAttribute},
		{"markup.heading.1", syntax.TokenHeading},
		{"diff.plus", syntax.TokenDiffAdd},
		{"diff.minus", syntax.TokenDiffDelete},
		{"_internal", syntax.TokenPlain},
		{"unknown.capture", syntax.TokenPlain},
		{"", syntax.TokenPlain},
	}
	for _, tc := range cases {
		if got := syntax.MapCapture(tc.name); got != tc.want {
			t.Errorf("MapCapture(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Palette StyleOf walks Parent() when refined tokens are unstyled.
	green := color.RGBA{G: 0xaa, A: 0xff}
	pal := syntax.PaletteFunc(func(tok syntax.Token) syntax.Style {
		if tok == syntax.TokenString {
			return syntax.Style{Color: green}
		}
		return syntax.Style{}
	})
	if st := syntax.StyleOf(pal, syntax.TokenStringEscape); st.Color != green {
		t.Fatalf("StyleOf(TokenStringEscape) = %+v, want fallback to TokenString", st)
	}
	if st := syntax.StyleOf(pal, syntax.TokenPlain); !st.IsZero() {
		t.Fatalf("StyleOf(TokenPlain) = %+v, want zero", st)
	}
}

func TestNormalizeSpansAndSpansOf(t *testing.T) {
	t.Parallel()
	clean := []syntax.Span{
		{Start: 0, End: 4, Token: syntax.TokenKeyword},
		{Start: 5, End: 10, Token: syntax.TokenFunction},
	}
	got := syntax.NormalizeSpans(clean, 10)
	if len(got) != 2 || &got[0] != &clean[0] {
		t.Fatalf("clean input should return original slice without allocating: %+v", got)
	}

	// Sorted, disjoint spans with adjacent identical tokens must still merge.
	adjacent := []syntax.Span{
		{Start: 0, End: 3, Token: syntax.TokenKeyword},
		{Start: 3, End: 6, Token: syntax.TokenKeyword},
		{Start: 6, End: 9, Token: syntax.TokenString},
	}
	got = syntax.NormalizeSpans(adjacent, 10)
	wantAdj := []syntax.Span{
		{Start: 0, End: 6, Token: syntax.TokenKeyword},
		{Start: 6, End: 9, Token: syntax.TokenString},
	}
	if !reflect.DeepEqual(got, wantAdj) {
		t.Fatalf("NormalizeSpans(adjacent) = %+v, want %+v", got, wantAdj)
	}

	messy := []syntax.Span{
		{Start: 5, End: 15, Token: syntax.TokenString},
		{Start: -3, End: 6, Token: syntax.TokenKeyword},
		{Start: 8, End: 8, Token: syntax.TokenNumber},
		{Start: 12, End: 20, Token: syntax.TokenString},
		{Start: 0, End: 4, Token: syntax.TokenPlain},
	}
	got = syntax.NormalizeSpans(messy, 12)
	want := []syntax.Span{
		{Start: 0, End: 6, Token: syntax.TokenKeyword},
		{Start: 6, End: 12, Token: syntax.TokenString},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeSpans = %+v, want %+v", got, want)
	}

	hl := syntax.SpansOf(12, want)
	// Clipped range query.
	clipped := hl.Spans(nil, 4, 8)
	wantClipped := []syntax.Span{
		{Start: 4, End: 6, Token: syntax.TokenKeyword},
		{Start: 6, End: 8, Token: syntax.TokenString},
	}
	if !reflect.DeepEqual(clipped, wantClipped) {
		t.Fatalf("Spans(4, 8) = %+v, want %+v", clipped, wantClipped)
	}
}

func TestEditOfAndShift(t *testing.T) {
	t.Parallel()
	old := syntax.String("package main\nfunc f() {}\n")
	// Insert "// hi\n" at byte 0.
	ed := syntax.EditOf(old, 0, 0, "// hi\n")
	if ed.Start != 0 || ed.OldEnd != 0 || ed.NewEnd != 6 {
		t.Fatalf("unexpected byte offsets: %+v", ed)
	}
	if ed.StartPoint != (syntax.Point{0, 0}) || ed.OldEndPoint != (syntax.Point{0, 0}) || ed.NewEndPoint != (syntax.Point{1, 0}) {
		t.Fatalf("unexpected points: %+v", ed)
	}

	hl := syntax.SpansOf(old.Len(), []syntax.Span{
		{Start: 0, End: 7, Token: syntax.TokenKeyword},
		{Start: 13, End: 17, Token: syntax.TokenKeyword},
	})
	shifted := syntax.Shift(hl, ed)
	got := shifted.Spans(nil, 0, shifted.Len())
	want := []syntax.Span{
		{Start: 6, End: 13, Token: syntax.TokenKeyword},
		{Start: 19, End: 23, Token: syntax.TokenKeyword},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Shift = %+v, want %+v", got, want)
	}

	// Insertion inside a span preserves both prefix and shifted suffix.
	comment := syntax.String("/* hello world */")
	cHl := syntax.SpansOf(comment.Len(), []syntax.Span{{Start: 0, End: comment.Len(), Token: syntax.TokenComment}})
	ins := syntax.EditOf(comment, 8, 8, " big")
	got = syntax.Shift(cHl, ins).Spans(nil, 0, comment.Len()+4)
	wantIns := []syntax.Span{
		{Start: 0, End: 8, Token: syntax.TokenComment},
		{Start: 12, End: comment.Len() + 4, Token: syntax.TokenComment},
	}
	if !reflect.DeepEqual(got, wantIns) {
		t.Fatalf("Shift(insert inside) = %+v, want %+v", got, wantIns)
	}

	// Pure deletion inside a span merges prefix and shifted suffix back into one span.
	del := syntax.EditOf(comment, 3, 9, "")
	got = syntax.Shift(cHl, del).Spans(nil, 0, comment.Len()-6)
	wantDel := []syntax.Span{{Start: 0, End: comment.Len() - 6, Token: syntax.TokenComment}}
	if !reflect.DeepEqual(got, wantDel) {
		t.Fatalf("Shift(delete inside) = %+v, want %+v", got, wantDel)
	}
}

type mapRegistry map[string]syntax.Token

func (m mapRegistry) Resolve(spec syntax.DocumentSpec) (syntax.Language, bool) {
	tok, ok := m[spec.Language]
	if !ok {
		return nil, false
	}
	return syntax.LanguageFunc(syntax.LanguageInfo{ID: spec.Language, Name: spec.Language},
		func(_ context.Context, src string) ([]syntax.Span, error) {
			return []syntax.Span{{Start: 0, End: len(src), Token: tok}}, nil
		}), true
}

func TestChainIsComparableAndOrdered(t *testing.T) {
	t.Parallel()
	r1 := mapRegistry{"go": syntax.TokenKeyword}
	r2 := mapRegistry{"go": syntax.TokenComment, "sql": syntax.TokenString}

	ch := syntax.Chain(nil, r1, r2)
	if !reflect.TypeOf(ch).Comparable() {
		t.Fatalf("Chain result %T must be comparable so callers can cache identity", ch)
	}
	lang, ok := ch.Resolve(syntax.DocumentSpec{Language: "go"})
	if !ok || lang.Info().ID != "go" {
		t.Fatalf("Resolve(go) = (%v, %v)", lang, ok)
	}
	sess := lang.Open()
	defer sess.Close()
	hl, err := sess.Update(context.Background(), syntax.String("func"), nil)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	spans := hl.Spans(nil, 0, 4)
	if len(spans) != 1 || spans[0].Token != syntax.TokenKeyword {
		t.Fatalf("first registry should win: %+v", spans)
	}

	lang2, ok := ch.Resolve(syntax.DocumentSpec{Language: "sql"})
	if !ok {
		t.Fatal("second registry fallback failed")
	}
	sess2 := lang2.Open()
	defer sess2.Close()
	hl2, err := sess2.Update(context.Background(), syntax.String("SELECT"), nil)
	if err != nil {
		t.Fatalf("Update sql: %v", err)
	}
	if s2 := hl2.Spans(nil, 0, 6); len(s2) != 1 || s2[0].Token != syntax.TokenString {
		t.Fatalf("sql spans = %+v", s2)
	}
}
