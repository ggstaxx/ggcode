package gen

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type actionKind uint8

const (
	actAccept actionKind = iota
	actShift
	actShiftExtra
	actRecover
	actReduce
)

type action struct {
	kind       actionKind
	repetition bool   // actShift: only valid when a repeat is being rebuilt
	state      int32  // actShift
	sym        symbol // actReduce
	count      int32  // actReduce
	dynamic    int32  // actReduce
	production int32  // actReduce: index into parseTable.infos
}

type termEntry struct {
	sym      symbol
	reusable bool // the token would lex the same in any state
	actions  []action
}

// gotoExtra marks a non-terminal extra: it leaves the state unchanged.
const gotoExtra = -1

type gotoEntry struct {
	sym   symbol
	state int32
}

// parseState holds its entries in symbol order.
type parseState struct {
	terms    []termEntry
	gotos    []gotoEntry
	tokens   tokenSet // the symbols of terms
	reserved tokenSet
	core     int32
	lex      int
	extLex   int
}

func (s *parseState) term(sym symbol) *termEntry {
	i, ok := slices.BinarySearchFunc(s.terms, sym, func(e termEntry, t symbol) int { return cmp.Compare(e.sym, t) })
	if !ok {
		return nil
	}
	return &s.terms[i]
}

func (s *parseState) target(sym symbol) (int32, bool) {
	i, ok := slices.BinarySearchFunc(s.gotos, sym, func(e gotoEntry, t symbol) int { return cmp.Compare(e.sym, t) })
	if !ok {
		return 0, false
	}
	return s.gotos[i].state, true
}

// references rewrites every state number the state refers to.
func (s *parseState) references(f func(int32) int32) {
	for i := range s.terms {
		for j := range s.terms[i].actions {
			if a := &s.terms[i].actions[j]; a.kind == actShift {
				a.state = f(a.state)
			}
		}
	}
	for i := range s.gotos {
		if g := &s.gotos[i]; g.state != gotoExtra {
			g.state = f(g.state)
		}
	}
}

type fieldLocation struct {
	index     int
	inherited bool
}

// productionInfo is what a reduction must know about its children besides
// their number. Info 0 is empty.
type productionInfo struct {
	aliases []alias
	fields  map[string][]fieldLocation
}

type parseTable struct {
	states    []parseState
	infos     []productionInfo
	maxChild  int // longest production
	symbols   []symbol
	extStates []tokenSet // sets of valid external tokens; 0 is empty
}

type auxiliaryUse struct {
	previous *auxiliaryUse
	sym      symbol
	parents  []symbol
}

// kernel is a parse state before expansion. Lookahead sets are interned, so
// equal kernels have equal encodings.
type kernel struct {
	entries []entry
	aux     *auxiliaryUse // where repeats were used on the way here
	from    int32         // the state and symbol that first led here
	via     symbol
}

type reduceInfo struct {
	prec              precedence
	symbols           []symbol
	left, right, none bool
	conflict          bool
}

type tableBuilder struct {
	g      *syntaxGrammar
	lex    *lexicalGrammar
	space  tokenSpace
	sets   *itemSetBuilder
	fields [][]string // inherited field names by non-terminal

	kernels   []kernel
	stateIDs  map[string]int32
	coreIDs   map[string]int32
	looks     map[string]int32
	lookSets  []tokenSet
	infoIDs   map[string]int32
	infoOf    map[*production]int32
	extraFrom []gotoEntry // first token of a non-terminal extra -> state
	table     *parseTable
	key       []byte
}

