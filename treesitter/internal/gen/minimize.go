package gen

import (
	"cmp"
	"slices"
)

// partition refines groups of states until differ holds for no two states of
// a group. differ sees the grouping as it was when the pass began plus the
// splits made since. Splitting is order dependent; the order used here is
// the reference generator's.
type partition struct {
	groups  [][]int32
	groupOf []int32

	// When differ depends only on the groups of successors, a group needs
	// another look only once a successor of one of its states has moved.
	successors func(id int32, visit func(int32))
	clock      int
	movedAt    []int // by state
	checkedAt  []int // by group
}

func (p *partition) settled(g int) bool {
	if p.successors == nil || g >= len(p.checkedAt) {
		return false
	}
	ok := true
	for _, id := range p.groups[g] {
		p.successors(id, func(to int32) { ok = ok && p.movedAt[to] <= p.checkedAt[g] })
		if !ok {
			return false
		}
	}
	return true
}

func (p *partition) split(from int, differ func(a, b int32) bool) bool {
	changed := false
	if p.movedAt == nil {
		p.movedAt = make([]int, len(p.groupOf))
	}
	moved := make([]bool, len(p.groupOf))
	for g := from; g < len(p.groups); g++ {
		if p.settled(g) {
			continue
		}
		if p.successors != nil {
			for g >= len(p.checkedAt) {
				p.checkedAt = append(p.checkedAt, -1)
			}
			p.checkedAt[g] = p.clock
		}
		ids := p.groups[g]
		var out []int32
		for i, a := range ids {
			if moved[a] {
				continue
			}
			for _, b := range ids[i+1:] {
				if !moved[b] && differ(a, b) {
					moved[b] = true
					out = append(out, b)
				}
			}
		}
		if len(out) == 0 {
			continue
		}
		changed = true
		p.clock++
		p.groups[g] = slices.DeleteFunc(slices.Clone(ids), func(i int32) bool { return moved[i] })
		for _, i := range out {
			p.groupOf[i] = int32(len(p.groups))
			moved[i] = false
			p.movedAt[i] = p.clock
		}
		p.groups = append(p.groups, out)
	}
	return changed
}

type minimizer struct {
	t        *parseTable
	g        *syntaxGrammar
	space    tokenSpace
	r        *tokenRelations
	keywords tokenSet
	doubles  tokenSet // tokens that are both lexed and external
}

func (t *parseTable) minimize(g *syntaxGrammar, space tokenSpace, r *tokenRelations, keywords tokenSet) {
	m := &minimizer{t, g, space, r, keywords, space.empty()}
	for _, e := range g.externals {
		if e.internal != noSymbol {
			m.doubles.add(space.bit(e.internal))
		}
	}
	m.mergeStates()
	m.skipUnitReductions()
	m.dropUnused()
	m.sortBySize()
}

// mergeStates joins states that differ only in lookaheads, where doing so
// cannot change what the lexer or the parser would do on valid input.
func (m *minimizer) mergeStates() {
	states := m.t.states
	cores := int32(0)
	for i := range states {
		cores = max(cores, states[i].core+1)
	}
	p := &partition{groups: make([][]int32, cores), groupOf: make([]int32, len(states))}
	for i := range states {
		c := states[i].core
		p.groups[c] = append(p.groups[c], int32(i))
		p.groupOf[i] = c
	}
	p.split(0, func(a, b int32) bool { return m.conflict(&states[a], &states[b], p.groupOf) })
	p.successors = func(id int32, visit func(int32)) {
		states[id].references(func(to int32) int32 {
			visit(to)
			return to
		})
	}
	for p.split(0, func(a, b int32) bool { return successorsDiffer(&states[a], &states[b], p.groupOf) }) {
	}
	merged := make([]parseState, len(p.groups))
	for i, ids := range p.groups {
		s := states[ids[0]]
		for _, id := range ids[1:] {
			o := &states[id]
			s.terms = mergeSorted(s.terms, o.terms, func(e termEntry) symbol { return e.sym })
			s.gotos = mergeSorted(s.gotos, o.gotos, func(e gotoEntry) symbol { return e.sym })
			s.tokens.union(o.tokens)
			s.reserved.union(o.reserved)
			for w := range s.reserved {
				s.reserved[w] &^= s.tokens[w]
			}
		}
		s.references(func(id int32) int32 { return p.groupOf[id] })
		merged[i] = s
	}
	m.t.states = merged
}

// mergeSorted unites two lists sorted by key, preferring a's entries.
func mergeSorted[T any](a, b []T, key func(T) symbol) []T {
	out := make([]T, 0, max(len(a), len(b)))
	for len(a) > 0 && len(b) > 0 {
		x, y := key(a[0]), key(b[0])
		if x <= y {
			out = append(out, a[0])
			a = a[1:]
			if x == y {
				b = b[1:]
			}
		} else {
			out = append(out, b[0])
			b = b[1:]
		}
	}
	return append(append(out, a...), b...)
}

func (m *minimizer) conflict(a, b *parseState, groupOf []int32) bool {
	i, j := 0, 0
	for i < len(a.terms) || j < len(b.terms) {
		switch {
		case j == len(b.terms) || i < len(a.terms) && a.terms[i].sym < b.terms[j].sym:
			if m.cannotAdd(a.terms[i].sym, b) {
				return true
			}
			i++
		case i == len(a.terms) || b.terms[j].sym < a.terms[i].sym:
			if m.cannotAdd(b.terms[j].sym, a) {
				return true
			}
			j++
		default:
			x, y := a.terms[i].actions, b.terms[j].actions
			if len(x) != len(y) {
				return true
			}
			for k := range x {
				p, q := x[k], y[k]
				if p.kind == actShift && q.kind == actShift {
					p.state, q.state = groupOf[p.state], groupOf[q.state]
				}
				if p != q {
					return true
				}
			}
			i++
			j++
		}
	}
	return false
}

