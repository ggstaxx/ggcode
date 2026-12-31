// Package treesitter supplies ggcode's embedded 18-language tree-sitter syntax
// highlighting engine: Go parsers generated from the official tree-sitter
// grammars, without cgo. Its only dependency is the regexp package of ggrep.
//
// A syntax.Session of this package keeps the syntax tree once its text has
// changed, so that after an edit it only parses and matches what is different.
// The highlights are the same as without that.
//
// Importing this package has no init() side effects and does not import ggui.
// Opt in by passing treesitter.Registry() to ggcode.WithRegistry or
// ggcode.CodeBlock.Registry.
package treesitter

import (
	"embed"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/ggstaxx/ggcode/syntax"
)

//go:generate sh internal/gen/build.sh

//go:embed queries
var queryFS embed.FS

// LanguageID identifies an embedded grammar.
type LanguageID int32

const (
	LangGo LanguageID = iota
	LangRust
	LangPython
	LangJavaScript
	LangTypeScript
	LangTSX
	LangJSON
	LangYAML
	LangTOML
	LangSQL
	LangBash
	LangCSS
	LangHTML
	LangC
	LangCPP
	LangMarkdown
	LangMarkdownInline
	LangDiff
	langCount
)

// LanguageConfig describes one built-in language grammar along with editor
// ergonomics (line comment prefix, preferred tab size, file/shebang matching).
type LanguageConfig struct {
	ID           LanguageID
	Key          string // directory under queries/ and canonical alias
	Info         syntax.LanguageInfo
	Comment      string // line comment prefix, e.g. "// ", "# "
	TabSize      int    // preferred tab width; 0 leaves the editor default
	Aliases      []string
	Extensions   []string // lowercase with leading dot
	Filenames    []string // lowercase exact basenames
	Shebangs     []string // interpreter basenames matched on #! first line
	InternalOnly bool     // reachable via language injection only (e.g. markdown_inline)
}

var catalog = [langCount]LanguageConfig{
	LangGo: {
		ID:         LangGo,
		Key:        "go",
		Info:       syntax.LanguageInfo{ID: "go", Name: "Go"},
		Comment:    "// ",
		TabSize:    4,
		Aliases:    []string{"go", "golang"},
		Extensions: []string{".go"},
	},
	LangRust: {
		ID:         LangRust,
		Key:        "rust",
		Info:       syntax.LanguageInfo{ID: "rust", Name: "Rust"},
		Comment:    "// ",
		TabSize:    4,
		Aliases:    []string{"rust", "rs"},
		Extensions: []string{".rs"},
	},
	LangPython: {
		ID:         LangPython,
		Key:        "python",
		Info:       syntax.LanguageInfo{ID: "python", Name: "Python"},
		Comment:    "# ",
		TabSize:    4,
		Aliases:    []string{"python", "py", "py3", "python3"},
		Extensions: []string{".py", ".pyi", ".pyw"},
		Shebangs:   []string{"python", "python3", "python2"},
	},
	LangJavaScript: {
		ID:         LangJavaScript,
		Key:        "javascript",
		Info:       syntax.LanguageInfo{ID: "javascript", Name: "JavaScript"},
		Comment:    "// ",
		TabSize:    2,
		Aliases:    []string{"javascript", "js", "jsx", "mjs", "cjs"},
		Extensions: []string{".js", ".jsx", ".mjs", ".cjs"},
		Shebangs:   []string{"node", "nodejs", "deno", "bun"},
	},
	LangTypeScript: {
		ID:         LangTypeScript,
		Key:        "typescript",
		Info:       syntax.LanguageInfo{ID: "typescript", Name: "TypeScript"},
		Comment:    "// ",
		TabSize:    2,
		Aliases:    []string{"typescript", "ts", "mts", "cts"},
		Extensions: []string{".ts", ".mts", ".cts"},
	},
	LangTSX: {
		ID:         LangTSX,
		Key:        "tsx",
		Info:       syntax.LanguageInfo{ID: "tsx", Name: "TSX"},
		Comment:    "// ",
		TabSize:    2,
		Aliases:    []string{"tsx"},
		Extensions: []string{".tsx"},
	},
	LangJSON: {
		ID:         LangJSON,
		Key:        "json",
		Info:       syntax.LanguageInfo{ID: "json", Name: "JSON"},
		TabSize:    2,
		Aliases:    []string{"json", "jsonc"},
		Extensions: []string{".json", ".jsonc"},
	},
	LangYAML: {
		ID:         LangYAML,
		Key:        "yaml",
		Info:       syntax.LanguageInfo{ID: "yaml", Name: "YAML"},
		Comment:    "# ",
		TabSize:    2,
		Aliases:    []string{"yaml", "yml"},
		Extensions: []string{".yaml", ".yml"},
	},
	LangTOML: {
		ID:         LangTOML,
		Key:        "toml",
		Info:       syntax.LanguageInfo{ID: "toml", Name: "TOML"},
		Comment:    "# ",
		TabSize:    2,
		Aliases:    []string{"toml"},
		Extensions: []string{".toml"},
		Filenames:  []string{"cargo.lock"},
	},
	LangSQL: {
		ID:         LangSQL,
		Key:        "sql",
		Info:       syntax.LanguageInfo{ID: "sql", Name: "SQL"},
		Comment:    "-- ",
		TabSize:    2,
		Aliases:    []string{"sql", "postgres", "postgresql", "pgsql", "sqlite", "mysql"},
		Extensions: []string{".sql"},
	},
	LangBash: {
		ID:         LangBash,
		Key:        "bash",
		Info:       syntax.LanguageInfo{ID: "bash", Name: "Shell"},
		Comment:    "# ",
		TabSize:    2,
		Aliases:    []string{"bash", "sh", "shell", "zsh", "console"},
		Extensions: []string{".sh", ".bash", ".zsh"},
		Filenames:  []string{".bashrc", ".bash_profile", ".zshrc", ".profile"},
		Shebangs:   []string{"sh", "bash", "zsh", "ash", "dash"},
	},
	LangCSS: {
		ID:         LangCSS,
		Key:        "css",
		Info:       syntax.LanguageInfo{ID: "css", Name: "CSS"},
		TabSize:    2,
		Aliases:    []string{"css"},
		Extensions: []string{".css"},
	},
	LangHTML: {
		ID:         LangHTML,
		Key:        "html",
		Info:       syntax.LanguageInfo{ID: "html", Name: "HTML"},
		TabSize:    2,
		Aliases:    []string{"html", "htm"},
		Extensions: []string{".html", ".htm"},
	},
	LangC: {
		ID:         LangC,
		Key:        "c",
		Info:       syntax.LanguageInfo{ID: "c", Name: "C"},
		Comment:    "// ",
		TabSize:    4,
		Aliases:    []string{"c"},
		Extensions: []string{".c", ".h"},
	},
	LangCPP: {
		ID:         LangCPP,
		Key:        "cpp",
		Info:       syntax.LanguageInfo{ID: "cpp", Name: "C++"},
		Comment:    "// ",
		TabSize:    4,
		Aliases:    []string{"cpp", "c++", "cxx", "cc", "hpp"},
		Extensions: []string{".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx"},
	},
	LangMarkdown: {
		ID:         LangMarkdown,
		Key:        "markdown",
		Info:       syntax.LanguageInfo{ID: "markdown", Name: "Markdown"},
		TabSize:    2,
		Aliases:    []string{"markdown", "md"},
		Extensions: []string{".md", ".markdown"},
	},
	LangMarkdownInline: {
		ID:           LangMarkdownInline,
		Key:          "markdown_inline",
		Info:         syntax.LanguageInfo{ID: "markdown_inline", Name: "Markdown Inline"},
		TabSize:      2,
		Aliases:      []string{"markdown_inline"},
		InternalOnly: true,
	},
	LangDiff: {
		ID:         LangDiff,
		Key:        "diff",
		Info:       syntax.LanguageInfo{ID: "diff", Name: "Diff"},
		Aliases:    []string{"diff", "patch"},
		Extensions: []string{".diff", ".patch"},
	},
}