func buildParseTable(g *syntaxGrammar, lex *lexicalGrammar, space tokenSpace, sets *itemSetBuilder) (*parseTable, error) {
	b := &tableBuilder{
		g: g, lex: lex, space: space, sets: sets, fields: g.fieldNames(lex),
		stateIDs: map[string]int32{}, coreIDs: map[string]int32{}, looks: map[string]int32{},
		infoIDs: map[string]int32{}, infoOf: map[*production]int32{},
		table: &parseTable{maxChild: 1},
	}
	b.internInfo(productionInfo{})
	b.addState(nil, nil, 0, noSymbol) // state 0 is for error recovery
	b.addState([]entry{{item: sets.items.start, look: space.of(symEnd)}}, nil, 0, noSymbol)

	// Extra rules start their own states, entered on their first token.
	extra := map[symbol][]entry{}
	for _, s := range g.extras {
		if !s.isNonTerminal() {
			continue
		}
		for _, p := range g.variables[s.index()].productions {
			first := p.steps[0].sym
			if first.isNonTerminal() {
				return nil, fmt.Errorf("extra rule %q starts with a non-terminal", g.variables[s.index()].name)
			}
			i := sets.items.first[itemKey{int32(s.index()), p}].next()
			extra[first] = append(extra[first], entry{item: i, look: space.of(symEndOfExtra)})
		}
	}
	for _, first := range slices.Sorted(maps.Keys(extra)) {
		id := b.addState(b.mergeEntries(extra[first]), nil, 0, noSymbol)
		b.extraFrom = append(b.extraFrom, gotoEntry{first, id})
	}
	for id := 0; id < len(b.kernels); id++ {
		if err := b.fill(int32(id)); err != nil {
			return nil, err
		}
	}
	return b.table, nil
}

// mergeEntries sorts entries by rank and joins those of equal rank.
func (b *tableBuilder) mergeEntries(es []entry) []entry {
	rank := func(e entry) int32 { return b.sets.items.info(e.item).rank }
	slices.SortStableFunc(es, func(x, y entry) int { return cmp.Compare(rank(x), rank(y)) })
	var out []entry
	owned := false
	for _, e := range es {
		n := len(out)
		if n == 0 || rank(out[n-1]) != rank(e) {
			out = append(out, e)
			owned = false
			continue
		}
		if !owned {
			out[n-1].look = slices.Clone(out[n-1].look)
			owned = true
		}
		out[n-1].look.union(e.look)
		out[n-1].reserved = max(out[n-1].reserved, e.reserved)
	}
	return out
}

// addState returns the state for a kernel, creating it when new.
func (b *tableBuilder) addState(es []entry, aux *auxiliaryUse, from int32, via symbol) int32 {
	key := b.key[:0]
	for i := range es {
		look := es[i].look.appendKey(nil)
		id, ok := b.looks[string(look)]
		if !ok {
			id = int32(len(b.lookSets))
			b.looks[string(look)] = id
			b.lookSets = append(b.lookSets, slices.Clone(es[i].look))
		}
		es[i].look = b.lookSets[id]
		key = binary.LittleEndian.AppendUint32(key, uint32(b.sets.items.identity(es[i].item)))
		key = binary.LittleEndian.AppendUint32(key, uint32(id))
		key = binary.LittleEndian.AppendUint32(key, uint32(es[i].reserved))
	}
	b.key = key
	if id, ok := b.stateIDs[string(key)]; ok {
		return id
	}
	id := int32(len(b.kernels))
	b.stateIDs[string(key)] = id
	b.kernels = append(b.kernels, kernel{slices.Clone(es), aux, from, via})

	core := key[:0]
	for _, e := range es {
		core = binary.LittleEndian.AppendUint32(core, uint32(b.sets.items.identity(e.item)))
	}
	coreID, ok := b.coreIDs[string(core)]
	if !ok {
		coreID = int32(len(b.coreIDs))
		b.coreIDs[string(core)] = coreID
	}
	b.table.states = append(b.table.states, parseState{core: coreID, reserved: b.space.empty()})
	return id
}

type successor struct {
	sym   symbol
	entry entry
}

