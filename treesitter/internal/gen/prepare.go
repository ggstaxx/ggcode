package gen

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// noReservedWords marks the step of the augmented start production.
const noReservedWords = 1<<31 - 1

type step struct {
	sym      symbol
	prec     precedence
	assoc    associativity
	alias    alias
	field    string
	reserved int // index into syntaxGrammar.reserved
}

func (s *step) compare(o *step) int {
	return cmp.Or(
		cmp.Compare(s.sym, o.sym), s.prec.compare(o.prec), cmp.Compare(s.assoc, o.assoc),
		s.alias.compare(o.alias), cmp.Compare(s.field, o.field), cmp.Compare(s.reserved, o.reserved))
}

type production struct {
	steps   []step
	dynamic int
}

func (p *production) equal(o *production) bool {
	return p.dynamic == o.dynamic && slices.Equal(p.steps, o.steps)
}

type syntaxVariable struct {
	name        string
	kind        variableKind
	productions []*production
}

func (v *syntaxVariable) hidden() bool { return v.kind == varHidden || v.kind == varAuxiliary }

type externalToken struct {
	name     string
	kind     variableKind
	internal symbol // the lexed token it doubles for, or noSymbol
}

// syntaxGrammar is the grammar above the token level.
type syntaxGrammar struct {
	variables  []syntaxVariable
	extras     []symbol
	conflicts  [][]symbol
	externals  []externalToken
	supertypes []symbol
	inline     []symbol
	word       symbol // or noSymbol
	orderings  [][]precedenceEntry
	reserved   []tokenSet
	aliases    map[symbol]alias // default aliases
	inlined    map[inlineKey][]*production
	inlinedAll []*production // values of inlined, in creation order
}

type inlineKey struct {
	production *production
	step       int
}

type wordSymbols struct {
	name  string
	words []symbol
}

// lowering carries a grammar through the preparation passes.
type lowering struct {
	variables  []variable
	externals  []variable
	extras     []*rule
	conflicts  [][]symbol
	inline     []symbol
	supertypes []symbol
	word       symbol
	reserved   []wordSet
	orderings  [][]precedenceEntry

	tokens     []variable
	tokenUses  []int
	tokenIndex map[string]int // rule key -> token
	separators []*rule

	extraSymbols   []symbol
	externalTokens []externalToken
	reservedWords  []wordSymbols
}

// prepare lowers an input grammar into its syntactic and lexical halves.
func prepare(g *inputGrammar) (*syntaxGrammar, *lexicalGrammar, tokenSpace, error) {
	fail := func(err error) (*syntaxGrammar, *lexicalGrammar, tokenSpace, error) {
		return nil, nil, tokenSpace{}, err
	}
	if err := g.validate(); err != nil {
		return fail(err)
	}
	l, err := intern(g)
	if err != nil {
		return fail(err)
	}
	if err := l.extractTokens(); err != nil {
		return fail(err)
	}
	l.expandRepeats()
	space := newTokenSpace(len(l.tokens), len(l.externalTokens))
	sg, err := l.flatten(space)
	if err != nil {
		return fail(err)
	}
	lex, err := buildNFA(l.tokens, l.separators)
	if err != nil {
		return fail(err)
	}
	sg.extractDefaultAliases(len(l.tokens))
	if err := sg.buildInlines(); err != nil {
		return fail(err)
	}
	return sg, lex, space, nil
}

func kindOfName(name string) variableKind {
	if strings.HasPrefix(name, "_") {
		return varHidden
	}
	return varNamed
}

