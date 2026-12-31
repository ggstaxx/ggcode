// Package helix supplies opt-in tree-sitter grammars and queries from the
// Helix editor (over 300 additional languages on top of package treesitter's
// 18 core languages).
//
// Importing this package links the Helix grammars and embeds their queries
// (MPL-2.0) only when opted in; applications that import only package
// treesitter do not link them. Importing this package has no init() side
// effects and does not import ggui.
//
// Pass helix.Registry() to ggcode.WithRegistry or ggcode.CodeBlock.Registry,
// or compose custom engines with helix.NewEngine(...) /
// treesitter.NewEngine(treesitter.WithPack(helix.Pack()), ...).
package helix

import (
	"sync"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter"
	"github.com/ggstaxx/ggcode/treesitter/internal/pack"
)

type bundle struct{}

func (bundle) Name() string { return "helix" }

func (bundle) TreesitterPack() *pack.Pack { return helixPack }

var helixPack = &pack.Pack{
	Name:    "helix",
	Queries: queryFS,
	Entries: helixEntries[:],
}

// Pack returns the opt-in Helix grammar pack for use with
// treesitter.WithPack.
func Pack() treesitter.Pack { return bundle{} }

// NewEngine creates a treesitter.Engine preloaded with the 18 core languages
// and all Helix languages, supporting cross-language injections between them.
func NewEngine(opts ...treesitter.Option) *treesitter.Engine {
	all := make([]treesitter.Option, 0, len(opts)+1)
	all = append(all, treesitter.WithPack(Pack()))
	all = append(all, opts...)
	return treesitter.NewEngine(all...)
}

var defaultEngine = sync.OnceValue(func() *treesitter.Engine {
	return NewEngine()
})

// Registry returns the shared process-wide syntax.Registry containing both the
// core languages and all Helix languages, initialized lazily on first use.
func Registry() syntax.Registry {
	return defaultEngine()
}

// Languages returns the sorted canonical keys of all user-selectable languages
// available through Registry (core + Helix).
func Languages() []string {
	return defaultEngine().Languages()
}

// Lookup maps spec to one of the languages available through Registry (core +
// Helix). The slices in the returned LanguageConfig are shared and must be
// treated as read-only.
func Lookup(spec syntax.DocumentSpec) (treesitter.LanguageConfig, bool) {
	return defaultEngine().Lookup(spec)
}