// fill computes the actions of a state from its closed item set.
func (b *tableBuilder) fill(id int32) error {
	k := b.kernels[id]
	items := b.sets.items
	closed := b.sets.closure(k.entries)

	var succ []successor
	var terms []termEntry
	var reductions []reduceInfo
	slot := map[symbol]int{}
	at := func(s symbol) int {
		i, ok := slot[s]
		if !ok {
			i = len(terms)
			slot[s] = i
			terms = append(terms, termEntry{sym: s, reusable: true})
			reductions = append(reductions, reduceInfo{})
		}
		return i
	}

	aux := k.aux
	seenAux := map[symbol]bool{}
	for _, e := range closed {
		info := items.info(e.item)
		if info.sym != noSymbol {
			next := e.item.next()
			if info.sym.isNonTerminal() {
				v := &b.g.variables[info.sym.index()]
				if v.kind == varAuxiliary && !seenAux[info.sym] {
					seenAux[info.sym] = true
					aux = &auxiliaryUse{aux, info.sym, b.visibleParents(closed, info.sym)}
				}
				if v.hidden() && len(b.fields[info.sym.index()]) > 0 {
					next |= inheritsFields
				}
			}
			succ = append(succ, successor{info.sym, entry{next, e.reserved, e.look}})
			continue
		}

		// A finished item reduces on each of its lookaheads. Conflicts between
		// reductions are settled by precedence right away.
		act := action{kind: actAccept}
		sym := nonTerminal(0)
		if info.variable >= 0 {
			sym = nonTerminal(int(info.variable))
			act = action{
				kind: actReduce, sym: sym, count: info.step,
				dynamic: int32(info.production.dynamic), production: b.productionInfo(info.production),
			}
		}
		prec, assoc := info.prec(), info.assoc()
		e.look.each(func(bit int) {
			i := at(b.space.symbol(bit))
			t, r := &terms[i], &reductions[i]
			if len(t.actions) == 0 {
				t.actions = append(t.actions, act)
			} else {
				switch d := b.g.comparePrecedence(prec, []symbol{sym}, r.prec, r.symbols); {
				case d > 0:
					t.actions = append(t.actions[:0], act)
					*r = reduceInfo{}
				case d == 0:
					t.actions = append(t.actions, act)
					r.conflict = true
				default:
					return
				}
			}
			r.prec = prec
			if !slices.Contains(r.symbols, sym) {
				r.symbols = append(r.symbols, sym)
			}
			switch assoc {
			case assocLeft:
				r.left = true
			case assocRight:
				r.right = true
			default:
				r.none = true
			}
		})
	}

	slices.SortStableFunc(succ, func(x, y successor) int { return cmp.Compare(x.sym, y.sym) })
	var gotos []gotoEntry
	var group []entry
	for i := 0; i < len(succ); {
		sym := succ[i].sym
		group = group[:0]
		for ; i < len(succ) && succ[i].sym == sym; i++ {
			group = append(group, succ[i].entry)
		}
		next := b.addState(b.mergeEntries(group), aux, id, sym)
		if sym.isNonTerminal() {
			gotos = append(gotos, gotoEntry{sym, next})
			continue
		}
		j := at(sym)
		if len(terms[j].actions) > 0 {
			reductions[j].conflict = true
		}
		terms[j].actions = append(terms[j].actions, action{kind: actShift, state: next})
	}
	for i := range terms {
		if reductions[i].conflict {
			if err := b.resolve(id, closed, aux, &terms[i], &reductions[i]); err != nil {
				return err
			}
		}
	}

	state := &b.table.states[id]
	if i, ok := slot[symEndOfExtra]; ok {
		if len(terms) > 1 {
			return fmt.Errorf("extra rules must have unambiguous endings: %s", b.describe(id, terms[i].sym))
		}
	} else {
		for _, x := range b.extraFrom {
			if _, ok := slot[x.sym]; !ok {
				terms[at(x.sym)].actions = []action{{kind: actShift, state: x.state}}
			}
		}
		for _, s := range b.g.extras {
			if s.isNonTerminal() {
				gotos = slices.DeleteFunc(gotos, func(g gotoEntry) bool { return g.sym == s })
				gotos = append(gotos, gotoEntry{s, gotoExtra})
			} else if _, ok := slot[s]; !ok {
				terms[at(s)].actions = []action{{kind: actShiftExtra}}
			}
		}
	}
	slices.SortFunc(terms, func(x, y termEntry) int { return cmp.Compare(x.sym, y.sym) })
	slices.SortFunc(gotos, func(x, y gotoEntry) int { return cmp.Compare(x.sym, y.sym) })
	state.terms, state.gotos = terms, gotos

	if b.g.word != noSymbol {
		set := -1
		for _, e := range closed {
			info := items.info(e.item)
			if info.sym == b.g.word {
				set = max(set, info.production.steps[info.step].reserved)
			} else if info.sym == noSymbol && e.look.has(b.sets.word) {
				set = max(set, int(e.reserved))
			}
		}
		if set >= 0 {
			copy(state.reserved, b.g.reserved[set])
		}
	}
	return nil
}

// visibleParents lists the rules that use sym in this state, for reporting a
// conflict inside a repeat in terms of rules the grammar author wrote.
func (b *tableBuilder) visibleParents(closed []entry, sym symbol) []symbol {
	var out []symbol
	for _, e := range closed {
		info := b.sets.items.info(e.item)
		if info.sym == sym && info.variable >= 0 && b.g.variables[info.variable].kind != varAuxiliary {
			out = append(out, nonTerminal(int(info.variable)))
		}
	}
	return out
}

