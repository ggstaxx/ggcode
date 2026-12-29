// Package ggcode provides ggui code widgets, syntax highlighting lifecycle
// drivers, theme palettes, and ggui.Env integration built on ggcode/syntax.
//
// Root ggcode does not import ggcode/treesitter, so applications only link the
// embedded 18-language tree-sitter grammars when they opt in via
// treesitter.Registry().
package ggcode

import (
	"reflect"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ironpark/ggui"
)

func sameInterface[T any](a, b T) bool {
	va, vb := any(a), any(b)
	if va == nil || vb == nil {
		return va == nil && vb == nil
	}
	ta, tb := reflect.TypeOf(va), reflect.TypeOf(vb)
	if ta != tb || !ta.Comparable() {
		return false
	}
	// Structs containing interface fields can still be runtime-uncomparable if
	// an interface field holds a non-comparable concrete type; guard safely.
	defer func() { _ = recover() }()
	return va == vb
}

// RegistryKey supplies a default syntax.Registry through ggui.Env so widgets
// such as ggcode.CodeBlock can highlight automatically without global state.
var RegistryKey = ggui.NewEnvKeyFunc[syntax.Registry]("ggcode syntax registry", sameInterface[syntax.Registry])

// PaletteKey optionally supplies a custom syntax.Palette through ggui.Env,
// overriding the active theme's default syntax palette.
var PaletteKey = ggui.NewEnvKeyFunc[syntax.Palette]("ggcode syntax palette", sameInterface[syntax.Palette])

// RegistryOf returns the syntax.Registry installed in env, or nil if none.
func RegistryOf(env ggui.Env) syntax.Registry {
	r, _ := env.Get(RegistryKey)
	return r
}

// WithRegistry installs reg in the ggui.Env inherited by child.
func WithRegistry(reg syntax.Registry, child ggui.Widget) *ggui.EnvWidget {
	return ggui.Provide(RegistryKey, reg, child)
}

// PaletteOf returns the syntax.Palette installed in env, or nil if none.
func PaletteOf(env ggui.Env) syntax.Palette {
	p, _ := env.Get(PaletteKey)
	return p
}

// WithPalette installs p in the ggui.Env inherited by child.
func WithPalette(p syntax.Palette, child ggui.Widget) *ggui.EnvWidget {
	return ggui.Provide(PaletteKey, p, child)
}
