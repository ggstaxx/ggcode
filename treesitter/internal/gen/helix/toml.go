package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/tomllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

// tomlReader turns a syntax tree of TOML into maps, slices, strings, ints and
// bools.
type tomlReader struct {
	lang *lr.Language
	src  string
	tree lr.Tree
}

func parseTOML(src string) (doc map[string]any, err error) {
	r := &tomlReader{lang: tomllang.Language(), src: src}
	var p lr.Parser
	if err := p.Parse(r.lang, src, &r.tree); err != nil {
		return nil, err
	}
	defer func() {
		if e, ok := recover().(error); ok {
			doc, err = nil, e
		}
	}()
	doc = map[string]any{}
	for i := range r.children(0) {
		switch r.kind(i) {
		case "pair":
			r.pair(doc, i)
		case "table":
			r.table(r.lookup(doc, r.keyOf(i)), i)
		case "table_array_element":
			keys := r.keyOf(i)
			at := r.lookup(doc, keys[:len(keys)-1])
			last := keys[len(keys)-1]
			t := map[string]any{}
			list, _ := at[last].([]any)
			at[last] = append(list, t)
			r.table(t, i)
		case "comment":
		default:
			r.fail(i)
		}
	}
	return doc, nil
}

func (r *tomlReader) fail(i uint32) {
	n := r.tree.Nodes[i]
	panic(fmt.Errorf("unexpected TOML %s: %.80q", r.kind(i), r.src[n.Start:n.End]))
}

func (r *tomlReader) kind(i uint32) string { return r.lang.SymbolName(r.tree.Nodes[i].Symbol) }

func (r *tomlReader) text(i uint32) string {
	n := r.tree.Nodes[i]
	return r.src[n.Start:n.End]
}

// children yields the named children of a node.
func (r *tomlReader) children(i uint32) func(func(uint32) bool) {
	return func(yield func(uint32) bool) {
		for c := i + 1; c < r.tree.Nodes[i].Next; c = r.tree.Nodes[c].Next {
			if r.tree.Nodes[c].Flags()&lr.Named != 0 && !yield(c) {
				return
			}
		}
	}
}

func (r *tomlReader) first(i uint32) uint32 {
	for c := range r.children(i) {
		return c
	}
	r.fail(i)
	return 0
}

func (r *tomlReader) keyOf(i uint32) []string { return r.key(r.first(i)) }

func (r *tomlReader) key(i uint32) []string {
	switch r.kind(i) {
	case "bare_key":
		return []string{r.text(i)}
	case "quoted_key":
		return []string{unquote(r.text(i))}
	case "dotted_key":
		var out []string
		for c := range r.children(i) {
			out = append(out, r.key(c)...)
		}
		return out
	}
	r.fail(i)
	return nil
}

// lookup returns the table under a key, or its last element for a list.
func (r *tomlReader) lookup(t map[string]any, keys []string) map[string]any {
	for _, k := range keys {
		switch v := t[k].(type) {
		case map[string]any:
			t = v
		case []any:
			t = v[len(v)-1].(map[string]any)
		default:
			next := map[string]any{}
			t[k] = next
			t = next
		}
	}
	return t
}

func (r *tomlReader) table(t map[string]any, i uint32) {
	for c := range r.children(i) {
		if r.kind(c) == "pair" {
			r.pair(t, c)
		}
	}
}

func (r *tomlReader) pair(t map[string]any, i uint32) {
	var keys []string
	for c := range r.children(i) {
		if keys == nil {
			keys = r.key(c)
			continue
		}
		r.lookup(t, keys[:len(keys)-1])[keys[len(keys)-1]] = r.value(c)
		return
	}
	r.fail(i)
}

func (r *tomlReader) value(i uint32) any {
	switch s := r.text(i); r.kind(i) {
	case "string":
		return unquote(s)
	case "integer":
		n, err := strconv.Atoi(s)
		if err != nil {
			r.fail(i)
		}
		return n
	case "boolean":
		return s == "true"
	case "array":
		list := []any{}
		for c := range r.children(i) {
			if r.kind(c) != "comment" {
				list = append(list, r.value(c))
			}
		}
		return list
	case "inline_table":
		t := map[string]any{}
		r.table(t, i)
		return t
	}
	r.fail(i)
	return nil
}

func unquote(s string) string {
	if t, ok := strings.CutPrefix(s, "'"); ok {
		return strings.TrimSuffix(t, "'")
	}
	out, err := strconv.Unquote(s)
	if err != nil {
		panic(fmt.Errorf("TOML string %s: %w", s, err))
	}
	return out
}
