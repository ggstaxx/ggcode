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

func (p themePalette) SyntaxStyle(tok syntax.Token) syntax.Style {
	if tok == syntax.TokenPlain {
		return syntax.Style{}
	}
	if p.dark {
		return p.darkStyle(tok)
	}
	return p.lightStyle(tok)
}

func (p themePalette) lightStyle(tok syntax.Token) syntax.Style {
	switch tok {
	case syntax.TokenComment:
		return syntax.Style{Color: p.mutedFg, Italic: true}
	case syntax.TokenKeyword:
		return syntax.Style{Color: color.RGBA{R: 0x89, G: 0x30, B: 0xa8, A: 0xff}}
	case syntax.TokenOperator:
		return syntax.Style{Color: color.RGBA{R: 0x05, G: 0x50, B: 0xae, A: 0xff}}
	case syntax.TokenPunctuation:
		return syntax.Style{Color: p.mutedFg}
	case syntax.TokenString:
		return syntax.Style{Color: color.RGBA{R: 0x11, G: 0x63, B: 0x29, A: 0xff}}
	case syntax.TokenStringEscape:
		return syntax.Style{Color: color.RGBA{R: 0x95, G: 0x38, B: 0x00, A: 0xff}}
	case syntax.TokenNumber, syntax.TokenConstant:
		return syntax.Style{Color: color.RGBA{R: 0x95, G: 0x38, B: 0x00, A: 0xff}}
	case syntax.TokenType:
		return syntax.Style{Color: color.RGBA{R: 0x0a, G: 0x5f, B: 0x73, A: 0xff}}
	case syntax.TokenFunction, syntax.TokenMethod:
		return syntax.Style{Color: color.RGBA{R: 0x09, G: 0x50, B: 0xae, A: 0xff}}
	case syntax.TokenProperty, syntax.TokenAttribute:
		return syntax.Style{Color: color.RGBA{R: 0x05, G: 0x50, B: 0xae, A: 0xff}}
	case syntax.TokenVariable:
		return syntax.Style{Color: p.fg}
	case syntax.TokenParameter:
		return syntax.Style{Color: color.RGBA{R: 0x95, G: 0x38, B: 0x00, A: 0xff}}
	case syntax.TokenTag:
		return syntax.Style{Color: color.RGBA{R: 0x11, G: 0x63, B: 0x29, A: 0xff}}
	case syntax.TokenNamespace:
		return syntax.Style{Color: color.RGBA{R: 0x66, G: 0x39, B: 0xba, A: 0xff}}
	case syntax.TokenDiffAdd:
		return syntax.Style{Color: color.RGBA{R: 0x11, G: 0x63, B: 0x29, A: 0xff}}
	case syntax.TokenDiffDelete:
		return syntax.Style{Color: color.RGBA{R: 0xcf, G: 0x22, B: 0x2e, A: 0xff}}
	case syntax.TokenHeading:
		return syntax.Style{Color: color.RGBA{R: 0x05, G: 0x50, B: 0xae, A: 0xff}, Bold: true}
	case syntax.TokenEmphasis:
		return syntax.Style{Color: color.RGBA{R: 0x89, G: 0x30, B: 0xa8, A: 0xff}, Italic: true}
	case syntax.TokenStrong:
		return syntax.Style{Color: color.RGBA{R: 0x95, G: 0x38, B: 0x00, A: 0xff}, Bold: true}
	case syntax.TokenLink:
		return syntax.Style{Color: color.RGBA{R: 0x09, G: 0x69, B: 0xda, A: 0xff}, Underline: true}
	case syntax.TokenCode:
		return syntax.Style{Color: color.RGBA{R: 0x11, G: 0x63, B: 0x29, A: 0xff}}
	default:
		return syntax.Style{}
	}
}

func (p themePalette) darkStyle(tok syntax.Token) syntax.Style {
	switch tok {
	case syntax.TokenComment:
		return syntax.Style{Color: p.mutedFg, Italic: true}
	case syntax.TokenKeyword:
		return syntax.Style{Color: color.RGBA{R: 0xc6, G: 0x78, B: 0xdd, A: 0xff}}
	case syntax.TokenOperator:
		return syntax.Style{Color: color.RGBA{R: 0x79, G: 0xc0, B: 0xff, A: 0xff}}
	case syntax.TokenPunctuation:
		return syntax.Style{Color: p.mutedFg}
	case syntax.TokenString:
		return syntax.Style{Color: color.RGBA{R: 0x98, G: 0xc3, B: 0x79, A: 0xff}}
	case syntax.TokenStringEscape:
		return syntax.Style{Color: color.RGBA{R: 0x56, G: 0xb6, B: 0xc2, A: 0xff}}
	case syntax.TokenNumber, syntax.TokenConstant:
		return syntax.Style{Color: color.RGBA{R: 0xd1, G: 0x9a, B: 0x66, A: 0xff}}
	case syntax.TokenType:
		return syntax.Style{Color: color.RGBA{R: 0xe5, G: 0xc0, B: 0x7b, A: 0xff}}
	case syntax.TokenFunction, syntax.TokenMethod:
		return syntax.Style{Color: color.RGBA{R: 0x61, G: 0xaf, B: 0xef, A: 0xff}}
	case syntax.TokenProperty, syntax.TokenAttribute:
		return syntax.Style{Color: color.RGBA{R: 0xe0, G: 0x6c, B: 0x75, A: 0xff}}
	case syntax.TokenVariable:
		return syntax.Style{Color: p.fg}
	case syntax.TokenParameter:
		return syntax.Style{Color: color.RGBA{R: 0xd1, G: 0x9a, B: 0x66, A: 0xff}}
	case syntax.TokenTag:
		return syntax.Style{Color: color.RGBA{R: 0xe0, G: 0x6c, B: 0x75, A: 0xff}}
	case syntax.TokenNamespace:
		return syntax.Style{Color: color.RGBA{R: 0xe5, G: 0xc0, B: 0x7b, A: 0xff}}
	case syntax.TokenDiffAdd:
		return syntax.Style{Color: color.RGBA{R: 0x7e, G: 0xe7, B: 0x87, A: 0xff}}
	case syntax.TokenDiffDelete:
		return syntax.Style{Color: color.RGBA{R: 0xff, G: 0x7b, B: 0x72, A: 0xff}}
	case syntax.TokenHeading:
		return syntax.Style{Color: color.RGBA{R: 0x79, G: 0xc0, B: 0xff, A: 0xff}, Bold: true}
	case syntax.TokenEmphasis:
		return syntax.Style{Color: color.RGBA{R: 0xc6, G: 0x78, B: 0xdd, A: 0xff}, Italic: true}
	case syntax.TokenStrong:
		return syntax.Style{Color: color.RGBA{R: 0xd1, G: 0x9a, B: 0x66, A: 0xff}, Bold: true}
	case syntax.TokenLink:
		return syntax.Style{Color: color.RGBA{R: 0x58, G: 0xa6, B: 0xff, A: 0xff}, Underline: true}
	case syntax.TokenCode:
		return syntax.Style{Color: color.RGBA{R: 0x98, G: 0xc3, B: 0x79, A: 0xff}}
	default:
		return syntax.Style{}
	}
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