// resolve settles a conflict between a shift and reductions, or between
// reductions of equal precedence: by precedence, then associativity, then
// the grammar's list of expected conflicts.
func (b *tableBuilder) resolve(id int32, closed []entry, aux *auxiliaryUse, t *termEntry, r *reduceInfo) error {
	bit := b.space.bit(t.sym)
	var shifts, reduces []*itemInfo
	for _, e := range closed {
		info := b.sets.items.info(e.item)
		switch {
		case info.variable < 0:
		case info.sym == noSymbol:
			if e.look.has(bit) {
				reduces = append(reduces, info)
			}
		case info.step > 0 && b.sets.first[info.sym].has(bit):
			shifts = append(shifts, info)
		}
	}

	last := len(t.actions) - 1
	if t.actions[last].kind == actShift {
		// A repeat rule R -> R R is ambiguous by design. Keep both actions and
		// mark the shift, which is only wanted when reusing subtrees.
		involved := slices.Concat(shifts, reduces)
		v := involved[0].variable
		if b.g.variables[v].kind == varAuxiliary &&
			!slices.ContainsFunc(involved, func(i *itemInfo) bool { return i.variable != v }) {
			t.actions[last].repetition = true
			return nil
		}

		var less, more bool
		for _, s := range shifts {
			switch d := b.g.comparePrecedence(s.prec(), []symbol{nonTerminal(int(s.variable))}, r.prec, r.symbols); {
			case d > 0:
				more = true
			case d < 0:
				less = true
			}
		}
		onlyLeft := r.left && !r.none && !r.right
		onlyRight := r.right && !r.none && !r.left
		keepShift, keepReduce := false, false
		switch {
		case more && !less:
			keepShift = true
		case less && !more:
			keepReduce = true
		case !less && !more:
			keepShift, keepReduce = onlyRight, onlyLeft
		}
		if keepShift {
			t.actions = t.actions[last:]
		} else if keepReduce {
			t.actions = t.actions[:last]
			shifts = nil
		}
	}
	if len(t.actions) == 1 {
		return nil
	}

	var conflict []symbol
	for _, i := range slices.Concat(shifts, reduces) {
		s := nonTerminal(int(i.variable))
		if b.g.variables[i.variable].kind != varAuxiliary {
			conflict = append(conflict, s)
			continue
		}
		for u := aux; u != nil; u = u.previous {
			if u.sym == s {
				conflict = append(conflict, u.parents...)
				break
			}
		}
	}
	slices.Sort(conflict)
	conflict = slices.Compact(conflict)
	for _, c := range b.g.conflicts {
		if slices.Equal(c, conflict) {
			return nil
		}
	}
	names := make([]string, len(conflict))
	for i, s := range conflict {
		names[i] = b.name(s)
	}
	return fmt.Errorf("unresolved conflict at %s between rules %s", b.describe(id, t.sym), strings.Join(names, ", "))
}

func (b *tableBuilder) name(s symbol) string { return symbolName(b.g, b.lex, s) }

func symbolName(g *syntaxGrammar, lex *lexicalGrammar, s symbol) string {
	switch s.kind() {
	case kindTerminal:
		return lex.variables[s.index()].name
	case kindNonTerminal:
		return g.variables[s.index()].name
	case kindExternal:
		return g.externals[s.index()].name
	}
	return "end"
}

// describe gives an example of the input leading to a state.
func (b *tableBuilder) describe(id int32, look symbol) string {
	var path []string
	for k := b.kernels[id]; k.via != noSymbol; k = b.kernels[k.from] {
		path = append(path, b.name(k.via))
	}
	slices.Reverse(path)
	return fmt.Sprintf("%q • %q", strings.Join(path, " "), b.name(look))
}

