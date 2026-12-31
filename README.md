# ggcode

Code widgets and zero-CGO pure-Go tree-sitter syntax highlighting for [ggui](https://github.com/ironpark/ggui).

## Packages

- `github.com/ggstaxx/ggcode`: ggui widgets (`CodeBlock`, `CodeBlockOf`, `MarkdownCode`), mount-scoped async driver (`Live`), theme-aware light/dark palettes (`ThemePalette`), and `ggui.Env` helpers (`WithRegistry`, `WithPalette`). Does not link embedded grammars unless opted in.
- `github.com/ggstaxx/ggcode/syntax`: UI-independent highlighting contracts (`Token`, `Style`, `Palette`, `Span`, `Text`, `Point`, `InputEdit`, `Highlights`, `Session`, `Language`, `Registry`, `Chain`, `MapCapture`, `NormalizeSpans`, `Shift`).
- `github.com/ggstaxx/ggcode/treesitter`: Lightweight opt-in pure-Go tree-sitter engine with 18 core languages (`go`, `rust`, `python`, `javascript`, `typescript`, `tsx`, `json`, `yaml`, `toml`, `sql`, `bash`, `css`, `html`, `c`, `cpp`, `markdown`, `markdown_inline`, `diff`) and their permissive queries. Supports language injections, incremental re-highlighting of edited text, deterministic step budget, timeout, and context cancellation without linking Helix grammars.
- `github.com/ggstaxx/ggcode/treesitter/helix`: Opt-in grammar pack extending `treesitter` to over 300 languages from the [Helix](https://github.com/helix-editor/helix) editor (such as `java`, `kotlin`, `swift`, `ruby`, `php`, `zig`, `dockerfile`, `github-action`) with its queries (MPL-2.0) and full cross-language injections with the 18 core languages.

## Quick Start

```go
import (
    "github.com/ggstaxx/ggcode"
    "github.com/ggstaxx/ggcode/treesitter"
    "github.com/ironpark/ggui/ui"
)

// Provide the lightweight 18-language tree-sitter registry via ggui.Env:
app := ggcode.WithRegistry(treesitter.Registry(),
    ggcode.CodeBlock(src).Language("go").LineNumbers(true),
)

// Highlight fenced code blocks in ui.Markdown:
md := ggcode.WithRegistry(treesitter.Registry(),
    ui.Markdown(doc).OnCode(ggcode.MarkdownCode),
)
```

To opt in to all 300+ languages (core + Helix), use `treesitter/helix`:

```go
import (
    "github.com/ggstaxx/ggcode"
    "github.com/ggstaxx/ggcode/treesitter"
    "github.com/ggstaxx/ggcode/treesitter/helix"
)

// Use the shared 300+ language registry:
app := ggcode.WithRegistry(helix.Registry(),
    ggcode.CodeBlock(src).Language("ruby"),
)

// Or configure a custom Engine with the Helix pack:
eng := helix.NewEngine(treesitter.WithWorkers(2))
// Equivalent to: treesitter.NewEngine(treesitter.WithPack(helix.Pack()), treesitter.WithWorkers(2))
```
