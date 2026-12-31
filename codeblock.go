package ggcode

import (
	"strings"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ironpark/ggui"
	"github.com/ironpark/ggui/ui"
	"github.com/ironpark/ggui/ui/theme"
	"github.com/ironpark/ggui/widget"
)

// CodeBlockWidget wraps ui.CodeBlockWidget with mount-scoped syntax
// highlighting driven by Live. When unmounted, the active syntax.Session is
// closed automatically via Build.OnCleanup.
type CodeBlockWidget struct {
	*ggui.ComponentWidget
	inner        *ui.CodeBlockWidget
	codeVal      *ggui.StateValue[string]
	codeReader   ggui.Readable[string]
	language     string
	header       string
	destructive  bool
	explicitLang syntax.Language
	registry     syntax.Registry
	palette      syntax.Palette
	liveOpts     LiveOptions
}

// CodeBlock creates a syntax-highlighted code surface backed by ui.CodeBlock.
// Supply a registry via Registry, WithRegistry in ggui.Env, or an explicit
// Highlight language.
func CodeBlock(code string) *CodeBlockWidget {
	c := &CodeBlockWidget{
		inner:   ui.CodeBlock(code),
		codeVal: ggui.State(code),
	}
	c.ComponentWidget = ggui.Component(c.build)
	return c
}

// CodeBlockOf creates a syntax-highlighted code surface that reactively
// follows code without rebuilding the widget.
func CodeBlockOf(code ggui.Readable[string]) *CodeBlockWidget {
	return CodeBlock("").BindCode(code)
}

func (c *CodeBlockWidget) build(b ggui.Build) ggui.Widget {
	live := NewLive(b.Port(), c.liveOpts)
	b.OnCleanup(live.Close)

	spans := ggui.Derived(func(r ggui.Read) []widget.TextSpan {
		env := r.Env()

		var code string
		if c.codeReader != nil {
			code = r.Get(c.codeReader)
		} else {
			code = r.Get(c.codeVal)
		}
		if c.destructive || code == "" {
			live.SetLanguage(nil)
			live.SetText(syntax.String(""))
			return nil
		}

		lang := c.resolveLanguage(env, code)
		live.SetLanguage(lang)
		if lang == nil {
			return nil
		}
		live.SetText(syntax.String(code))
		_ = r.Get(live.Revision())

		pal := c.palette
		if pal == nil {
			pal = PaletteOf(env)
		}
		if pal == nil {
			pal = ThemePalette(theme.Of(env))
		}
		return TextSpans(code, live.Current(), pal)
	})
	c.inner.BindSpans(spans)
	return c.inner
}

func (c *CodeBlockWidget) resolveLanguage(env ggui.Env, code string) syntax.Language {
	if c.explicitLang != nil {
		return c.explicitLang
	}
	reg := c.registry
	if reg == nil {
		reg = RegistryOf(env)
	}
	if reg == nil {
		return nil
	}
	spec := syntax.DocumentSpec{
		Language:  c.language,
		Path:      c.header,
		FirstLine: firstLine(code),
	}
	if spec.Language == "" && spec.Path == "" && !strings.HasPrefix(strings.TrimSpace(spec.FirstLine), "#!") {
		return nil
	}
	lang, ok := reg.Resolve(spec)
	if !ok {
		return nil
	}
	return lang
}

func firstLine(s string) string {
	if before, _, ok := strings.Cut(s, "\n"); ok {
		return before
	}
	return s
}

// Highlight sets an explicit syntax.Language for this block, taking precedence
// over Registry and any registry inherited from ggui.Env.
func (c *CodeBlockWidget) Highlight(lang syntax.Language) *CodeBlockWidget {
	c.explicitLang = lang
	return c
}

// Registry installs a syntax.Registry used to resolve a language from the
// block's Language, Header, or FirstLine shebang. When nil, the block checks
// RegistryOf(env).
func (c *CodeBlockWidget) Registry(reg syntax.Registry) *CodeBlockWidget {
	c.registry = reg
	return c
}

// Palette overrides the syntax.Palette for this block. When nil, the block
// checks PaletteOf(env) and then ThemePalette(theme.Of(env)).
func (c *CodeBlockWidget) Palette(pal syntax.Palette) *CodeBlockWidget {
	c.palette = pal
	return c
}

