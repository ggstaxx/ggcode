package gen

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"sort"
)

type nfaKind uint8

const (
	nfaAdvance nfaKind = iota
	nfaSplit
	nfaAccept
)

type nfaState struct {
	kind  nfaKind
	sep   bool    // nfaAdvance: part of the separators before a token
	chars charSet // nfaAdvance
	next  int32   // nfaAdvance, nfaSplit
	other int32   // nfaSplit
	token int32   // nfaAccept
	prec  int     // nfaAdvance, nfaAccept
}

type lexicalVariable struct {
	name     string
	kind     variableKind
	implicit int // literal strings beat patterns of the same length
	start    int32
}

// lexicalGrammar is one automaton holding every token back to back; states
// up to a token's start belong to that token.
type lexicalGrammar struct {
	states    []nfaState
	variables []lexicalVariable
}

func (g *lexicalGrammar) owner(state int32) int {
	return sort.Search(len(g.variables), func(i int) bool { return g.variables[i].start >= state })
}

// owners visits the tokens that states belong to, skipping direct repeats.
func (g *lexicalGrammar) owners(states []int32, f func(token int) bool) {
	prev := -1
	for _, s := range states {
		if v := g.owner(s); v != prev {
			prev = v
			if !f(v) {
				return
			}
		}
	}
}

type nfaBuilder struct {
	states []nfaState
	sep    bool
	precs  []int
}

func implicitPrecedence(r *rule) int {
	switch r.kind {
	case ruleString:
		return 2
	case ruleMetadata:
		if r.meta.main {
			return implicitPrecedence(r.sub()) + 1
		}
		return implicitPrecedence(r.sub())
	}
	return 0
}

func buildNFA(tokens []variable, separators []*rule) (*lexicalGrammar, error) {
	b := &nfaBuilder{precs: []int{0}}
	separator := blank
	if len(separators) > 0 {
		separator = repeat(choice(append(slices.Clone(separators), blank)...))
	}
	g := &lexicalGrammar{}
	for i, t := range tokens {
		if t.rule.isEmpty() {
			return nil, fmt.Errorf("token %q matches the empty string", t.name)
		}
		accept := nfaState{kind: nfaAccept, token: int32(i)}
		if t.rule.kind == ruleMetadata && t.rule.meta.prec.kind == precInteger {
			accept.prec = t.rule.meta.prec.value
		}
		b.sep = false
		if _, err := b.rule(t.rule, b.push(accept)); err != nil {
			return nil, fmt.Errorf("token %q: %w", t.name, err)
		}
		if t.rule.kind != ruleMetadata || !t.rule.meta.main {
			b.sep = true
			if _, err := b.rule(separator, b.last()); err != nil {
				return nil, fmt.Errorf("extras: %w", err)
			}
		}
		g.variables = append(g.variables, lexicalVariable{t.name, t.kind, implicitPrecedence(t.rule), b.last()})
	}
	g.states = b.states
	return g, nil
}

func (b *nfaBuilder) last() int32 { return int32(len(b.states) - 1) }

func (b *nfaBuilder) push(s nfaState) int32 {
	b.states = append(b.states, s)
	return b.last()
}

func (b *nfaBuilder) advance(chars charSet, next int32) int32 {
	return b.push(nfaState{kind: nfaAdvance, chars: chars, next: next, prec: top(b.precs), sep: b.sep})
}

func (b *nfaBuilder) split(to int32) { b.push(nfaState{kind: nfaSplit, next: to, other: b.last()}) }

// join makes the last state an entry point for every alternative.
func (b *nfaBuilder) join(alternatives []int32) {
	slices.Sort(alternatives)
	last := b.last()
	for _, a := range slices.Compact(alternatives) {
		if a != last {
			b.split(a)
		}
	}
}

// rule appends states matching r and continuing at next. It reports whether
// anything was added; if so the last state is the entry point.
func (b *nfaBuilder) rule(r *rule, next int32) (bool, error) {
	switch r.kind {
	case ruleBlank:
		return false, nil
	case ruleString:
		for _, c := range slices.Backward([]rune(r.text)) {
			next = b.advance(oneChar(c), next)
		}
		return r.text != "", nil
	case rulePattern:
		re, err := parseRegex(r.text, r.flags != "")
		if err != nil {
			return false, err
		}
		return b.regex(re, next), nil
	case ruleChoice:
		var alternatives []int32
		for _, s := range r.subs {
			added, err := b.rule(s, next)
			if err != nil {
				return false, err
			}
			if added {
				alternatives = append(alternatives, b.last())
			} else {
				alternatives = append(alternatives, next)
			}
		}
		b.join(alternatives)
		return true, nil
	case ruleSeq:
		result := false
		for _, s := range slices.Backward(r.subs) {
			added, err := b.rule(s, next)
			if err != nil {
				return false, err
			}
			result = result || added
			next = b.last()
		}
		return result, nil
	case ruleRepeat:
		loop := b.push(nfaState{kind: nfaAccept})
		added, err := b.rule(r.sub(), loop)
		if added {
			b.states[loop] = nfaState{kind: nfaSplit, next: b.last(), other: next}
		}
		return added, err
	case ruleMetadata:
		if r.meta.prec.kind == precInteger {
			b.precs = append(b.precs, r.meta.prec.value)
			defer pop(&b.precs)
		}
		return b.rule(r.sub(), next)
	}
	return false, errors.New("unexpected rule inside a token")
}

