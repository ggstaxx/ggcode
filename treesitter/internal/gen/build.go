package gen

import (
	"cmp"
	"fmt"
	"math"
	"math/bits"
	"slices"
)

func trailingZeros(w uint64) int { return bits.TrailingZeros64(w) }

// tables is the finished grammar, still in terms of grammar symbols.
type tables struct {
	name     string
	g        *syntaxGrammar
	lex      *lexicalGrammar
	space    tokenSpace
	parse    *parseTable
	main     lexTable
	words    lexTable
	keywords tokenSet
	relation *tokenRelations
}

func build(data []byte) (*tables, error) {
	in, err := parseGrammar(data)
	if err != nil {
		return nil, err
	}
	g, lex, space, err := prepare(in)
	if err != nil {
		return nil, err
	}
	sets := newItemSetBuilder(g, space)
	following := followingTokens(g, space, sets)
	t, err := buildParseTable(g, lex, space, sets)
	if err != nil {
		return nil, err
	}
	for i := range t.states {
		t.states[i].index(space)
	}
	r := relateTokens(lex, space, following, t.states)
	keywords := findKeywords(g, lex, space, r, t.states)
	t.fillErrorState(g, space, r, keywords)
	t.collectSymbols(g, space)
	t.minimize(g, space, r, keywords)
	main, words := buildLexTables(t, g, lex, space, r, keywords)
	t.assignExternalStates(g, space)
	t.markFragile(space, r)
	if len(t.states) > math.MaxUint16 {
		return nil, fmt.Errorf("%d parse states exceed the limit of %d", len(t.states), math.MaxUint16)
	}
	return &tables{in.name, g, lex, space, t, main, words, keywords, r}, nil
}

func (s *parseState) index(space tokenSpace) {
	s.tokens = space.empty()
	for _, t := range s.terms {
		s.tokens.add(space.bit(t.sym))
	}
}

// fillErrorState decides which tokens the lexer looks for while recovering:
// all of them, except those that would hide a token that is otherwise
// unmistakable.
func (t *parseTable) fillErrorState(g *syntaxGrammar, space tokenSpace, r *tokenRelations, keywords tokenSet) {
	n := space.terminals
	clear := space.empty()
	for i := range n {
		free := true
		for j := range n {
			if j != i && !r.together[i].has(j) && r.at(i, j)&shorterOrLonger != 0 && r.at(j, i)&matchesSeparators == 0 {
				free = false
				break
			}
		}
		if free {
			clear.add(i)
		}
	}
	s := &t.states[0]
	extras := s.tokens
	add := func(sym symbol) {
		if extras.has(space.bit(sym)) {
			return // extra tokens stay extra
		}
		s.terms = append(s.terms, termEntry{sym: sym, actions: []action{{kind: actRecover}}})
	}
	for i, e := range g.externals {
		if e.internal == noSymbol {
			add(external(i))
		}
	}
	add(symEnd)
	for i := range n {
		if !clear.has(i) && !keywords.has(i) && g.word != terminal(i) {
			hides := false
			clear.each(func(c int) {
				hides = hides || !r.together[i].has(c) && r.at(i, c)&conflicting != 0
			})
			if hides {
				continue
			}
		}
		add(terminal(i))
	}
	slices.SortFunc(s.terms, func(a, b termEntry) int { return cmp.Compare(a.sym, b.sym) })
	s.index(space)
}

// collectSymbols numbers the symbols in use: end, the word token, tokens,
// external tokens, then rules.
func (t *parseTable) collectSymbols(g *syntaxGrammar, space tokenSpace) {
	used := map[symbol]bool{}
	for i := range t.states {
		for _, e := range t.states[i].terms {
			used[e.sym] = true
		}
		for _, e := range t.states[i].gotos {
			used[e.sym] = true
		}
	}
	t.symbols = []symbol{symEnd}
	add := func(s symbol) {
		if used[s] {
			t.symbols = append(t.symbols, s)
		}
	}
	if g.word != noSymbol {
		add(g.word)
	}
	for i := range space.terminals {
		if g.word != terminal(i) {
			add(terminal(i))
		}
	}
	for i := range space.externals {
		add(external(i))
	}
	for i := range g.variables {
		add(nonTerminal(i))
	}
}

func (t *parseTable) assignExternalStates(g *syntaxGrammar, space tokenSpace) {
	doubles := map[symbol]int{}
	for i, e := range g.externals {
		if e.internal != noSymbol {
			doubles[e.internal] = i
		}
	}
	t.extStates = []tokenSet{space.empty()}
	for i := range t.states {
		valid := space.empty()
		for _, e := range t.states[i].terms {
			if e.sym.isExternal() {
				valid.add(space.bit(e.sym))
			} else if x, ok := doubles[e.sym]; ok {
				valid.add(space.bit(external(x)))
			}
		}
		id := slices.IndexFunc(t.extStates, func(s tokenSet) bool { return slices.Equal(s, valid) })
		if id < 0 {
			id = len(t.extStates)
			t.extStates = append(t.extStates, valid)
		}
		t.states[i].extLex = id
	}
}

// markFragile finds tokens that would lex differently if other tokens were
// valid; they cannot be reused across states.
func (t *parseTable) markFragile(space tokenSpace, r *tokenRelations) {
	for i := range t.states {
		s := &t.states[i]
		for j := range s.terms {
			if e := &s.terms[j]; e.sym.isTerminal() && r.overlapBy[e.sym.index()].intersects(s.tokens) {
				e.reusable = false
			}
		}
	}
}
