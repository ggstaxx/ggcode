package gen

import (
	"cmp"
	"maps"
	"slices"
)

// numbered is a grammar with its symbols, aliases and fields replaced by the
// small integers the parser works with. Symbol 0 is the end of input; tokens
// come before rules, and names that exist only as aliases come last.
type numbered struct {
	*tables
	symbols    []symbolInfo
	rules      int // number of symbols that are not alias-only
	tokens     int // number of symbols that can be lookaheads
	word       int // symbol of the word token, or 0
	fields     []string
	infos      []numberedInfo
	ids        map[symbol]int
	publicOf   map[symbol]int
	aliasNames map[alias]int
	subtypes   [][]int // the nodes that each supertype stands for, by symbol
}

type symbolInfo struct {
	name      string
	visible   bool
	named     bool
	supertype bool
	public    int // the symbol reported for nodes of this one
}

type numberedInfo struct {
	aliases []int // by child, 0 for none
	fields  []fieldEntry
}

type fieldEntry struct {
	child, field int // field is 1-based
	inherited    bool
}

func (t *tables) nameAndKind(s symbol) (string, variableKind) {
	switch s.kind() {
	case kindTerminal:
		v := &t.lex.variables[s.index()]
		return v.name, v.kind
	case kindNonTerminal:
		v := &t.g.variables[s.index()]
		return v.name, v.kind
	case kindExternal:
		v := &t.g.externals[s.index()]
		return v.name, v.kind
	}
	return "end", varHidden
}

func (t *tables) number() *numbered {
	n := &numbered{
		tables: t, ids: map[symbol]int{}, publicOf: map[symbol]int{}, aliasNames: map[alias]int{},
	}
	syms := t.parse.symbols
	n.rules = len(syms)
	for i, s := range syms {
		n.ids[s] = i
		if s.isTerminal() || s == symEnd || s.isExternal() && t.g.externals[s.index()].internal == noSymbol {
			n.tokens++
		}
	}
	n.ids[symEndOfExtra] = 0
	if t.g.word != noSymbol {
		n.word = n.ids[t.g.word]
	}

	// Different symbols with the same public name and kind are one node type
	// to the outside.
	type public struct {
		name string
		kind variableKind
	}
	publicName := func(s symbol) public {
		name, kind := t.nameAndKind(s)
		return public{name, kind}
	}
	mapped := map[symbol]symbol{}
	for _, s := range syms {
		to := s
		if a := t.g.aliases[s]; a.ok {
			for _, o := range syms {
				if b := t.g.aliases[o]; b.ok {
					if o < to && a == b {
						to = o
					}
				} else if publicName(o) == (public{a.value, a.kind()}) {
					to = o
					break
				}
			}
		} else if s.isTerminal() {
			for _, o := range syms {
				if publicName(o) == publicName(s) {
					if mapped[o] != s || o == s {
						to = o
					}
					break
				}
			}
		}
		mapped[s] = to
	}
	for _, s := range syms {
		n.publicOf[s] = n.ids[mapped[s]]
		info := symbolInfo{public: n.publicOf[s], supertype: slices.Contains(t.g.supertypes, s)}
		if a := t.g.aliases[s]; a.ok {
			info.name, info.visible, info.named = a.value, true, a.named
			info.supertype = false
		} else {
			name, kind := t.nameAndKind(s)
			info.name = name
			info.visible = kind.visible()
			info.named = kind == varNamed || kind == varHidden
			info.supertype = info.supertype && kind == varHidden
		}
		n.symbols = append(n.symbols, info)
	}

	var extra []alias
	names := map[string]int{}
	for _, info := range t.parse.infos {
		for name := range info.fields {
			names[name] = 0
		}
		for _, a := range info.aliases {
			if _, seen := n.aliasNames[a]; seen || !a.ok {
				continue
			}
			at := slices.IndexFunc(syms, func(s symbol) bool {
				if b := t.g.aliases[s]; b.ok {
					return a == b
				}
				return publicName(s) == (public{a.value, a.kind()})
			})
			if at >= 0 {
				n.aliasNames[a] = n.publicOf[syms[at]]
			} else {
				n.aliasNames[a] = -1
				extra = append(extra, a)
			}
		}
	}
	slices.SortFunc(extra, func(a, b alias) int {
		return cmp.Or(cmp.Compare(a.value, b.value), compareBool(a.named, b.named))
	})
	for _, a := range extra {
		id := len(n.symbols)
		n.aliasNames[a] = id
		n.symbols = append(n.symbols, symbolInfo{a.value, true, a.named, false, id})
	}
	n.fields = slices.Sorted(maps.Keys(names))
	for i, name := range n.fields {
		names[name] = i + 1
	}
	for _, info := range t.parse.infos {
		var out numberedInfo
		for _, a := range info.aliases {
			out.aliases = append(out.aliases, n.aliasNames[a])
		}
		for _, name := range slices.Sorted(maps.Keys(info.fields)) {
			for _, at := range info.fields[name] {
				out.fields = append(out.fields, fieldEntry{at.index, names[name], at.inherited})
			}
		}
		n.infos = append(n.infos, out)
	}
	n.findSubtypes()
	return n
}

// findSubtypes looks up the nodes that can stand where a rule asks for a
// supertype, which is no node itself.
func (n *numbered) findSubtypes() {
	n.subtypes = make([][]int, n.rules)
	for _, super := range n.g.supertypes {
		id, ok := n.ids[super]
		if !ok || !n.symbols[id].supertype {
			continue
		}
		seen := map[symbol]bool{super: true}
		var out []int
		var visit func(s symbol)
		visit = func(s symbol) {
			for _, p := range n.g.variables[s.index()].productions {
				for _, step := range p.steps {
					c, ok := n.ids[step.sym]
					switch {
					case step.alias.ok:
						if a, ok := n.aliasNames[step.alias]; ok {
							out = append(out, a)
						}
					case ok && n.symbols[c].visible:
						out = append(out, n.symbols[c].public)
					case step.sym.isNonTerminal() && !seen[step.sym]:
						seen[step.sym] = true
						visit(step.sym)
					}
				}
			}
		}
		visit(super)
		slices.Sort(out)
		n.subtypes[id] = slices.Compact(out)
	}
}
