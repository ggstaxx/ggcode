// Package pack defines the internal contract used by opt-in grammar bundles
// (such as treesitter/helix) to register additional languages and embedded
// queries with treesitter.Engine without creating import cycles or exposing
// internal parser types in the public API.
package pack

import (
	"io/fs"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

// Entry describes one grammar and its language metadata inside a Pack.
type Entry struct {
	Key          string
	Info         syntax.LanguageInfo
	Comment      string
	TabSize      int
	Aliases      []string
	Extensions   []string
	Filenames    []string
	Globs        []string
	Shebangs     []string
	InternalOnly bool
	Queries      string // directory under Pack.Queries/queries, if not Key
	Load         func() *lr.Language
}

// Pack is an immutable collection of grammars and their embedded queries.
type Pack struct {
	Name    string
	Queries fs.FS // filesystem containing "queries/<dir>/{highlights,injections}.scm"
	Entries []Entry
}

// Provider is implemented by values of treesitter.Pack.
type Provider interface {
	TreesitterPack() *Pack
}