// intern replaces rule names with symbols.
func intern(g *inputGrammar) (*lowering, error) {
	if kindOfName(g.variables[0].name) == varHidden {
		return nil, errors.New("a grammar's start rule must be visible")
	}
	symbols := map[string]symbol{}
	for i, e := range slices.Backward(g.externals) {
		if e.kind == ruleNamed {
			symbols[e.text] = external(i)
		}
	}
	for i, v := range slices.Backward(g.variables) {
		symbols[v.name] = nonTerminal(i)
	}
	var err error
	lookup := func(name, where string) symbol {
		s, ok := symbols[name]
		if !ok && err == nil {
			err = fmt.Errorf("undefined symbol %q in %s", name, where)
		}
		return s
	}
	var resolve func(r *rule, where string) *rule
	resolve = func(r *rule, where string) *rule {
		if r.kind == ruleNamed {
			return ruleOf(lookup(r.text, where))
		}
		return r.mapSubs(func(s *rule) *rule { return resolve(s, where) })
	}
	l := &lowering{word: noSymbol, orderings: g.orderings, tokenIndex: map[string]int{}}
	for _, v := range g.variables {
		l.variables = append(l.variables, variable{v.name, kindOfName(v.name), resolve(v.rule, v.name)})
	}
	for _, e := range g.externals {
		v := variable{kind: varAnonymous, rule: resolve(e, "externals")}
		if e.kind == ruleNamed {
			v.name, v.kind = e.text, kindOfName(e.text)
		}
		l.externals = append(l.externals, v)
	}
	for _, e := range g.extras {
		l.extras = append(l.extras, resolve(e, "extras"))
	}
	for _, n := range g.supertypes {
		s := lookup(n, "supertypes")
		l.supertypes = append(l.supertypes, s)
		if s.isNonTerminal() {
			l.variables[s.index()].kind = varHidden
		}
	}
	for _, set := range g.reserved {
		out := wordSet{name: set.name}
		for _, r := range set.words {
			out.words = append(out.words, resolve(r, "reserved"))
		}
		l.reserved = append(l.reserved, out)
	}
	for _, c := range g.conflicts {
		var out []symbol
		for _, n := range c {
			out = append(out, lookup(n, "conflicts"))
		}
		l.conflicts = append(l.conflicts, out)
	}
	for _, n := range g.inline {
		if s, ok := symbols[n]; ok {
			l.inline = append(l.inline, s)
		}
	}
	if g.word != "" {
		l.word = lookup(g.word, "word")
	}
	return l, err
}

// extractTokens moves every string, pattern and token() into the lexical
// grammar, leaving terminal symbols behind.
func (l *lowering) extractTokens() error {
	for i := range l.variables {
		if err := l.extractFrom(&l.variables[i], i == 0); err != nil {
			return err
		}
	}
	for i := range l.externals {
		if err := l.extractFrom(&l.externals[i], false); err != nil {
			return err
		}
	}

	// A rule that is nothing but a token used nowhere else *is* that token:
	// drop the rule and give the token its name.
	replaced := map[int]int{}
	renumbered := make([]symbol, len(l.variables))
	var kept []variable
	external := map[symbol]bool{}
	for _, e := range l.externals {
		if e.rule.kind == ruleSymbol {
			external[e.rule.sym] = true
		}
	}
	for i, v := range l.variables {
		if v.rule.kind == ruleSymbol && v.rule.sym.isTerminal() && i > 0 {
			t := v.rule.sym.index()
			if l.tokenUses[t] == 1 && (l.tokens[t].kind == varAuxiliary || v.kind != varHidden || external[nonTerminal(i)]) {
				l.tokens[t].kind, l.tokens[t].name = v.kind, v.name
				replaced[i] = t
				renumbered[i] = terminal(t)
				continue
			}
		}
		renumbered[i] = nonTerminal(len(kept))
		kept = append(kept, v)
	}
	l.variables = kept
	replace := func(s symbol) symbol {
		if s.isNonTerminal() {
			return renumbered[s.index()]
		}
		return s
	}
	var replaceIn func(*rule) *rule
	replaceIn = func(r *rule) *rule {
		if r.kind == ruleSymbol {
			return ruleOf(replace(r.sym))
		}
		return r.mapSubs(replaceIn)
	}
	for i := range l.variables {
		l.variables[i].rule = replaceIn(l.variables[i].rule)
	}
	for i, c := range l.conflicts {
		for j := range c {
			c[j] = replace(c[j])
		}
		slices.Sort(c)
		l.conflicts[i] = slices.Compact(c)
	}
	for i, s := range l.supertypes {
		if l.supertypes[i] = replace(s); l.supertypes[i].isTerminal() {
			return fmt.Errorf("terminal rule %q cannot be a supertype", l.tokens[l.supertypes[i].index()].name)
		}
	}
	for i, s := range l.inline {
		l.inline[i] = replace(s)
	}
	for _, r := range l.extras {
		if r.kind == ruleSymbol {
			l.extraSymbols = append(l.extraSymbols, replace(r.sym))
		} else if t, ok := l.tokenIndex[r.key()]; ok {
			l.extraSymbols = append(l.extraSymbols, terminal(t))
		} else {
			l.separators = append(l.separators, r)
		}
	}
	for _, e := range l.externals {
		r := replaceIn(e.rule)
		if r.kind != ruleSymbol {
			return errors.New("non-symbol rules cannot be external tokens")
		}
		switch {
		case r.sym.isNonTerminal():
			return fmt.Errorf("rule %q cannot be both an external token and a non-terminal", l.variables[r.sym.index()].name)
		case r.sym.isExternal():
			l.externalTokens = append(l.externalTokens, externalToken{e.name, e.kind, noSymbol})
		default:
			l.externalTokens = append(l.externalTokens, externalToken{l.tokens[r.sym.index()].name, e.kind, r.sym})
		}
	}
	if l.word != noSymbol {
		if l.word = replace(l.word); l.word.isNonTerminal() {
			return fmt.Errorf("non-terminal %q cannot be the word token", l.variables[l.word.index()].name)
		}
	}
	for _, set := range l.reserved {
		out := wordSymbols{name: set.name}
		for _, r := range set.words {
			if r.kind == ruleSymbol {
				out.words = append(out.words, replace(r.sym))
			} else if t, ok := l.tokenIndex[r.key()]; ok {
				out.words = append(out.words, terminal(t))
			} else {
				return fmt.Errorf("reserved word %s must be a token", r.key())
			}
		}
		l.reservedWords = append(l.reservedWords, out)
	}
	return nil
}

