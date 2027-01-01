// Package syntax defines UI-independent syntax highlighting contracts,
// semantic tokens, immutable highlight snapshots, incremental edit descriptors,
// and span helpers shared between parser engines and UI widgets.
//
// This package has no dependency on ggui or any embedded grammars.
package syntax

import (
	"context"
	"image/color"
	"io"
	"math"
	"slices"
	"sort"
	"strings"
)

// Token identifies a semantic syntax highlight category. Returning semantic
// tokens rather than concrete styles lets light, dark, and custom themes
// recolor highlighted code without re-parsing.
type Token uint16

const (
	TokenPlain Token = iota
	TokenComment
	TokenKeyword
	TokenOperator
	TokenPunctuation
	TokenString
	TokenStringEscape
	TokenNumber
	TokenConstant
	TokenType
	TokenFunction
	TokenMethod
	TokenProperty
	TokenVariable
	TokenParameter
	TokenTag
	TokenAttribute
	TokenNamespace
	TokenDiffAdd
	TokenDiffDelete
	TokenHeading
	TokenEmphasis
	TokenStrong
	TokenLink
	TokenCode
)

var tokenNames = [...]string{
	TokenPlain:        "plain",
	TokenComment:      "comment",
	TokenKeyword:      "keyword",
	TokenOperator:     "operator",
	TokenPunctuation:  "punctuation",
	TokenString:       "string",
	TokenStringEscape: "string.escape",
	TokenNumber:       "number",
	TokenConstant:     "constant",
	TokenType:         "type",
	TokenFunction:     "function",
	TokenMethod:       "method",
	TokenProperty:     "property",
	TokenVariable:     "variable",
	TokenParameter:    "parameter",
	TokenTag:          "tag",
	TokenAttribute:    "attribute",
	TokenNamespace:    "namespace",
	TokenDiffAdd:      "diff.add",
	TokenDiffDelete:   "diff.delete",
	TokenHeading:      "heading",
	TokenEmphasis:     "emphasis",
	TokenStrong:       "strong",
	TokenLink:         "link",
	TokenCode:         "code",
}

// String returns the canonical dotted name of tok.
func (tok Token) String() string {
	if int(tok) < len(tokenNames) {
		return tokenNames[tok]
	}
	return "plain"
}

// Parent returns the broader semantic parent of tok, or TokenPlain when tok is
// already a root category. Palettes use Parent via StyleOf to inherit styles
// for refined tokens automatically.
func (tok Token) Parent() Token {
	switch tok {
	case TokenStringEscape:
		return TokenString
	case TokenMethod:
		return TokenFunction
	case TokenParameter:
		return TokenVariable
	case TokenAttribute:
		return TokenProperty
	default:
		return TokenPlain
	}
}

// Style describes the visual attributes applied to a highlighted span.
// A zero Style leaves the widget's base code text style unchanged.
type Style struct {
	Color     color.Color
	Bold      bool
	Italic    bool
	Underline bool
	Strike    bool
}

// IsZero reports whether s carries no color or text decoration.
func (s Style) IsZero() bool {
	return s.Color == nil && !s.Bold && !s.Italic && !s.Underline && !s.Strike
}

// AffectsMetrics reports whether s changes glyph shaping or line metrics
// (bold or italic), requiring layout invalidation rather than paint-only
// updates.
func (s Style) AffectsMetrics() bool {
	return s.Bold || s.Italic
}

// Palette maps semantic highlight tokens to visual styles. Returning a zero
// Style for TokenPlain (or any unrecognized token) tells callers to fall back
// through Token.Parent() and finally to the base foreground ink.
type Palette interface {
	SyntaxStyle(tok Token) Style
}

// PaletteFunc adapts a function to Palette.
type PaletteFunc func(tok Token) Style

// SyntaxStyle implements Palette.
func (f PaletteFunc) SyntaxStyle(tok Token) Style {
	if f == nil {
		return Style{}
	}
	return f(tok)
}

// StyleOf resolves tok in pal, walking tok.Parent() until a non-zero Style is
// found or TokenPlain is reached.
func StyleOf(pal Palette, tok Token) Style {
	if pal == nil || tok == TokenPlain {
		return Style{}
	}
	for cur := tok; cur != TokenPlain; cur = cur.Parent() {
		if st := pal.SyntaxStyle(cur); !st.IsZero() {
			return st
		}
	}
	return Style{}
}

// Span assigns a semantic highlight Token to the half-open UTF-8 byte range
// [Start, End) of a source document.
type Span struct {
	Start, End int
	Token      Token
}

