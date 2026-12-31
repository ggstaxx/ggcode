package gen

import (
	"runtime"
	"slices"
	"sync"
	"unicode"
)

// overlap describes how token i can be confused with token j.
type overlap uint8

const (
	matchesPrefix      overlap = 1 << iota // of a string of j, and j then loses
	continues                              // past the end of a string of j
	continuesValidly                       // ... with text that can also follow j
	matchesSeparators                      // j's text continues with i's separators
	matchesSameString                      // and i wins
	matchesOtherString                     // i matches something j does not
	anyOverlap         = matchesSeparators | matchesPrefix | matchesSameString | continues
	conflicting        = continuesValidly | matchesSeparators | matchesSameString
	shorterOrLonger    = continuesValidly | matchesSeparators
)

// tokenRelations holds everything the later passes ask about pairs of
// tokens.
type tokenRelations struct {
	n        int
	matrix   []overlap  // row i, column j
	together []tokenSet // tokens valid in some common parse state

	// Rows of the matrix as sets, for testing one token against many.
	conflicts tokenRows // j: i conflicts with j or beats it on some string
	overlapBy tokenRows // i: i overlaps the row's token
	mustSplit tokenRows // j: lexer states must not mix the row's token and j
}

type tokenRows []tokenSet

func (r *tokenRelations) at(i, j int) overlap { return r.matrix[i*r.n+j] }

// followingTokens computes, for each token, the tokens that can come next.
func followingTokens(g *syntaxGrammar, space tokenSpace, sets *itemSetBuilder) []tokenSet {
	terminals := space.allTerminals()
	result := make([]tokenSet, space.terminals)
	for i := range result {
		result[i] = space.empty()
	}
	visit := func(p *production) {
		for i := 1; i < len(p.steps); i++ {
			next := p.steps[i].sym
			follow := slices.Clone(sets.first[next])
			follow.union(g.reserved[sets.reserved[next]])
			for w := range follow {
				follow[w] &= terminals[w]
			}
			sets.last[p.steps[i-1].sym].each(func(bit int) {
				if bit < space.terminals {
					result[bit].union(follow)
				}
			})
		}
	}
	for _, v := range g.variables {
		for _, p := range v.productions {
			visit(p)
		}
	}
	for _, p := range g.inlinedAll {
		visit(p)
	}
	for _, s := range g.extras {
		if s.isTerminal() {
			for _, set := range result {
				set.add(s.index())
			}
			result[s.index()] = slices.Clone(terminals)
		}
	}
	return result
}

func relateTokens(lex *lexicalGrammar, space tokenSpace, following []tokenSet, states []parseState) *tokenRelations {
	n := space.terminals
	r := &tokenRelations{n: n, matrix: make([]overlap, n*n), together: make([]tokenSet, n)}
	starting := make([]charSet, n)
	c := &nfaCursor{g: lex}
	for i, v := range lex.variables {
		c.reset(v.start)
		c.advances(func(s *nfaState) { starting[i] = starting[i].union(s.chars) })
	}
	follow := make([]charSet, n)
	for i, set := range following {
		set.each(func(bit int) { follow[i] = follow[i].union(starting[bit]) })
	}
	var wg sync.WaitGroup
	rows := make(chan int, n)
	for i := range n {
		rows <- i
	}
	close(rows)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			c := &nfaCursor{g: lex}
			for i := range rows {
				for j := range i {
					r.matrix[i*n+j], r.matrix[j*n+i] = c.compareTokens(i, j, follow)
				}
			}
		})
	}
	wg.Wait()

	for i := range n {
		r.together[i] = space.empty()
	}
	for i := range states {
		s := &states[i]
		s.tokens.each(func(bit int) {
			if bit < n {
				r.together[bit].union(s.tokens)
			}
		})
	}
	rowsOf := func(f func(i, j int) bool) tokenRows {
		out := make(tokenRows, n)
		for i := range out {
			out[i] = space.empty()
			for j := range n {
				if f(i, j) {
					out[i].add(j)
				}
			}
		}
		return out
	}
	r.conflicts = rowsOf(func(i, j int) bool { return r.at(i, j)&conflicting != 0 })
	r.overlapBy = rowsOf(func(i, j int) bool { return r.at(j, i)&anyOverlap != 0 })
	r.mustSplit = rowsOf(func(i, j int) bool {
		return r.at(i, j)&(conflicting|matchesPrefix) != 0 ||
			!r.together[i].has(j) && (r.at(i, j)|r.at(j, i))&anyOverlap != 0
	})
	return r
}

