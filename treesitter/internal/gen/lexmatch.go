package gen

import "slices"

// Character sets say nothing about the end of input and about bytes that are
// not UTF-8. The reference implementation represents them as the characters
// NUL and -1, and what a lexer state does on those follows from the C
// conditions that its generator writes for the sets of the state. Grammars
// rely on some of that (in Go, "\x00" ends a last statement that has no
// newline), so the types here take the same decisions as that generator.

const (
	nul     rune = 0
	invalid rune = -1

	largeSet = 8 // ranges from which on a set may become a table
)

// largeSets returns the sets that the reference generator puts in tables.
func largeSets(lex *lexicalGrammar, space tokenSpace) []charSet {
	var sets []charSet
	add := func(c charSet) {
		if len(c) > largeSet && !slices.ContainsFunc(sets, func(o charSet) bool { return slices.Equal(c, o) }) {
			sets = append(sets, c)
		}
	}
	for i := range lex.variables {
		b := newLexBuilder(lex)
		tokens := space.empty()
		tokens.add(i)
		b.entry(tokens, space)
		for _, s := range b.table.states {
			var all charSet
			for _, m := range s.moves {
				if m.skip {
					add(m.chars)
				} else {
					all = all.union(m.chars)
				}
			}
			add(all)
		}
	}
	return sets
}

// special returns the transition of s on the character c, which is nul or
// invalid, or nil. With eof set, nul stands for the end of input.
func (s *lexState) special(large []charSet, c rune, eof bool) *lexMove {
	// Many transitions on single characters become a lookup in a map, which
	// does not check for the end of input.
	leading, ranges := 0, 0
	for _, m := range s.moves {
		if m.skip || slices.ContainsFunc(m.chars, func(sp span) bool { return sp.hi-sp.lo > 2 || sp.hi > 1<<16 }) {
			break
		}
		leading++
		ranges += len(m.chars)
	}
	if ranges < 8 {
		leading = 0
	}
	var seen charSet
	for i := range s.moves {
		m := &s.moves[i]
		if i < leading {
			if c == nul && m.chars.has(nul) {
				return m
			}
			seen = seen.union(m.chars)
			continue
		}
		chars := m.chars.ignoring(seen)
		var table, more, less charSet
		if len(chars) >= largeSet {
			for _, l := range large {
				left, both, right := chars.partition(l)
				if len(both) == 0 {
					continue
				}
				left, right = left.ignoring(seen), right.ignoring(seen)
				n := len(left) + len(right)
				if n < len(chars) && (table == nil || n <= len(more)+len(less)) {
					table, more, less = l, left, right
				}
			}
		}
		if table == nil {
			more = chars
		}
		seen = seen.union(m.chars)

		ok := table == nil && len(more) == 0
		if table != nil && c == nul && !eof && table.has(nul) {
			ok = true
		}
		if len(more) > 0 {
			if more.has(charEnd - 1) {
				ok = ok || outside(more.negate().union(oneChar(nul)), c)
			} else {
				ok = ok || !eof && more[0].lo == 0 && (c == nul || more[0].hi > 1)
			}
		}
		if ok && outside(less, c) {
			return m
		}
	}
	return nil
}

// outside evaluates the condition that c is in none of the ranges.
func outside(ranges charSet, c rune) bool {
	if len(ranges) == 0 || ranges[0].lo > 0 {
		return true
	}
	// A range from NUL is written as c > hi, a short one as c != 0.
	return c == invalid && ranges[0].hi <= 2
}

// ignoring returns c with the fewest ranges, given that the characters in
// seen do not matter.
func (c charSet) ignoring(seen charSet) charSet {
	var out charSet
	for _, s := range c {
		if seen.covers(s) {
			continue
		}
		if n := len(out); n > 0 && seen.covers(span{out[n-1].hi, s.lo}) {
			out[n-1].hi = s.hi
		} else {
			out = append(out, s)
		}
	}
	return out
}

func (c charSet) covers(s span) bool {
	return s.lo >= s.hi || slices.ContainsFunc(c, func(r span) bool { return r.lo <= s.lo && s.hi <= r.hi })
}