// cannotAdd reports whether making a token valid in s could change how s
// lexes the tokens it already accepts.
func (m *minimizer) cannotAdd(sym symbol, s *parseState) bool {
	if sym == symEndOfExtra || sym.isExternal() {
		return true
	}
	bit := m.space.bit(sym)
	if s.reserved.has(bit) {
		return false
	}
	if m.doubles.has(bit) {
		return true
	}
	// The end of input cannot be confused with a token, but the reference
	// generator treats it like token 0 here. That costs some states; it is
	// kept because merging more states changes where errors are detected, and
	// so the trees of invalid input.
	row := m.r.conflicts[sym.index()]
	word := -1
	if m.g.word != noSymbol {
		word = m.g.word.index()
	}
	isKeyword, isWord := m.keywords.has(bit), bit == word
	for w := range row {
		hit := row[w] & s.tokens[w]
		if isKeyword && word>>6 == w {
			hit &^= 1 << (word & 63)
		}
		if isWord {
			hit &^= m.keywords[w]
		}
		if hit != 0 {
			return true
		}
	}
	return false
}

func successorsDiffer(a, b *parseState, groupOf []int32) bool {
	for i, j := 0, 0; i < len(a.terms) && j < len(b.terms); {
		x, y := &a.terms[i], &b.terms[j]
		switch {
		case x.sym < y.sym:
			i++
		case y.sym < x.sym:
			j++
		default:
			p, q := top(x.actions), top(y.actions)
			if p.kind == actShift && q.kind == actShift && groupOf[p.state] != groupOf[q.state] {
				return true
			}
			i++
			j++
		}
	}
	for i, j := 0, 0; i < len(a.gotos) && j < len(b.gotos); {
		x, y := a.gotos[i], b.gotos[j]
		switch {
		case x.sym < y.sym:
			i++
		case y.sym < x.sym:
			j++
		default:
			if x.state == gotoExtra || y.state == gotoExtra {
				if x.state != y.state {
					return true
				}
			} else if groupOf[x.state] != groupOf[y.state] {
				return true
			}
			i++
			j++
		}
	}
	return false
}

// skipUnitReductions bypasses states whose only purpose is to wrap a node in
// a hidden parent that nobody can observe.
func (m *minimizer) skipUnitReductions() {
	observed := map[symbol]bool{}
	for _, v := range m.g.variables {
		for _, p := range v.productions {
			for _, s := range p.steps {
				if s.alias.ok {
					observed[s.sym] = true
				}
			}
		}
	}
	for s := range m.g.aliases {
		observed[s] = true
	}
	for _, s := range slices.Concat(m.g.supertypes, m.g.extras) {
		observed[s] = true
	}
	unit := map[int32]symbol{}
	for i := range m.t.states {
		sym, only := noSymbol, true
		for _, t := range m.t.states[i].terms {
			for _, a := range t.actions {
				if a.kind == actShiftExtra {
					continue
				}
				if a.kind == actReduce && a.count == 1 && a.production == 0 && !observed[a.sym] &&
					m.g.variables[a.sym.index()].kind != varNamed && (sym == noSymbol || sym == a.sym) {
					sym = a.sym
					continue
				}
				only = false
			}
		}
		if only && sym != noSymbol {
			unit[int32(i)] = sym
		}
	}
	for i := range m.t.states {
		s := &m.t.states[i]
		for done := false; !done; {
			done = true
			// Look targets up in the state as it was before this round.
			before := *s
			before.gotos = slices.Clone(s.gotos)
			s.references(func(id int32) int32 {
				sym, ok := unit[id]
				if !ok {
					return id
				}
				if to, ok := before.target(sym); ok && to != gotoExtra && to != id {
					done = false
					return to
				}
				return id
			})
		}
	}
}

func (m *minimizer) dropUnused() {
	used := make([]bool, len(m.t.states))
	used[0], used[1] = true, true
	for i := range m.t.states {
		m.t.states[i].references(func(id int32) int32 {
			used[id] = true
			return id
		})
	}
	renumbered := make([]int32, len(used))
	var kept []parseState
	for i, u := range used {
		if u {
			renumbered[i] = int32(len(kept))
			kept = append(kept, m.t.states[i])
		}
	}
	for i := range kept {
		kept[i].references(func(id int32) int32 { return renumbered[id] })
	}
	m.t.states = kept
}

// sortBySize puts the states with the most entries first, after the error
// and start states.
func (m *minimizer) sortBySize() {
	states := m.t.states
	size := func(i int32) int {
		if i <= 1 {
			return 1<<30 - int(i)
		}
		return len(states[i].terms) + len(states[i].gotos)
	}
	order := make([]int32, len(states))
	for i := range order {
		order[i] = int32(i)
	}
	slices.SortStableFunc(order, func(a, b int32) int { return cmp.Compare(size(b), size(a)) })
	renumbered := make([]int32, len(states))
	sorted := make([]parseState, len(states))
	for i, old := range order {
		renumbered[old] = int32(i)
		sorted[i] = states[old]
	}
	for i := range sorted {
		sorted[i].references(func(id int32) int32 { return renumbered[id] })
	}
	m.t.states = sorted
}