// compareTokens runs both tokens in lockstep over every text they share.
func (c *nfaCursor) compareTokens(i, j int, follow []charSet) (ofI, ofJ overlap) {
	g := c.g
	visited := map[string]bool{}
	queue := [][]int32{{g.variables[i].start, g.variables[j].start}}
	mark := func(token int, o overlap) {
		if token == i {
			ofI |= o
		} else {
			ofJ |= o
		}
	}
	var key []byte
	for len(queue) > 0 {
		states := top(queue)
		pop(&queue)
		// Once only one token is left there is nothing more to compare.
		first, live := -1, 0
		g.owners(states, func(v int) bool {
			if live++; first < 0 {
				first = v
			}
			return true
		})
		if live == 1 {
			mark(first, matchesOtherString)
			continue
		}
		c.reset(states...)
		inSep := c.inSeparator()
		done, donePrec := -1, 0
		c.completions(func(token, prec int) {
			if inSep {
				mark(token, matchesSeparators)
			}
			if done < 0 {
				done, donePrec = token, prec
				return
			}
			if token == done {
				return
			}
			if !g.preferToken(donePrec, done, prec, token) {
				done, donePrec = token, prec
			}
			mark(done, matchesSameString)
		})
		for _, t := range c.transitions() {
			if done >= 0 {
				advanced, still := -1, false
				g.owners(t.states, func(v int) bool {
					if still = v == done; !still {
						advanced = v
					}
					return !still
				})
				if advanced >= 0 && !still {
					if g.preferTransition(&t, done, donePrec, inSep) {
						mark(advanced, continues)
						other := j
						if advanced != i {
							other = i
						}
						if t.chars.intersects(follow[other]) {
							mark(advanced, continuesValidly)
						}
					} else {
						mark(done, matchesPrefix)
					}
				}
			}
			key = key[:0]
			for _, s := range t.states {
				key = append(key, byte(s), byte(s>>8), byte(s>>16), byte(s>>24))
			}
			if !visited[string(key)] {
				visited[string(key)] = true
				queue = append(queue, t.states)
			}
		}
	}
	return ofI, ofJ
}

// findKeywords selects the tokens that can be lexed as the word token first
// and told apart afterwards. This keeps the main lexer small.
func findKeywords(g *syntaxGrammar, lex *lexicalGrammar, space tokenSpace, r *tokenRelations, states []parseState) tokenSet {
	keywords := space.empty()
	if g.word == noSymbol {
		return keywords
	}
	word := g.word.index()
	candidates := space.empty()
	c := &nfaCursor{g: lex}
	for i, v := range lex.variables {
		c.reset(v.start)
		if c.alphabetic() && r.at(i, word)&(matchesSameString|matchesOtherString) == matchesSameString {
			candidates.add(i)
		}
	}
	// Pairs that meet in a state where the word token is not valid.
	apart := make([]tokenSet, r.n)
	for i := range states {
		s := &states[i]
		if s.tokens == nil || s.tokens.has(word) {
			continue
		}
		s.tokens.each(func(bit int) {
			if bit < r.n && candidates.has(bit) {
				if apart[bit] == nil {
					apart[bit] = space.empty()
				}
				apart[bit].union(s.tokens)
			}
		})
	}
	candidates.each(func(k int) {
		for o := range r.n {
			if candidates.has(o) {
				if o != k && r.at(o, k)&matchesSameString != 0 {
					return // shadowed by another keyword
				}
				continue
			}
			// Lexing the word token where only the keyword was valid must not
			// create a conflict that was not there before.
			if apart[k] != nil && apart[k].has(o) && r.at(k, o) != r.at(word, o) {
				return
			}
		}
		keywords.add(k)
	})
	return keywords
}

func (c *nfaCursor) alphabetic() bool {
	ok := true
	c.advances(func(s *nfaState) {
		if s.sep || !ok {
			return
		}
		for _, sp := range s.chars {
			for r := rune(sp.lo); r < rune(sp.hi) && ok; r++ {
				ok = r == '_' || unicode.IsLetter(r) || unicode.In(r, unicode.Nl, unicode.Other_Alphabetic)
			}
		}
	})
	return ok
}