// comparePrecedence orders two groups of rules: integers numerically, names
// and rules by the grammar's precedence lists.
func (g *syntaxGrammar) comparePrecedence(a precedence, as []symbol, b precedence, bs []symbol) int {
	number := func(p precedence) (int, bool) { return p.value, p.kind != precName }
	if x, ok := number(a); ok {
		if y, ok := number(b); ok && (x != 0 || y != 0) {
			return cmp.Compare(x, y)
		}
	}
	matches := func(e precedenceEntry, p precedence, syms []symbol) bool {
		if !e.symbol {
			return p.kind == precName && p.name == e.name
		}
		return slices.ContainsFunc(syms, func(s symbol) bool { return g.variables[s.index()].name == e.name })
	}
	for _, list := range g.orderings {
		sawA, sawB := false, false
		for _, e := range list {
			if matches(e, a, as) {
				sawA = true
				if sawB {
					return -1
				}
			} else if matches(e, b, bs) {
				sawB = true
				if sawA {
					return 1
				}
			}
		}
	}
	return 0
}

func (b *tableBuilder) productionInfo(p *production) int32 {
	if id, ok := b.infoOf[p]; ok {
		return id
	}
	var info productionInfo
	add := func(name string, at fieldLocation) {
		if info.fields == nil {
			info.fields = map[string][]fieldLocation{}
		}
		info.fields[name] = append(info.fields[name], at)
	}
	for i, s := range p.steps {
		info.aliases = append(info.aliases, s.alias)
		if s.field != "" {
			add(s.field, fieldLocation{i, false})
		}
		if s.sym.isNonTerminal() && !b.g.variables[s.sym.index()].kind.visible() {
			for _, name := range b.fields[s.sym.index()] {
				add(name, fieldLocation{i, true})
			}
		}
	}
	for len(info.aliases) > 0 && !top(info.aliases).ok {
		pop(&info.aliases)
	}
	b.table.maxChild = max(b.table.maxChild, len(p.steps))
	id := b.internInfo(info)
	b.infoOf[p] = id
	return id
}

func (b *tableBuilder) internInfo(info productionInfo) int32 {
	var key strings.Builder
	fmt.Fprintf(&key, "%d%+q", len(info.aliases), slices.Sorted(maps.Keys(info.fields)))
	for _, a := range info.aliases {
		fmt.Fprintf(&key, "%t%t%q", a.ok, a.named, a.value)
	}
	for _, name := range slices.Sorted(maps.Keys(info.fields)) {
		fmt.Fprint(&key, info.fields[name])
	}
	id, ok := b.infoIDs[key.String()]
	if !ok {
		id = int32(len(b.table.infos))
		b.infoIDs[key.String()] = id
		b.table.infos = append(b.table.infos, info)
	}
	return id
}

// fieldNames computes which fields a node of each rule can have, including
// those that come up through hidden children.
func (g *syntaxGrammar) fieldNames(lex *lexicalGrammar) [][]string {
	// A field only counts if something visible can fill it.
	kindOf := func(s *step) variableKind {
		a := s.alias
		if !a.ok {
			a = g.aliases[s.sym]
		}
		switch {
		case a.ok:
			return a.kind()
		case slices.Contains(g.supertypes, s.sym):
			return varNamed
		case slices.Contains(g.inline, s.sym):
			return varHidden
		}
		switch s.sym.kind() {
		case kindNonTerminal:
			return g.variables[s.sym.index()].kind
		case kindTerminal:
			return lex.variables[s.sym.index()].kind
		}
		return g.externals[s.sym.index()].kind
	}
	n := len(g.variables)
	visibleChild := make([]bool, n)      // some visible child at any depth
	fields := make([]map[string]bool, n) // field -> has a visible value
	for i := range fields {
		fields[i] = map[string]bool{}
	}
	for changed := true; changed; {
		changed = false
		for i, v := range g.variables {
			set := func(name string, visible bool) {
				if visible && !fields[i][name] {
					fields[i][name] = true
					changed = true
				}
			}
			for _, p := range v.productions {
				for j := range p.steps {
					s := &p.steps[j]
					visible := kindOf(s) >= varAnonymous
					through := !visible && s.sym.isNonTerminal() && !slices.Contains(g.supertypes, s.sym)
					filled := visible || through && visibleChild[s.sym.index()]
					if filled && !visibleChild[i] {
						visibleChild[i] = true
						changed = true
					}
					if s.field != "" {
						set(s.field, filled)
					}
					if through {
						for name, vis := range fields[s.sym.index()] {
							set(name, vis)
						}
					}
				}
			}
		}
	}
	out := make([][]string, n)
	for i, f := range fields {
		out[i] = slices.Sorted(maps.Keys(f))
	}
	return out
}