func (b *nfaBuilder) regex(r *regex, next int32) bool {
	switch r.kind {
	case reLiteral:
		for _, c := range slices.Backward(r.text) {
			next = b.advance(oneChar(c), next)
		}
		return true
	case reClass:
		b.advance(r.class, next)
		return true
	case reGroup:
		return b.regex(r.subs[0], next)
	case reConcat:
		return b.sequence(slices.Backward(r.subs), next)
	case reAlternate:
		var alternatives []int32
		for _, s := range r.subs {
			if b.regex(s, next) {
				alternatives = append(alternatives, b.last())
			} else {
				alternatives = append(alternatives, next)
			}
		}
		b.join(alternatives)
		return true
	case reRepeat:
		s := r.subs[0]
		switch {
		case r.max < 0 && r.min == 0:
			return b.zeroOrMore(s, next)
		case r.max < 0 && r.min == 1:
			return b.oneOrMore(s, next)
		case r.max < 0:
			return b.zeroOrMore(s, next) && b.times(s, r.min, next)
		}
		result := b.times(s, r.min, next)
		for range r.max - r.min {
			if result {
				next = b.last()
			}
			if b.optional(s, next) {
				result = true
			}
		}
		return result
	}
	return false
}

func (b *nfaBuilder) sequence(parts func(func(int, *regex) bool), next int32) bool {
	result := false
	for _, s := range parts {
		if b.regex(s, next) {
			result = true
			next = b.last()
		}
	}
	return result
}

func (b *nfaBuilder) times(r *regex, n int, next int32) bool {
	result := false
	for range n {
		if b.regex(r, next) {
			result = true
			next = b.last()
		}
	}
	return result
}

func (b *nfaBuilder) optional(r *regex, next int32) bool {
	if !b.regex(r, next) {
		return false
	}
	b.split(next)
	return true
}

func (b *nfaBuilder) oneOrMore(r *regex, next int32) bool {
	loop := b.push(nfaState{kind: nfaAccept})
	if !b.regex(r, loop) {
		pop(&b.states)
		return false
	}
	b.states[loop] = nfaState{kind: nfaSplit, next: b.last(), other: next}
	return true
}

func (b *nfaBuilder) zeroOrMore(r *regex, next int32) bool {
	if !b.oneOrMore(r, next) {
		return false
	}
	b.split(next)
	return true
}

// nfaCursor is a set of automaton states with splits already followed.
type nfaCursor struct {
	g      *lexicalGrammar
	states []int32
	todo   []int32
}

func (c *nfaCursor) reset(states ...int32) {
	c.states = c.states[:0]
	c.todo = append(c.todo[:0], states...)
	for i := 0; i < len(c.todo); i++ {
		id := c.todo[i]
		s := &c.g.states[id]
		if s.kind == nfaSplit {
			for _, n := range [2]int32{s.next, s.other} {
				if !slices.Contains(c.todo, n) {
					c.todo = append(c.todo, n)
				}
			}
		} else if at, ok := slices.BinarySearch(c.states, id); !ok {
			c.states = slices.Insert(c.states, at, id)
		}
	}
}

func (c *nfaCursor) advances(f func(*nfaState)) {
	for _, id := range c.states {
		if s := &c.g.states[id]; s.kind == nfaAdvance {
			f(s)
		}
	}
}

func (c *nfaCursor) inSeparator() bool {
	found := false
	c.advances(func(s *nfaState) { found = found || s.sep })
	return found
}

func (c *nfaCursor) completions(f func(token, prec int)) {
	for _, id := range c.states {
		if s := &c.g.states[id]; s.kind == nfaAccept {
			f(int(s.token), s.prec)
		}
	}
}

type nfaTransition struct {
	chars  charSet
	sep    bool
	prec   int
	states []int32
}

// transitions groups the outgoing edges into disjoint character sets.
func (c *nfaCursor) transitions() []nfaTransition {
	var result []nfaTransition
	c.advances(func(s *nfaState) {
		chars := s.chars
		for i := 0; i < len(result) && len(chars) > 0; i++ {
			t := &result[i]
			left, both, rest := t.chars.partition(chars)
			if len(both) == 0 {
				continue
			}
			chars = rest
			joint := nfaTransition{chars: both, sep: t.sep && s.sep, prec: max(t.prec, s.prec), states: t.states}
			if at, ok := slices.BinarySearch(t.states, s.next); !ok {
				joint.states = slices.Insert(slices.Clone(t.states), at, s.next)
			}
			if len(left) == 0 {
				*t = joint
			} else {
				t.chars = left
				result = slices.Insert(result, i, joint)
				i++
			}
		}
		if len(chars) > 0 {
			result = append(result, nfaTransition{chars, s.sep, s.prec, []int32{s.next}})
		}
	})
	merged := result[:0]
next:
	for _, t := range result {
		for i := range merged {
			m := &merged[i]
			if m.sep == t.sep && m.prec == t.prec && slices.Equal(m.states, t.states) {
				m.chars = m.chars.union(t.chars)
				continue next
			}
		}
		merged = append(merged, t)
	}
	slices.SortStableFunc(merged, func(a, b nfaTransition) int { return a.chars.compare(b.chars) })
	return merged
}

// preferToken reports whether a completed token wins over another one that
// completed on the same text.
func (g *lexicalGrammar) preferToken(aPrec, a, bPrec, b int) bool {
	return cmp.Or(
		cmp.Compare(aPrec, bPrec),
		cmp.Compare(g.variables[a].implicit, g.variables[b].implicit),
		cmp.Compare(b, a)) > 0
}

// preferTransition reports whether reading on wins over a completed token.
func (g *lexicalGrammar) preferTransition(t *nfaTransition, token, prec int, inSeparator bool) bool {
	if t.prec != prec {
		return t.prec > prec
	}
	if t.sep {
		return false
	}
	if !inSeparator {
		return true
	}
	found := false
	g.owners(t.states, func(v int) bool {
		found = v == token
		return !found
	})
	return found
}