// DocumentSpec describes a snippet or file when resolving a Language in a
// Registry. Any subset of fields may be populated.
type DocumentSpec struct {
	Language  string // explicit language name or alias, e.g. "go", "ts", "bash"
	Path      string // optional file path or base name, e.g. "main.go", "Cargo.lock"
	FirstLine string // optional shebang or modeline
}

// LanguageInfo carries UI-facing identity for a resolved language.
type LanguageInfo struct {
	ID   string // canonical key, e.g. "go", "typescript"
	Name string // human-readable name, e.g. "Go", "TypeScript"
}

// Text is an immutable snapshot of UTF-8 source bytes. Implementations must be
// safe for concurrent reads from background parser workers (for example,
// String(...) or a persistent rope snapshot).
type Text interface {
	io.ReaderAt
	Len() int
}

type stringText string

func (s stringText) Len() int { return len(s) }

func (s stringText) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if off >= int64(len(s)) {
		return 0, io.EOF
	}
	n := copy(p, s[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// String wraps an immutable Go string as a Text snapshot without copying.
func String(s string) Text { return stringText(s) }

// TextString returns the full contents of t as a string. When t was created
// with String, TextString returns the underlying string without copying.
func TextString(t Text) string {
	if t == nil || t.Len() == 0 {
		return ""
	}
	if st, ok := t.(stringText); ok {
		return string(st)
	}
	buf := make([]byte, t.Len())
	n, _ := t.ReadAt(buf, 0)
	return string(buf[:n])
}

// Point identifies a 0-based (Row, Column) coordinate in UTF-8 bytes following
// tree-sitter conventions: LF ('\n') increments Row and resets Column to 0;
// CR and tabs count as 1 byte each.
type Point struct {
	Row    uint32
	Column uint32
}

// InputEdit describes a single byte-range replacement along with its 0-based
// tree-sitter row/byte-column points. StartPoint and OldEndPoint are in the
// pre-edit document; NewEndPoint is in the post-edit document.
type InputEdit struct {
	Start, OldEnd, NewEnd                int
	StartPoint, OldEndPoint, NewEndPoint Point
}

// EditOf constructs an InputEdit replacing [start, oldEnd) in old with
// inserted, computing the tree-sitter Point coordinates by scanning old.
// Callers that already maintain a line index (such as a code editor) should
// build InputEdit directly in O(log N).
func EditOf(old Text, start, oldEnd int, inserted string) InputEdit {
	src := TextString(old)
	start = max(0, min(start, len(src)))
	oldEnd = max(start, min(oldEnd, len(src)))
	sp := advancePoint(Point{}, src[:start])
	oep := advancePoint(sp, src[start:oldEnd])
	nep := advancePoint(sp, inserted)
	return InputEdit{
		Start:       start,
		OldEnd:      oldEnd,
		NewEnd:      start + len(inserted),
		StartPoint:  sp,
		OldEndPoint: oep,
		NewEndPoint: nep,
	}
}

func advancePoint(p Point, s string) Point {
	if nl := strings.LastIndexByte(s, '\n'); nl >= 0 {
		p.Row += uint32(strings.Count(s[:nl+1], "\n"))
		p.Column = uint32(len(s) - nl - 1)
	} else {
		p.Column += uint32(len(s))
	}
	return p
}

// Highlights is an immutable snapshot of syntax highlight spans for a document
// of length Len(). Implementations must be safe for concurrent reads.
type Highlights interface {
	// Len reports the byte length of the text snapshot these spans describe.
	Len() int
	// Spans appends sorted, disjoint spans overlapping [from, to), clamped to
	// [from, to), onto dst and returns the extended slice.
	Spans(dst []Span, from, to int) []Span
}

type compactSpan struct {
	start, end uint32
	token      Token
	_          uint16
}

// compactHighlights stores spans in 12 bytes each (half the size of Span) for
// documents up to 4 GiB.
type compactHighlights struct {
	length int
	spans  []compactSpan
}

func (h *compactHighlights) Len() int { return h.length }

func (h *compactHighlights) Spans(dst []Span, from, to int) []Span {
	if h == nil || len(h.spans) == 0 {
		return dst
	}
	from = max(0, min(from, h.length))
	to = max(from, min(to, h.length))
	if from >= to {
		return dst
	}
	ufrom, uto := uint32(from), uint32(to)
	lo := sort.Search(len(h.spans), func(i int) bool { return h.spans[i].end > ufrom })
	for i := lo; i < len(h.spans) && h.spans[i].start < uto; i++ {
		s := h.spans[i]
		start := max(s.start, ufrom)
		end := min(s.end, uto)
		if start < end {
			dst = append(dst, Span{Start: int(start), End: int(end), Token: s.token})
		}
	}
	return dst
}

type spanHighlights struct {
	length int
	spans  []Span
}

func (h *spanHighlights) Len() int { return h.length }

func (h *spanHighlights) Spans(dst []Span, from, to int) []Span {
	if h == nil || len(h.spans) == 0 {
		return dst
	}
	from = max(0, min(from, h.length))
	to = max(from, min(to, h.length))
	if from >= to {
		return dst
	}
	lo := sort.Search(len(h.spans), func(i int) bool { return h.spans[i].End > from })
	for i := lo; i < len(h.spans) && h.spans[i].Start < to; i++ {
		s := h.spans[i]
		s.Start = max(s.Start, from)
		s.End = min(s.End, to)
		if s.Start < s.End {
			dst = append(dst, s)
		}
	}
	return dst
}

// SpansOf wraps spans for a document of length bytes into an immutable
// Highlights snapshot. Spans are normalized and cloned so later mutation of the
// caller's slice cannot affect the snapshot.
func SpansOf(length int, spans []Span) Highlights {
	if length <= 0 {
		return &compactHighlights{}
	}
	norm := NormalizeSpans(spans, length)
	if len(norm) == 0 {
		return &compactHighlights{length: length}
	}
	if length <= math.MaxUint32 {
		out := make([]compactSpan, len(norm))
		for i, s := range norm {
			out[i] = compactSpan{start: uint32(s.Start), end: uint32(s.End), token: s.Token}
		}
		return &compactHighlights{length: length, spans: out}
	}
	// Detach from caller's backing array when NormalizeSpans took its zero-alloc fast path.
	if len(spans) > 0 && &norm[0] == &spans[0] {
		norm = slices.Clone(norm)
	}
	return &spanHighlights{length: length, spans: norm}
}

// shiftedHighlights is an O(1) lazy view over a compactHighlights adjusted by
// a single (or coalesced contiguous) edit, avoiding O(N) span copies on the UI
// thread during rapid typing before an asynchronous re-parse completes.
type shiftedHighlights struct {
	base    *compactHighlights
	length  int
	eStart  uint32
	eOldEnd uint32
	eNewEnd uint32
}

func (h *shiftedHighlights) Len() int { return h.length }

func (h *shiftedHighlights) Spans(dst []Span, from, to int) []Span {
	if h == nil || h.base == nil || len(h.base.spans) == 0 {
		return dst
	}
	from = max(0, min(from, h.length))
	to = max(from, min(to, h.length))
	if from >= to {
		return dst
	}
	spans := h.base.spans
	origLen := len(dst)
	emit := func(start, end int, tok Token) {
		if start >= end || tok == TokenPlain {
			return
		}
		if len(dst) > origLen && dst[len(dst)-1].End == start && dst[len(dst)-1].Token == tok {
			dst[len(dst)-1].End = end
			return
		}
		dst = append(dst, Span{Start: start, End: end, Token: tok})
	}

	if from < int(h.eStart) {
		ufrom := uint32(from)
		leftEnd := min(uint32(to), h.eStart)
		lo := sort.Search(len(spans), func(i int) bool { return spans[i].end > ufrom })
		for i := lo; i < len(spans) && spans[i].start < leftEnd; i++ {
			s := spans[i]
			emit(int(max(s.start, ufrom)), int(min(s.end, leftEnd)), s.token)
		}
	}

	if to > int(h.eNewEnd) {
		delta := int64(h.eNewEnd) - int64(h.eOldEnd)
		rStart := max(from, int(h.eNewEnd))
		baseStart := uint32(int64(rStart) - delta)
		baseEnd := int64(to) - delta
		lo := sort.Search(len(spans), func(i int) bool { return spans[i].end > baseStart })
		for i := lo; i < len(spans) && int64(spans[i].start) < baseEnd; i++ {
			s := spans[i]
			sStart := int(int64(max(s.start, h.eOldEnd)) + delta)
			sEnd := int(int64(s.end) + delta)
			emit(max(sStart, rStart), min(sEnd, to), s.token)
		}
	}
	return dst
}

const lazyShiftMinSpans = 64

// Shift returns a new Highlights snapshot with spans adjusted across edit so
// edited code retains coherent colors while an asynchronous re-parse runs.
func Shift(h Highlights, edit InputEdit) Highlights {
	if h == nil {
		return nil
	}
	oldLen := h.Len()
	if edit.Start < 0 || edit.OldEnd < edit.Start || edit.NewEnd < edit.Start || edit.OldEnd > oldLen {
		return nil
	}
	newLen := oldLen + (edit.NewEnd - edit.OldEnd)
	if newLen <= 0 {
		return &compactHighlights{}
	}
	if newLen <= math.MaxUint32 {
		switch cur := h.(type) {
		case *compactHighlights:
			if len(cur.spans) == 0 {
				return &compactHighlights{length: newLen}
			}
			if len(cur.spans) >= lazyShiftMinSpans {
				return &shiftedHighlights{
					base:    cur,
					length:  newLen,
					eStart:  uint32(edit.Start),
					eOldEnd: uint32(edit.OldEnd),
					eNewEnd: uint32(edit.NewEnd),
				}
			}
			return shiftCompact(cur, edit, newLen)
		case *shiftedHighlights:
			e2Start, e2OldEnd, e2NewEnd := uint32(edit.Start), uint32(edit.OldEnd), uint32(edit.NewEnd)
			if e2Start <= cur.eNewEnd && e2OldEnd >= cur.eStart {
				// Coalesce overlapping/contiguous edits (typing, backspace, delete) in O(1).
				newStart := min(cur.eStart, e2Start)
				newOldEnd := cur.eOldEnd
				if e2OldEnd > cur.eNewEnd {
					newOldEnd += e2OldEnd - cur.eNewEnd
				}
				newNewEnd := e2NewEnd
				if cur.eNewEnd > e2OldEnd {
					newNewEnd += cur.eNewEnd - e2OldEnd
				}
				return &shiftedHighlights{
					base:    cur.base,
					length:  newLen,
					eStart:  newStart,
					eOldEnd: newOldEnd,
					eNewEnd: newNewEnd,
				}
			}
			// Disjoint edit: materialize prior shift once, then wrap lazily.
			mat := shiftCompact(cur.base, InputEdit{
				Start:  int(cur.eStart),
				OldEnd: int(cur.eOldEnd),
				NewEnd: int(cur.eNewEnd),
			}, cur.length)
			if ch, ok := mat.(*compactHighlights); ok {
				if len(ch.spans) >= lazyShiftMinSpans {
					return &shiftedHighlights{
						base:    ch,
						length:  newLen,
						eStart:  e2Start,
						eOldEnd: e2OldEnd,
						eNewEnd: e2NewEnd,
					}
				}
				return shiftCompact(ch, edit, newLen)
			}
		}
	}
	src := h.Spans(nil, 0, oldLen)
	if len(src) == 0 {
		return &compactHighlights{length: newLen}
	}
	delta := edit.NewEnd - edit.OldEnd
	out := make([]Span, 0, len(src)+1)
	appendSpan := func(start, end int, tok Token) {
		if start >= end || tok == TokenPlain {
			return
		}
		if n := len(out); n > 0 && out[n-1].End == start && out[n-1].Token == tok {
			out[n-1].End = end
		} else {
			out = append(out, Span{Start: start, End: end, Token: tok})
		}
	}
	for _, s := range src {
		switch {
		case s.End <= edit.Start:
			appendSpan(s.Start, s.End, s.Token)
		case s.Start >= edit.OldEnd:
			appendSpan(s.Start+delta, s.End+delta, s.Token)
		default:
			if s.Start < edit.Start {
				appendSpan(s.Start, edit.Start, s.Token)
			}
			if s.End > edit.OldEnd {
				appendSpan(edit.NewEnd, s.End+delta, s.Token)
			}
		}
	}
	return &spanHighlights{length: newLen, spans: out}
}

func shiftCompact(ch *compactHighlights, edit InputEdit, newLen int) Highlights {
	if len(ch.spans) == 0 {
		return &compactHighlights{length: newLen}
	}
	eStart, eOldEnd, eNewEnd := uint32(edit.Start), uint32(edit.OldEnd), uint32(edit.NewEnd)
	delta := uint32(edit.NewEnd - edit.OldEnd)
	out := make([]compactSpan, 0, len(ch.spans)+1)
	appendSpan := func(start, end uint32, tok Token) {
		if start >= end || tok == TokenPlain {
			return
		}
		if n := len(out); n > 0 && out[n-1].end == start && out[n-1].token == tok {
			out[n-1].end = end
		} else {
			out = append(out, compactSpan{start: start, end: end, token: tok})
		}
	}
	for _, s := range ch.spans {
		switch {
		case s.end <= eStart:
			appendSpan(s.start, s.end, s.token)
		case s.start >= eOldEnd:
			appendSpan(s.start+delta, s.end+delta, s.token)
		default:
			if s.start < eStart {
				appendSpan(s.start, eStart, s.token)
			}
			if s.end > eOldEnd {
				appendSpan(eNewEnd, s.end+delta, s.token)
			}
		}
	}
	return &compactHighlights{length: newLen, spans: out}
}

// Session holds per-document parser state for a single Language.
//
// Callers serialize Update and Close on a Session; implementations do not need
// internal locks for per-session calls. Update is blocking and must honor ctx
// cancellation.
type Session interface {
	// Update parses text and returns an immutable Highlights snapshot.
	// edits lists the edits applied since the last successful Update; nil
	// indicates a full replacement or unrelated text.
	Update(ctx context.Context, text Text, edits []InputEdit) (Highlights, error)
	Close() error
}

// Language represents a resolved grammar capable of opening per-document
// highlighting sessions. Language values are immutable and safe to share across
// goroutines and views.
type Language interface {
	Info() LanguageInfo
	// Open creates a new lightweight Session without performing parsing or I/O.
	// The caller owns the returned Session and must call Close when done.
	Open() Session
}

type funcLanguage struct {
	info LanguageInfo
	fn   func(ctx context.Context, src string) ([]Span, error)
}

type funcSession struct {
	fn func(ctx context.Context, src string) ([]Span, error)
}

func (l *funcLanguage) Info() LanguageInfo { return l.info }
func (l *funcLanguage) Open() Session      { return &funcSession{fn: l.fn} }

func (s *funcSession) Update(ctx context.Context, text Text, _ []InputEdit) (Highlights, error) {
	if s.fn == nil || text == nil || text.Len() == 0 {
		return SpansOf(0, nil), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	src := TextString(text)
	spans, err := s.fn(ctx, src)
	if err != nil {
		return nil, err
	}
	return SpansOf(len(src), spans), nil
}

func (s *funcSession) Close() error { return nil }

// LanguageFunc adapts a stateless highlighting function to a Language.
func LanguageFunc(info LanguageInfo, fn func(ctx context.Context, src string) ([]Span, error)) Language {
	return &funcLanguage{info: info, fn: fn}
}

// Registry resolves a DocumentSpec into a shareable Language.
type Registry interface {
	Resolve(spec DocumentSpec) (Language, bool)
}

// Chain returns a Registry that tries regs in order and returns the first
// match. Nil entries are ignored. The returned Registry is comparable by
// pointer identity when two or more registries are chained.
func Chain(regs ...Registry) Registry {
	list := make([]Registry, 0, len(regs))
	for _, r := range regs {
		if r != nil {
			list = append(list, r)
		}
	}
	if len(list) == 0 {
		return nil
	}
	if len(list) == 1 {
		return list[0]
	}
	return &chainRegistry{regs: list}
}

type chainRegistry struct {
	regs []Registry
}

func (c *chainRegistry) Resolve(spec DocumentSpec) (Language, bool) {
	for _, r := range c.regs {
		if lang, ok := r.Resolve(spec); ok {
			return lang, true
		}
	}
	return nil, false
}

// NormalizeSpans clamps spans to [0, limit], drops empty or out-of-range
// spans, resolves overlaps deterministically, and merges adjacent spans with
// identical tokens. When spans is already valid, sorted, disjoint, non-plain,
// and within [0, limit], NormalizeSpans returns spans without allocating.
func NormalizeSpans(spans []Span, limit int) []Span {
	if limit <= 0 || len(spans) == 0 {
		return nil
	}
	at := 0
	prevTok := TokenPlain
	clean := true
	for _, s := range spans {
		if s.Start < at || s.Start >= s.End || s.End > limit || s.Token == TokenPlain ||
			(s.Start == at && s.Token == prevTok) {
			clean = false
			break
		}
		at = s.End
		prevTok = s.Token
	}
	if clean {
		return spans
	}

	sorted := make([]Span, 0, len(spans))
	for _, s := range spans {
		if s.Token == TokenPlain {
			continue
		}
		start := max(0, s.Start)
		end := min(limit, s.End)
		if start >= end {
			continue
		}
		s.Start, s.End = start, end
		sorted = append(sorted, s)
	}
	if len(sorted) == 0 {
		return nil
	}
	slices.SortStableFunc(sorted, func(a, b Span) int {
		if a.Start != b.Start {
			return a.Start - b.Start
		}
		return a.End - b.End
	})

	out := sorted[:0]
	at = 0
	for _, s := range sorted {
		start := max(s.Start, at)
		if start >= s.End {
			continue
		}
		s.Start = start
		if n := len(out); n > 0 && out[n-1].End == s.Start && out[n-1].Token == s.Token {
			out[n-1].End = s.End
		} else {
			out = append(out, s)
		}
		at = s.End
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// MapCapture maps a standard tree-sitter / Zed / Neovim highlight capture name
// (such as "keyword.function", "string.escape", "type.builtin", "markup.heading")
// to a semantic Token, falling back through dotted prefixes.
func MapCapture(name string) Token {
	name = strings.TrimPrefix(name, "@")
	if name == "" || strings.HasPrefix(name, "_") {
		return TokenPlain
	}
	for cur := name; cur != ""; {
		if tok, ok := captureTokens[cur]; ok {
			return tok
		}
		i := strings.LastIndexByte(cur, '.')
		if i < 0 {
			break
		}
		cur = cur[:i]
	}
	return TokenPlain
}

var captureTokens = map[string]Token{
	"comment":               TokenComment,
	"keyword":               TokenKeyword,
	"conditional":           TokenKeyword,
	"repeat":                TokenKeyword,
	"include":               TokenKeyword,
	"preproc":               TokenKeyword,
	"storageclass":          TokenKeyword,
	"operator":              TokenOperator,
	"punctuation":           TokenPunctuation,
	"string":                TokenString,
	"character":             TokenString,
	"string.escape":         TokenStringEscape,
	"string.special.escape": TokenStringEscape,
	"escape":                TokenStringEscape,
	"number":                TokenNumber,
	"float":                 TokenNumber,
	"boolean":               TokenConstant,
	"constant":              TokenConstant,
	"constant.builtin":      TokenConstant,
	"type":                  TokenType,
	"constructor":           TokenType,
	"class":                 TokenType,
	"struct":                TokenType,
	"enum":                  TokenType,
	"interface":             TokenType,
	"function":              TokenFunction,
	"function.method":       TokenMethod,
	"method":                TokenMethod,
	"property":              TokenProperty,
	"field":                 TokenProperty,
	"attribute":             TokenAttribute,
	"variable":              TokenVariable,
	"variable.parameter":    TokenParameter,
	"parameter":             TokenParameter,
	"variable.member":       TokenProperty,
	"tag":                   TokenTag,
	"tag.attribute":         TokenAttribute,
	"namespace":             TokenNamespace,
	"module":                TokenNamespace,
	"label":                 TokenNamespace,
	"diff.plus":             TokenDiffAdd,
	"diff.delta":            TokenKeyword,
	"diff.minus":            TokenDiffDelete,
	"text.diff.add":         TokenDiffAdd,
	"text.diff.delete":      TokenDiffDelete,
	"markup.heading":        TokenHeading,
	"title":                 TokenHeading,
	"text.title":            TokenHeading,
	"markup.italic":         TokenEmphasis,
	"emphasis":              TokenEmphasis,
	"text.emphasis":         TokenEmphasis,
	"markup.bold":           TokenStrong,
	"markup.strong":         TokenStrong,
	"emphasis.strong":       TokenStrong,
	"text.strong":           TokenStrong,
	"markup.link":           TokenLink,
	"link_uri":              TokenLink,
	"link_text":             TokenLink,
	"text.uri":              TokenLink,
	"text.reference":        TokenLink,
	"markup.raw":            TokenCode,
	"text.literal":          TokenCode,
	// Names of Helix.
	"constant.character":        TokenString,
	"constant.character.escape": TokenStringEscape,
	"constant.numeric":          TokenNumber,
	"identifier":                TokenVariable,
	"variable.other.member":     TokenProperty,
	"special":                   TokenKeyword,
	"exception":                 TokenKeyword,
	"warning":                   TokenKeyword,
	"info":                      TokenKeyword,
	"hint":                      TokenKeyword,
	"markup.list":               TokenPunctuation,
	"markup.quote":              TokenComment,
	"markup.reference":          TokenLink,
	"markup.literal":            TokenCode,
	"embedded":                  TokenPlain,
	"none":                      TokenPlain,
	"spell":                     TokenPlain,
}