func (l *lowering) extractFrom(v *variable, first bool) error {
	count := 0
	var err error
	add := func(r *rule, text string, literal bool) *rule {
		key := r.key()
		if i, ok := l.tokenIndex[key]; ok {
			l.tokenUses[i]++
			return ruleOf(terminal(i))
		}
		t := variable{name: text, kind: varAnonymous, rule: r}
		if !literal {
			count++
			t.name, t.kind = fmt.Sprintf("%s_token%d", v.name, count), varAuxiliary
		} else if text == "" && !first && err == nil {
			err = fmt.Errorf("rule %q contains an empty string", v.name)
		}
		i := len(l.tokens)
		l.tokens = append(l.tokens, t)
		l.tokenUses = append(l.tokenUses, 1)
		l.tokenIndex[key] = i
		return ruleOf(terminal(i))
	}
	var walk func(*rule) *rule
	walk = func(r *rule) *rule {
		switch {
		case r.kind == ruleString:
			return add(r, r.text, true)
		case r.kind == rulePattern:
			return add(r, "", false)
		case r.kind == ruleMetadata && r.meta.token:
			inner, plain := r.sub(), r.meta
			plain.token = false
			if plain == (metadata{}) {
				return add(inner, inner.text, inner.kind == ruleString)
			}
			return add(r, inner.text, inner.kind == ruleString)
		}
		return r.mapSubs(walk)
	}
	v.rule = walk(v.rule)
	return err
}

// expandRepeats turns repetitions into auxiliary rules of the form
// R -> R R | content, whose trees can be rebalanced.
func (l *lowering) expandRepeats() {
	base := len(l.variables)
	var aux []variable
	existing := map[string]symbol{}
	tree := func(s symbol, content *rule) *rule {
		return choice(seq(ruleOf(s), ruleOf(s)), content)
	}
	for i := range l.variables {
		v := &l.variables[i]
		count := 0
		var expand func(*rule) *rule
		expand = func(r *rule) *rule {
			if r.kind != ruleRepeat {
				return r.mapSubs(expand)
			}
			content := expand(r.sub())
			key := content.key()
			if s, ok := existing[key]; ok {
				return ruleOf(s)
			}
			count++
			s := nonTerminal(base + len(aux))
			existing[key] = s
			aux = append(aux, variable{fmt.Sprintf("%s_repeat%d", v.name, count), varAuxiliary, tree(s, content)})
			return ruleOf(s)
		}
		// A hidden rule that is a repetition becomes the tree itself, and so
		// can no longer be inlined.
		if v.kind == varHidden && v.rule.kind == ruleRepeat {
			v.rule = tree(nonTerminal(i), expand(v.rule.sub()))
			v.kind = varAuxiliary
			l.inline = slices.DeleteFunc(l.inline, func(s symbol) bool { return s == nonTerminal(i) })
			continue
		}
		v.rule = expand(v.rule)
	}
	l.variables = append(l.variables, aux...)
}

// alternatives distributes choices over sequences.
func alternatives(r *rule) []*rule {
	switch r.kind {
	case ruleSeq:
		result := []*rule{blank}
		for _, e := range r.subs {
			options := alternatives(e)
			next := make([]*rule, 0, len(result)*len(options))
			for _, head := range result {
				for _, tail := range options {
					next = append(next, seq(head, tail))
				}
			}
			result = next
		}
		return result
	case ruleChoice:
		var result []*rule
		for _, e := range r.subs {
			result = append(result, alternatives(e)...)
		}
		return result
	case ruleMetadata, ruleReserved:
		inner := alternatives(r.sub())
		result := make([]*rule, len(inner))
		for i, a := range inner {
			result[i] = r.with([]*rule{a})
		}
		return result
	}
	return []*rule{r}
}