// LiveOptions configures the synchronous fast-path threshold and deadline for
// this block's syntax highlighting driver. Must be called before first mount.
func (c *CodeBlockWidget) LiveOptions(opt LiveOptions) *CodeBlockWidget {
	c.liveOpts = opt
	return c
}

// Key gives the focusable viewport a stable identity across rebuilds.
func (c *CodeBlockWidget) Key(key any) *CodeBlockWidget { c.inner.Key(key); return c }

// Wrap wraps long source lines to the viewport width.
func (c *CodeBlockWidget) Wrap(wrap bool) *CodeBlockWidget { c.inner.Wrap(wrap); return c }

// LineStyles decorates 1-based source lines.
func (c *CodeBlockWidget) LineStyles(styles map[int]ui.CodeLineStyle) *CodeBlockWidget {
	c.inner.LineStyles(styles)
	return c
}

// Code sets a static source string before mount and detaches any BindCode
// reader. For reactive updates after mount, pass a Readable via CodeBlockOf or
// BindCode.
func (c *CodeBlockWidget) Code(code string) *CodeBlockWidget {
	c.codeReader = nil
	c.codeVal = ggui.State(code)
	c.inner.Code(code)
	return c
}

// BindCode follows a reactive source reader during layout and when copying.
func (c *CodeBlockWidget) BindCode(code ggui.Readable[string]) *CodeBlockWidget {
	c.codeReader = code
	c.inner.BindCode(code)
	return c
}

// Language sets the language label and syntax resolution hint.
func (c *CodeBlockWidget) Language(language string) *CodeBlockWidget {
	c.language = language
	c.inner.Language(language)
	return c
}

// Header sets an optional title (such as a filename) before the language label
// and supplies the Path hint for syntax resolution.
func (c *CodeBlockWidget) Header(header string) *CodeBlockWidget {
	c.header = header
	c.inner.Header(header)
	return c
}

// Footer places a widget under the code body.
func (c *CodeBlockWidget) Footer(w ggui.Widget) *CodeBlockWidget { c.inner.Footer(w); return c }

// Destructive renders the block in destructive error styling without syntax
// highlighting.
func (c *CodeBlockWidget) Destructive() *CodeBlockWidget {
	c.destructive = true
	c.inner.Destructive()
	return c
}

// Small renders the block at caption size with tighter padding.
func (c *CodeBlockWidget) Small() *CodeBlockWidget { c.inner.Small(); return c }

// LineNumbers toggles the non-selectable line-number gutter.
func (c *CodeBlockWidget) LineNumbers(show bool) *CodeBlockWidget {
	c.inner.LineNumbers(show)
	return c
}

// StartLine sets the first gutter number, clamped to one.
func (c *CodeBlockWidget) StartLine(line int) *CodeBlockWidget {
	c.inner.StartLine(line)
	return c
}

// CopyButton toggles the built-in copy button.
func (c *CodeBlockWidget) CopyButton(show bool) *CodeBlockWidget {
	c.inner.CopyButton(show)
	return c
}

// Height caps the code viewport height in logical pixels (0 = unconstrained).
func (c *CodeBlockWidget) Height(px float64) *CodeBlockWidget { c.inner.Height(px); return c }

// OnCopy runs after copying, with the exact original source string.
func (c *CodeBlockWidget) OnCopy(fn func(string)) *CodeBlockWidget { c.inner.OnCopy(fn); return c }

// MarkdownCode is an adapter for ui.MarkdownWidget.OnCode that renders fenced
// code blocks using ggcode.CodeBlock and the syntax.Registry inherited from
// ggui.Env.
func MarkdownCode(_ int, src, lang string) ggui.Widget {
	return CodeBlock(src).Language(lang).Height(0)
}

// MarkdownCodeWith returns a ui.MarkdownWidget.OnCode callback bound to reg.
func MarkdownCodeWith(reg syntax.Registry) func(int, string, string) ggui.Widget {
	return func(_ int, src, lang string) ggui.Widget {
		return CodeBlock(src).Language(lang).Registry(reg).Height(0)
	}
}
