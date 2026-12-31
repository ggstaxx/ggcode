package ggcode

import (
	"image/color"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ironpark/ggui"
	"github.com/ironpark/ggui/ui/theme"
	"github.com/ironpark/ggui/widget"
)

type themePalette struct {
	dark    bool
	fg      color.Color
	mutedFg color.Color
}

// ThemePalette returns a high-contrast light or dark syntax.Palette matched to
// t's background luminance and base foreground tokens.
func ThemePalette(t theme.Theme) syntax.Palette {
	return themePalette{
		dark:    isDarkColor(t.Bg),
		fg:      t.Fg,
		mutedFg: t.MutedFg,
	}
}

func rgb(r, g, b uint8) color.RGBA { return color.RGBA{R: r, G: g, B: b, A: 0xff} }

var (
	lightStyles = [...]syntax.Style{
		syntax.TokenKeyword:      {Color: rgb(0x89, 0x30, 0xa8)},
		syntax.TokenOperator:     {Color: rgb(0x05, 0x50, 0xae)},
		syntax.TokenString:       {Color: rgb(0x11, 0x63, 0x29)},
		syntax.TokenStringEscape: {Color: rgb(0x95, 0x38, 0x00)},
		syntax.TokenNumber:       {Color: rgb(0x95, 0x38, 0x00)},
		syntax.TokenConstant:     {Color: rgb(0x95, 0x38, 0x00)},
		syntax.TokenType:         {Color: rgb(0x0a, 0x5f, 0x73)},
		syntax.TokenFunction:     {Color: rgb(0x09, 0x50, 0xae)},
		syntax.TokenMethod:       {Color: rgb(0x09, 0x50, 0xae)},
		syntax.TokenProperty:     {Color: rgb(0x05, 0x50, 0xae)},
		syntax.TokenAttribute:    {Color: rgb(0x05, 0x50, 0xae)},
		syntax.TokenParameter:    {Color: rgb(0x95, 0x38, 0x00)},
		syntax.TokenTag:          {Color: rgb(0x11, 0x63, 0x29)},
		syntax.TokenNamespace:    {Color: rgb(0x66, 0x39, 0xba)},
		syntax.TokenDiffAdd:      {Color: rgb(0x11, 0x63, 0x29)},
		syntax.TokenDiffDelete:   {Color: rgb(0xcf, 0x22, 0x2e)},
		syntax.TokenHeading:      {Color: rgb(0x05, 0x50, 0xae), Bold: true},
		syntax.TokenEmphasis:     {Color: rgb(0x89, 0x30, 0xa8), Italic: true},
		syntax.TokenStrong:       {Color: rgb(0x95, 0x38, 0x00), Bold: true},
		syntax.TokenLink:         {Color: rgb(0x09, 0x69, 0xda), Underline: true},
		syntax.TokenCode:         {Color: rgb(0x11, 0x63, 0x29)},
	}
	darkStyles = [...]syntax.Style{
		syntax.TokenKeyword:      {Color: rgb(0xc6, 0x78, 0xdd)},
		syntax.TokenOperator:     {Color: rgb(0x79, 0xc0, 0xff)},
		syntax.TokenString:       {Color: rgb(0x98, 0xc3, 0x79)},
		syntax.TokenStringEscape: {Color: rgb(0x56, 0xb6, 0xc2)},
		syntax.TokenNumber:       {Color: rgb(0xd1, 0x9a, 0x66)},
		syntax.TokenConstant:     {Color: rgb(0xd1, 0x9a, 0x66)},
		syntax.TokenType:         {Color: rgb(0xe5, 0xc0, 0x7b)},
		syntax.TokenFunction:     {Color: rgb(0x61, 0xaf, 0xef)},
		syntax.TokenMethod:       {Color: rgb(0x61, 0xaf, 0xef)},
		syntax.TokenProperty:     {Color: rgb(0xe0, 0x6c, 0x75)},
		syntax.TokenAttribute:    {Color: rgb(0xe0, 0x6c, 0x75)},
		syntax.TokenParameter:    {Color: rgb(0xd1, 0x9a, 0x66)},
		syntax.TokenTag:          {Color: rgb(0xe0, 0x6c, 0x75)},
		syntax.TokenNamespace:    {Color: rgb(0xe5, 0xc0, 0x7b)},
		syntax.TokenDiffAdd:      {Color: rgb(0x7e, 0xe7, 0x87)},
		syntax.TokenDiffDelete:   {Color: rgb(0xff, 0x7b, 0x72)},
		syntax.TokenHeading:      {Color: rgb(0x79, 0xc0, 0xff), Bold: true},
		syntax.TokenEmphasis:     {Color: rgb(0xc6, 0x78, 0xdd), Italic: true},
		syntax.TokenStrong:       {Color: rgb(0xd1, 0x9a, 0x66), Bold: true},
		syntax.TokenLink:         {Color: rgb(0x58, 0xa6, 0xff), Underline: true},
		syntax.TokenCode:         {Color: rgb(0x98, 0xc3, 0x79)},
	}
)

func (p themePalette) SyntaxStyle(tok syntax.Token) syntax.Style {
	switch tok {
	case syntax.TokenPlain:
		return syntax.Style{}
	case syntax.TokenComment:
		return syntax.Style{Color: p.mutedFg, Italic: true}
	case syntax.TokenPunctuation:
		return syntax.Style{Color: p.mutedFg}
	case syntax.TokenVariable:
		return syntax.Style{Color: p.fg}
	}
	table := &lightStyles
	if p.dark {
		table = &darkStyles
	}
	if int(tok) < len(table) {
		return table[tok]
	}
	return syntax.Style{}
}

func isDarkColor(c color.Color) bool {
	if c == nil {
		return false
	}
	r, g, b, _ := c.RGBA()
	// Perceived luminance in 16-bit channel space (0..65535).
	lum := 0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b)
	return lum < 32768
}

// TextSpans projects hl onto code using pal, returning styled widget.TextSpans
// suitable for ui.CodeBlockWidget.BindSpans or widget.RichText.
//
// Returns nil when code is empty, hl is nil, hl.Len() != len(code), or no
// spans overlap code, allowing callers such as ui.CodeBlock to fall back to
// plain code rendering cleanly.
func TextSpans(code string, hl syntax.Highlights, pal syntax.Palette) []widget.TextSpan {
	if code == "" || hl == nil || hl.Len() != len(code) {
		return nil
	}
	spans := hl.Spans(nil, 0, len(code))
	if len(spans) == 0 {
		return nil
	}
	out := make([]widget.TextSpan, 0, len(spans)*2+1)
	pos := 0
	for _, s := range spans {
		if s.Start < pos || s.Start >= s.End || s.End > len(code) {
			continue
		}
		if s.Start > pos {
			out = append(out, widget.Span(code[pos:s.Start]))
		}
		sp := widget.Span(code[s.Start:s.End])
		st := syntax.StyleOf(pal, s.Token)
		if st.Color != nil {
			sp = sp.Color(st.Color)
		}
		if st.Bold {
			sp = sp.Weight(ggui.WeightBold)
		}
		if st.Italic {
			sp = sp.Italic()
		}
		if st.Underline {
			sp = sp.Underline()
		}
		if st.Strike {
			sp = sp.Strike()
		}
		out = append(out, sp)
		pos = s.End
	}
	if pos == 0 {
		return nil
	}
	if pos < len(code) {
		out = append(out, widget.Span(code[pos:]))
	}
	return out
}