// flattener turns one choice-free rule into a production.
type flattener struct {
	sets      map[string]int
	p         *production
	precs     []precedence
	assocs    []associativity
	reserveds []int
	aliases   []alias
	fields    []string
}

func top[T any](s []T) (v T) {
	if len(s) > 0 {
		v = s[len(s)-1]
	}
	return v
}

func pop[T any](s *[]T) { *s = (*s)[:len(*s)-1] }

func abs(n int) int { return max(n, -n) }

func (f *flattener) apply(r *rule, atEnd bool) (pushed bool, err error) {
	switch r.kind {
	case ruleSeq:
		for i, s := range r.subs {
			p, err := f.apply(s, atEnd && i == len(r.subs)-1)
			if err != nil {
				return false, err
			}
			pushed = pushed || p
		}
		return pushed, nil
	case ruleReserved:
		set, ok := f.sets[r.text]
		if !ok {
			return false, fmt.Errorf("no such reserved word set %q", r.text)
		}
		f.reserveds = append(f.reserveds, set)
		defer pop(&f.reserveds)
		return f.apply(r.sub(), atEnd)
	case ruleSymbol:
		f.p.steps = append(f.p.steps, step{
			sym: r.sym, prec: top(f.precs), assoc: top(f.assocs),
			alias: top(f.aliases), field: top(f.fields), reserved: top(f.reserveds),
		})
		return true, nil
	case ruleMetadata:
		m := &r.meta
		if m.prec.kind != precNone {
			f.precs = append(f.precs, m.prec)
		}
		if m.assoc != assocNone {
			f.assocs = append(f.assocs, m.assoc)
		}
		if m.alias.ok {
			f.aliases = append(f.aliases, m.alias)
		}
		if m.field != "" {
			f.fields = append(f.fields, m.field)
		}
		if abs(m.dynamic) > abs(f.p.dynamic) {
			f.p.dynamic = m.dynamic
		}
		pushed, err = f.apply(r.sub(), atEnd)
		if err != nil {
			return false, err
		}
		// The precedence of a rule applies *between* its steps, so its last
		// step takes the precedence of whatever surrounds it.
		if m.prec.kind != precNone {
			pop(&f.precs)
			if pushed && !atEnd {
				f.p.steps[len(f.p.steps)-1].prec = top(f.precs)
			}
		}
		if m.assoc != assocNone {
			pop(&f.assocs)
			if pushed && !atEnd {
				f.p.steps[len(f.p.steps)-1].assoc = top(f.assocs)
			}
		}
		if m.alias.ok {
			pop(&f.aliases)
		}
		if m.field != "" {
			pop(&f.fields)
		}
		return pushed, nil
	}
	return false, nil
}

func (l *lowering) flatten(space tokenSpace) (*syntaxGrammar, error) {
	g := &syntaxGrammar{
		extras: l.extraSymbols, conflicts: l.conflicts, externals: l.externalTokens,
		supertypes: l.supertypes, inline: l.inline, word: l.word, orderings: l.orderings,
	}
	f := &flattener{sets: map[string]int{}}
	for i, set := range l.reservedWords {
		f.sets[set.name] = i
		words := space.empty()
		for _, s := range set.words {
			words.add(space.bit(s))
		}
		g.reserved = append(g.reserved, words)
	}
	if len(g.reserved) == 0 {
		g.reserved = append(g.reserved, space.empty())
	}
	used := map[symbol]bool{}
	for _, v := range l.variables {
		sv := syntaxVariable{name: v.name, kind: v.kind}
		for _, r := range alternatives(v.rule) {
			f.p = &production{}
			if _, err := f.apply(r, true); err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(sv.productions, f.p.equal) {
				sv.productions = append(sv.productions, f.p)
			}
			for _, s := range f.p.steps {
				used[s.sym] = true
			}
		}
		g.variables = append(g.variables, sv)
	}
	for i, v := range g.variables {
		s := nonTerminal(i)
		for _, p := range v.productions {
			if used[s] && len(p.steps) == 0 {
				return nil, fmt.Errorf("rule %q matches the empty string", v.name)
			}
			if slices.Contains(g.inline, s) && slices.ContainsFunc(p.steps, func(st step) bool { return st.sym == s }) {
				return nil, fmt.Errorf("rule %q cannot be inlined because it refers to itself", v.name)
			}
		}
	}
	return g, nil
}

