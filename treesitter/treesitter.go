// Package treesitter supplies ggcode's embedded tree-sitter syntax highlighting
// engine: Go parsers for over 300 languages, generated from tree-sitter
// grammars, without cgo. Its only dependency is the regexp package of ggrep.
//
// Most languages, with their queries and file names, come from the Helix
// editor; see helix.go and internal/gen/helix. A language costs memory once it
// is used. Of the queries, only highlights and injections have an effect; the
// predicates #is-not? and #offset! and the capture injection.filename have none.
//
// The grammars and queries have licenses of their own, which are next to them.
// Those queries that come from Helix are under the MPL 2.0.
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

//go:embed all:queries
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
	Globs        []string // lowercase patterns for the last elements of a path
	Shebangs     []string // interpreter basenames matched on #! first line
	InternalOnly bool     // reachable via language injection only (e.g. markdown_inline)

	queries string // directory under queries/ if it is not Key
}

// languageCount is the number of languages, whose IDs start with 0.
const languageCount = langCount + LanguageID(len(helixCatalog))

func (id LanguageID) config() *LanguageConfig {
	if id < langCount {
		return &catalog[id]
	}
	return &helixCatalog[id-langCount]
}

func (id LanguageID) grammar() *grammar {
	if id < langCount {
		return grammars[id]
	}
	return helixGrammars[id-langCount]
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
		Aliases:      []string{"markdown_inline", "markdown.inline"},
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
	globs   []pathGlob
	names   []string
}

type pathGlob struct {
	pattern string
	id      LanguageID
}

var tables = sync.OnceValue(func() *lookupTables {
	t := &lookupTables{
		byAlias: make(map[string]LanguageID, 512),
		byExt:   make(map[string]LanguageID, 1024),
		byFile:  make(map[string]LanguageID, 512),
		byBang:  make(map[string]LanguageID, 128),
	}
	// The first languages keep what later ones also claim. Among the others
	// the last one wins, as in Helix, except that a language's own name is
	// always its own.
	add := func(m map[string]LanguageID, keys []string, id LanguageID) {
		for _, k := range keys {
			if old, ok := m[k]; !ok || old >= langCount {
				m[k] = id
			}
		}
	}
	for id := range languageCount {
		cfg := id.config()
		if !cfg.InternalOnly {
			t.names = append(t.names, cfg.Key)
		}
		add(t.byAlias, cfg.Aliases, id)
		add(t.byExt, cfg.Extensions, id)
		add(t.byFile, cfg.Filenames, id)
		add(t.byBang, cfg.Shebangs, id)
		for _, g := range cfg.Globs {
			t.globs = append(t.globs, pathGlob{g, id})
		}
	}
	for id := range languageCount {
		add(t.byAlias, []string{id.config().Key}, id)
	}
	// Of several patterns that match, the longest counts.
	slices.SortStableFunc(t.globs, func(a, b pathGlob) int { return len(b.pattern) - len(a.pattern) })
	slices.Sort(t.names)
	return t
})

// Languages returns the sorted canonical keys of all user-selectable built-in
// languages.
func Languages() []string {
	return slices.Clone(tables().names)
}

// Lookup maps spec (explicit Language, Path filename/extension, or FirstLine
// shebang) to one of the built-in language configurations. The slices in the
// returned LanguageConfig are shared and must be treated as read-only.
func Lookup(spec syntax.DocumentSpec) (LanguageConfig, bool) {
	t := tables()
	if lang := strings.ToLower(strings.TrimSpace(spec.Language)); lang != "" {
		if id, ok := t.byAlias[lang]; ok {
			return *id.config(), true
		}
	}
	if p := strings.TrimSpace(spec.Path); p != "" {
		p = strings.ReplaceAll(p, `\`, "/")
		p = strings.ToLower(p)
		base := path.Base(p)
		if id, ok := t.byFile[base]; ok {
			return *id.config(), true
		}
		for _, g := range t.globs {
			if matchGlob(g.pattern, p) {
				return *g.id.config(), true
			}
		}
		// The longest extension counts: .html.ep before .ep.
		for ext := base; ; {
			i := strings.IndexByte(ext, '.')
			if i < 0 {
				break
			}
			if id, ok := t.byExt[ext[i:]]; ok {
				return *id.config(), true
			}
			ext = ext[i+1:]
		}
	}
	if interp := parseShebang(spec.FirstLine); interp != "" {
		if id, ok := t.byBang[interp]; ok {
			return *id.config(), true
		}
		if i := strings.IndexAny(interp, ".0123456789"); i > 0 { // a version
			if id, ok := t.byBang[interp[:i]]; ok {
				return *id.config(), true
			}
		}
	}
	return LanguageConfig{}, false
}

// matchGlob reports whether the last elements of a path match a pattern. The
// pattern may have ** for any number of elements; if it starts with a slash,
// it must match the whole path.
func matchGlob(pattern, name string) bool {
	if p, ok := strings.CutPrefix(pattern, "/"); ok {
		n, ok := strings.CutPrefix(name, "/")
		return ok && matchElements(p, n)
	}
	for {
		if matchElements(pattern, name) {
			return true
		}
		i := strings.IndexByte(name, '/')
		if i < 0 {
			return false
		}
		name = name[i+1:]
	}
}

func matchElements(pattern, name string) bool {
	for {
		p, patterns, more := strings.Cut(pattern, "/")
		if p == "**" {
			return !more || matchGlob(patterns, name)
		}
		n, names, deeper := strings.Cut(name, "/")
		if ok, _ := path.Match(p, n); !ok || more != deeper {
			return false
		}
		if !more {
			return true
		}
		pattern, name = patterns, names
	}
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

// readQueryFile reads a query of a language. Helix's queries may include those
// of other languages.
func (c *LanguageConfig) readQueryFile(name string) (string, bool) {
	dir := c.queries
	if dir == "" {
		dir = c.Key
	}
	return readQuery(dir, name, nil)
}

func readQuery(dir, name string, outer []string) (string, bool) {
	raw, err := queryFS.ReadFile(path.Join("queries", dir, name))
	if err != nil || slices.Contains(outer, dir) {
		return "", false
	}
	src := string(raw)
	const inherits = "; inherits:"
	if !strings.HasPrefix(src, inherits) && !strings.Contains(src, "\n"+inherits) {
		return src, true
	}
	var b strings.Builder
	for line := range strings.Lines(src) {
		list, ok := strings.CutPrefix(line, inherits)
		if !ok {
			b.WriteString(line)
			continue
		}
		for lang := range strings.SplitSeq(list, ",") {
			q, _ := readQuery(path.Join(path.Dir(dir), strings.TrimSpace(lang)), name, append(outer, dir))
			b.WriteString(q)
			b.WriteByte('\n')
		}
	}
	return b.String(), true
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
