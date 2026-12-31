# ggcode

Code widgets and zero-CGO pure-Go tree-sitter syntax highlighting for [ggui](https://github.com/ironpark/ggui).

## Packages

- `github.com/ggstaxx/ggcode`: ggui widgets (`CodeBlock`, `CodeBlockOf`, `MarkdownCode`), mount-scoped async driver (`Live`), theme-aware light/dark palettes (`ThemePalette`), and `ggui.Env` helpers (`WithRegistry`, `WithPalette`). Does not link embedded grammars unless opted in.
- `github.com/ggstaxx/ggcode/syntax`: UI-independent highlighting contracts (`Token`, `Style`, `Palette`, `Span`, `Text`, `Point`, `InputEdit`, `Highlights`, `Session`, `Language`, `Registry`, `Chain`, `MapCapture`, `NormalizeSpans`, `Shift`).
- `github.com/ggstaxx/ggcode/treesitter`: Opt-in tree-sitter engine for over 300 languages with Go parsers generated from their grammars. The main ones (`go`, `rust`, `python`, `javascript`, `typescript`, `tsx`, `json`, `yaml`, `toml`, `sql`, `bash`, `css`, `html`, `c`, `cpp`, `markdown`, `markdown_inline`, `diff`) use the queries of the grammars; the others, such as `java`, `kotlin`, `swift`, `ruby` or `php`, come from the [Helix](https://github.com/helix-editor/helix) editor with its queries (MPL-2.0). `treesitter.Languages()` lists them all. It has language injections, incremental re-highlighting of edited text, deterministic step budget, timeout, and context cancellation.

## Quick Start

```go
import (
    "github.com/ggstaxx/ggcode"
    "github.com/ggstaxx/ggcode/treesitter"
    "github.com/ironpark/ggui/ui"
)

// Provide the tree-sitter registry via ggui.Env:
app := ggcode.WithRegistry(treesitter.Registry(),
    ggcode.CodeBlock(src).Language("go").LineNumbers(true),
)

// Highlight fenced code blocks in ui.Markdown:
md := ggcode.WithRegistry(treesitter.Registry(),
    ui.Markdown(doc).OnCode(ggcode.MarkdownCode),
)
```