type lookupTables struct {
	byAlias map[string]LanguageID
	byExt   map[string]LanguageID
	byFile  map[string]LanguageID
	byBang  map[string]LanguageID
	names   []string
}

var tables = sync.OnceValue(func() *lookupTables {
	t := &lookupTables{
		byAlias: make(map[string]LanguageID, 64),
		byExt:   make(map[string]LanguageID, 48),
		byFile:  make(map[string]LanguageID, 16),
		byBang:  make(map[string]LanguageID, 16),
	}
	for _, cfg := range catalog {
		if !cfg.InternalOnly {
			t.names = append(t.names, cfg.Key)
		}
		for _, a := range cfg.Aliases {
			t.byAlias[strings.ToLower(a)] = cfg.ID
		}
		for _, ext := range cfg.Extensions {
			t.byExt[strings.ToLower(ext)] = cfg.ID
		}
		for _, f := range cfg.Filenames {
			t.byFile[strings.ToLower(f)] = cfg.ID
		}
		for _, sb := range cfg.Shebangs {
			t.byBang[strings.ToLower(sb)] = cfg.ID
		}
	}
	slices.Sort(t.names)
	return t
})

// Languages returns the sorted canonical keys of all user-selectable built-in
// languages.
func Languages() []string {
	return slices.Clone(tables().names)
}

// Lookup maps spec (explicit Language, Path filename/extension, or FirstLine
// shebang) to one of the built-in language configurations.
func Lookup(spec syntax.DocumentSpec) (LanguageConfig, bool) {
	t := tables()
	if lang := strings.ToLower(strings.TrimSpace(spec.Language)); lang != "" {
		if id, ok := t.byAlias[lang]; ok {
			return catalog[id], true
		}
	}
	if p := strings.TrimSpace(spec.Path); p != "" {
		p = strings.ReplaceAll(p, `\`, "/")
		base := strings.ToLower(path.Base(p))
		if id, ok := t.byFile[base]; ok {
			return catalog[id], true
		}
		if ext := path.Ext(base); ext != "" {
			if id, ok := t.byExt[ext]; ok {
				return catalog[id], true
			}
		}
	}
	if interp := parseShebang(spec.FirstLine); interp != "" {
		if id, ok := t.byBang[interp]; ok {
			return catalog[id], true
		}
	}
	return LanguageConfig{}, false
}

func parseShebang(firstLine string) string {
	line := strings.TrimSpace(firstLine)
	if !strings.HasPrefix(line, "#!") {
		return ""
	}
	fields := strings.Fields(strings.TrimSpace(line[2:]))
	if len(fields) == 0 {
		return ""
	}
	prog := strings.ToLower(path.Base(fields[0]))
	if prog == "env" {
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "-") || strings.Contains(f, "=") {
				continue
			}
			return strings.ToLower(path.Base(f))
		}
		return ""
	}
	return prog
}

func readQueryFile(langKey, name string) (string, bool) {
	raw, err := queryFS.ReadFile(path.Join("queries", langKey, name))
	if err != nil {
		return "", false
	}
	return string(raw), true
}

var defaultEngine = sync.OnceValue(func() *Engine {
	return NewEngine()
})

// Registry returns the shared process-wide tree-sitter syntax.Registry,
// initialized lazily on first use. Calling Registry or importing this package
// has no init() side effects.
func Registry() syntax.Registry {
	return defaultEngine()
}
