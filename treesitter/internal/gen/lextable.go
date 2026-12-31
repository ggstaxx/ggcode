package gen

import (
	"cmp"
	"encoding/binary"
	"slices"
)

type lexMove struct {
	chars charSet
	state int
	skip  bool // the character belongs to the separators before the token
}

type lexState struct {
	accept symbol // or noSymbol
	eof    int    // state to enter at the end of input, or -1
	moves  []lexMove
}

type lexTable struct{ states []lexState }

func (s *lexState) compare(o *lexState) int {
	// noSymbol+1 wraps to zero, so states that accept nothing sort first.
	if d := cmp.Or(cmp.Compare(s.accept+1, o.accept+1), cmp.Compare(s.eof, o.eof)); d != 0 {
		return d
	}
	return slices.CompareFunc(s.moves, o.moves, func(a, b lexMove) int {
		return cmp.Or(a.chars.compare(b.chars), cmp.Compare(a.state, b.state), compareBool(b.skip, a.skip))
	})
}

type lexBuilder struct {
	g     *lexicalGrammar
	c     nfaCursor
	table lexTable
	ids   map[string]int
	queue []lexWork
}

type lexWork struct {
	id     int
	states []int32
	eof    bool
}

func newLexBuilder(g *lexicalGrammar) *lexBuilder {
	return &lexBuilder{g: g, c: nfaCursor{g: g}, ids: map[string]int{}}
}

// entry returns the lexer state that recognizes the given tokens.
func (b *lexBuilder) entry(tokens tokenSet, space tokenSpace) int {
	var starts []int32
	eof := false
	tokens.each(func(bit int) {
		if bit < space.terminals {
			starts = append(starts, b.g.variables[bit].start)
		} else {
			eof = true
		}
	})
	id := b.state(starts, eof)
	for len(b.queue) > 0 {
		w := b.queue[0]
		b.queue = b.queue[1:]
		b.fill(w)
	}
	return id
}

func (b *lexBuilder) state(nfa []int32, eof bool) int {
	b.c.reset(nfa...)
	key := make([]byte, 0, 4*len(b.c.states)+1)
	for _, s := range b.c.states {
		key = binary.LittleEndian.AppendUint32(key, uint32(s))
	}
	if eof {
		key = append(key, 1)
	}
	id, ok := b.ids[string(key)]
	if !ok {
		id = len(b.table.states)
		b.ids[string(key)] = id
		b.table.states = append(b.table.states, lexState{accept: noSymbol, eof: -1})
		b.queue = append(b.queue, lexWork{id, slices.Clone(b.c.states), eof})
	}
	return id
}

func (b *lexBuilder) fill(w lexWork) {
	b.c.states = append(b.c.states[:0], w.states...)
	s := lexState{accept: noSymbol, eof: -1}
	done, donePrec := -1, 0
	b.c.completions(func(token, prec int) {
		if done < 0 || !b.g.preferToken(donePrec, done, prec, token) {
			done, donePrec = token, prec
		}
	})
	moves, inSep := b.c.transitions(), b.c.inSeparator()
	if done >= 0 {
		s.accept = terminal(done)
	} else if len(w.states) == 0 {
		s.accept = symEnd
	}
	if w.eof {
		s.eof = b.state(nil, false)
	}
	for _, t := range moves {
		if done >= 0 && !b.g.preferTransition(&t, done, donePrec, inSep) {
			continue
		}
		s.moves = append(s.moves, lexMove{t.chars, b.state(t.states, w.eof && t.sep), t.sep})
	}
	b.table.states[w.id] = s
}

// buildLexTables builds the main lexer, shared by all parse states, and the
// lexer that tells keywords apart. It assigns every parse state its lexer
// state.
func buildLexTables(t *parseTable, g *syntaxGrammar, lex *lexicalGrammar, space tokenSpace, r *tokenRelations, keywords tokenSet) (main, words lexTable) {
	if g.word != noSymbol {
		b := newLexBuilder(lex)
		b.entry(keywords, space)
		words = b.table
	}
	terminals := space.allTerminals()
	eof := space.bit(symEnd)

	// Parse states share a lexer state whenever accepting the union of their
	// tokens cannot misread any of them.
	type group struct {
		tokens tokenSet
		states []int
	}
	var groups []*group
	canMerge := func(a, b tokenSet) bool {
		for w := range a {
			for d := (a[w] ^ b[w]) & terminals[w]; d != 0; d &= d - 1 {
				i := w<<6 + trailingZeros(d)
				without := a
				if a.has(i) {
					without = b
				}
				if r.mustSplit[i].intersects(without) {
					return false
				}
			}
		}
		return true
	}
next:
	for id := range t.states {
		s := &t.states[id]
		tokens := space.empty()
		for w := range tokens {
			all := (s.tokens[w] | s.reserved[w]) & terminals[w]
			if all&keywords[w] != 0 {
				tokens.add(g.word.index())
			}
			tokens[w] |= all &^ keywords[w]
		}
		if s.tokens.has(eof) {
			tokens.add(eof)
		}
		for _, gr := range groups {
			if canMerge(gr.tokens, tokens) {
				gr.tokens.union(tokens)
				gr.states = append(gr.states, id)
				continue next
			}
		}
		groups = append(groups, &group{tokens, []int{id}})
	}
	b := newLexBuilder(lex)
	for _, gr := range groups {
		entry := b.entry(gr.tokens, space)
		for _, id := range gr.states {
			t.states[id].lex = entry
		}
	}
	return b.table.minimize(t), words
}

// minimize merges equivalent lexer states and sorts them.
func (l *lexTable) minimize(t *parseTable) lexTable {
	bySignature := map[string]int{}
	p := &partition{groupOf: make([]int32, len(l.states))}
	for i := range l.states {
		s := &l.states[i]
		key := binary.AppendUvarint(nil, uint64(s.accept))
		key = append(key, byte(b2i(i == 0)), byte(b2i(s.eof >= 0)))
		for _, m := range s.moves {
			key = append(m.chars.appendKey(key), byte(b2i(m.skip)))
		}
		g, ok := bySignature[string(key)]
		if !ok {
			g = len(p.groups)
			bySignature[string(key)] = g
			p.groups = append(p.groups, nil)
		}
		p.groups[g] = append(p.groups[g], int32(i))
		p.groupOf[i] = int32(g)
	}
	for p.split(1, func(a, b int32) bool {
		x, y := &l.states[a], &l.states[b]
		for i := range x.moves {
			if p.groupOf[x.moves[i].state] != p.groupOf[y.moves[i].state] {
				return true
			}
		}
		return false
	}) {
	}
	merged := make([]lexState, len(p.groups))
	for i, ids := range p.groups {
		merged[i] = l.states[ids[0]].renumber(func(id int) int { return int(p.groupOf[id]) })
	}
	order := make([]int, len(merged))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order[1:], func(a, b int) int { return merged[a].compare(&merged[b]) })
	renumbered := make([]int, len(merged))
	for i, old := range order {
		renumbered[old] = i
	}
	var out lexTable
	for _, old := range order {
		out.states = append(out.states, merged[old].renumber(func(id int) int { return renumbered[id] }))
	}
	for i := range t.states {
		t.states[i].lex = renumbered[p.groupOf[t.states[i].lex]]
	}
	return out
}

func (s lexState) renumber(f func(int) int) lexState {
	s.moves = slices.Clone(s.moves)
	for i := range s.moves {
		s.moves[i].state = f(s.moves[i].state)
	}
	if s.eof >= 0 {
		s.eof = f(s.eof)
	}
	return s
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