// extractDefaultAliases finds symbols that never appear without an alias and
// makes their most common alias a property of the symbol, so that productions
// need not carry it and error nodes show the public name.
func (g *syntaxGrammar) extractDefaultAliases(tokenCount int) {
	type usage struct {
		alias alias
		n     int
	}
	uses := map[symbol][]usage{}
	plain := map[symbol]bool{}
	for _, v := range g.variables {
		for _, p := range v.productions {
			for _, s := range p.steps {
				if slices.Contains(g.inline, s.sym) {
					continue
				}
				if !s.alias.ok {
					plain[s.sym] = true
					continue
				}
				i := slices.IndexFunc(uses[s.sym], func(u usage) bool { return u.alias == s.alias })
				if i < 0 {
					uses[s.sym] = append(uses[s.sym], usage{s.alias, 1})
				} else {
					uses[s.sym][i].n++
				}
			}
		}
	}
	for _, s := range g.extras {
		plain[s] = true
	}
	g.aliases = map[symbol]alias{}
	for s, list := range uses {
		if plain[s] {
			continue
		}
		best := list[0]
		for _, u := range list[1:] {
			if u.n > best.n {
				best = u
			}
		}
		g.aliases[s] = best.alias
	}

	type position struct{ p, s int }
	for _, v := range g.variables {
		var clear []position
		for i, p := range v.productions {
			for j, s := range p.steps {
				if !s.alias.ok || g.aliases[s.sym] != s.alias {
					continue
				}
				// Keep the alias if a sibling production needs the same alias
				// at the same position: they may share a parse state.
				needed := false
				for k, q := range v.productions {
					if k != i && len(q.steps) > j && q.steps[j].alias == s.alias && g.aliases[q.steps[j].sym] != s.alias {
						needed = true
						break
					}
				}
				if !needed {
					clear = append(clear, position{i, j})
				}
			}
		}
		for _, c := range clear {
			v.productions[c.p].steps[c.s].alias = alias{}
		}
	}
}

// buildInlines precomputes, for every production step whose symbol is an
// inlined rule, the productions that replace it.
func (g *syntaxGrammar) buildInlines() error {
	g.inlined = map[inlineKey][]*production{}
	inline := map[symbol]bool{}
	for _, s := range g.inline {
		switch {
		case !s.isNonTerminal():
			return errors.New("tokens cannot be inlined")
		case s.index() == 0:
			return errors.New("the first rule cannot be inlined")
		}
		inline[s] = true
	}
	expand := func(p *production, at int) []*production {
		pending := []*production{p}
		for i := 0; i < len(pending); {
			q := pending[i]
			if at >= len(q.steps) || !inline[q.steps[at].sym] {
				i++
				continue
			}
			removed := q.steps[at]
			var with []*production
			for _, body := range g.variables[removed.sym.index()].productions {
				inserted := slices.Clone(body.steps)
				for k := range inserted {
					if removed.alias.ok {
						inserted[k].alias = removed.alias
					}
					if removed.field != "" {
						inserted[k].field = removed.field
					}
				}
				if n := len(inserted); n > 0 {
					if inserted[n-1].prec.kind == precNone {
						inserted[n-1].prec = removed.prec
					}
					if inserted[n-1].assoc == assocNone {
						inserted[n-1].assoc = removed.assoc
					}
				}
				r := &production{dynamic: q.dynamic}
				r.steps = slices.Concat(q.steps[:at], inserted, q.steps[at+1:])
				if abs(body.dynamic) > abs(r.dynamic) {
					r.dynamic = body.dynamic
				}
				with = append(with, r)
			}
			pending = slices.Replace(pending, i, i+1, with...)
		}
		for i, q := range pending {
			if k := slices.IndexFunc(g.inlinedAll, q.equal); k >= 0 {
				pending[i] = g.inlinedAll[k]
			} else {
				g.inlinedAll = append(g.inlinedAll, q)
			}
		}
		return pending
	}
	type at struct {
		p *production
		i int
	}
	for _, v := range g.variables {
		for _, p := range v.productions {
			stack := []at{{p, 0}}
			for len(stack) > 0 {
				a := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				for ; a.i < len(a.p.steps); a.i++ {
					if !inline[a.p.steps[a.i].sym] {
						continue
					}
					key := inlineKey{a.p, a.i}
					// The same production can be reached along several paths.
					if _, seen := g.inlined[key]; !seen {
						g.inlined[key] = expand(a.p, a.i)
						for _, q := range g.inlined[key] {
							stack = append(stack, at{q, a.i})
						}
					}
					break
				}
			}
		}
	}
	return nil
}
