package gen

import (
	"cmp"
	"encoding/binary"
	"slices"
)

// item is a production with a position in it, plus one flag. Items are
// small integers: the item one step further is always the next even number.
//
// The flag says that an already matched child was hidden and has fields. The
// parent inherits those fields, so such items stay apart even when nothing
// else distinguishes them.
type item int32

const inheritsFields item = 1

func (i item) next() item { return i + 2 }

type itemInfo struct {
	production *production
	variable   int32 // -1 for the augmented start production
	step       int32
	sym        symbol // next symbol, or noSymbol at the end
	rank       int32  // position in item order; equal ranks merge
	identity   [2]int32
}

// prec and assoc are those of the last matched step.
func (i *itemInfo) prec() precedence {
	if i.step == 0 {
		return precedence{}
	}
	return i.production.steps[i.step-1].prec
}

func (i *itemInfo) assoc() associativity {
	if i.step == 0 {
		return assocNone
	}
	return i.production.steps[i.step-1].assoc
}

type itemKey struct {
	variable int32
	p        *production
}

// itemTable holds every item that can occur, ranked in advance so that item
// sets can be merged and compared without looking at productions again.
type itemTable struct {
	infos []itemInfo
	first map[itemKey]item
	ranks int
	start item
}

func (t *itemTable) info(i item) *itemInfo { return &t.infos[i>>1] }
func (t *itemTable) identity(i item) int32 { return t.infos[i>>1].identity[i&1] }

func newItemTable(g *syntaxGrammar) *itemTable {
	t := &itemTable{first: map[itemKey]item{}}
	var add func(v int32, p *production)
	add = func(v int32, p *production) {
		key := itemKey{v, p}
		if _, ok := t.first[key]; ok {
			return
		}
		t.first[key] = item(len(t.infos) << 1)
		for s := 0; s <= len(p.steps); s++ {
			info := itemInfo{production: p, variable: v, step: int32(s), sym: noSymbol}
			if s < len(p.steps) {
				info.sym = p.steps[s].sym
			}
			t.infos = append(t.infos, info)
		}
		for s := range p.steps {
			for _, q := range g.inlined[inlineKey{p, s}] {
				add(v, q)
			}
		}
	}
	startProduction := &production{steps: []step{{sym: nonTerminal(0), reserved: noReservedWords}}}
	add(-1, startProduction)
	t.start = t.first[itemKey{-1, startProduction}]
	for i, v := range g.variables {
		for _, p := range v.productions {
			add(int32(i), p)
		}
	}

	order := make([]int32, len(t.infos))
	for i := range order {
		order[i] = int32(i)
	}
	compare := func(x, y int32) int {
		a, b := &t.infos[x], &t.infos[y]
		// The start item sorts last: unsigned -1.
		if d := cmp.Or(cmp.Compare(a.step, b.step), cmp.Compare(uint32(a.variable), uint32(b.variable)),
			cmp.Compare(a.production.dynamic, b.production.dynamic),
			cmp.Compare(len(a.production.steps), len(b.production.steps)),
			a.prec().compare(b.prec()), cmp.Compare(a.assoc(), b.assoc())); d != 0 {
			return d
		}
		for i := range a.production.steps {
			s, o := &a.production.steps[i], &b.production.steps[i]
			var d int
			if i < int(a.step) {
				// Matched children matter only through their aliases and fields.
				d = cmp.Or(s.alias.compare(o.alias), cmp.Compare(s.field, o.field))
			} else {
				d = s.compare(o)
			}
			if d != 0 {
				return d
			}
		}
		return 0
	}
	slices.SortStableFunc(order, compare)
	for i, id := range order {
		if i > 0 && compare(order[i-1], id) != 0 {
			t.ranks++
		}
		t.infos[id].rank = int32(t.ranks)
	}
	t.ranks++

	// Identity refines rank by the flag and, with the flag set, by the
	// symbols already matched.
	ids := map[string]int32{}
	intern := func(b []byte) int32 {
		id, ok := ids[string(b)]
		if !ok {
			id = int32(len(ids))
			ids[string(b)] = id
		}
		return id
	}
	var key []byte
	for i := range t.infos {
		info := &t.infos[i]
		key = binary.AppendVarint(append(key[:0], 0), int64(info.rank))
		info.identity[0] = intern(key)
		key[0] = 1
		for _, s := range info.production.steps[:info.step] {
			key = binary.AppendVarint(key, int64(s.sym))
		}
		info.identity[1] = intern(key)
	}
	return t
}

// entry is an item with the tokens that may follow it.
type entry struct {
	item     item
	reserved int32 // reserved word set in effect after the item
	look     tokenSet
}

// addition is an item implied by a non-terminal about to be parsed.
type addition struct {
	item       item
	reserved   int32
	propagates bool // the item can end the non-terminal
	look       tokenSet
}

type itemSetBuilder struct {
	g         *syntaxGrammar
	space     tokenSpace
	items     *itemTable
	word      int // token bit of the word token, or -1
	first     map[symbol]tokenSet
	last      map[symbol]tokenSet
	reserved  map[symbol]int32 // reserved word set of the first set
	additions [][]addition

	// Scratch space for closure, reused between calls.
	slot    []int32 // rank -> index into entries, or -1
	entries []entry
	arena   []uint64
	used    int
}

func newItemSetBuilder(g *syntaxGrammar, space tokenSpace) *itemSetBuilder {
	b := &itemSetBuilder{
		g: g, space: space, items: newItemTable(g), word: -1,
		first: map[symbol]tokenSet{}, last: map[symbol]tokenSet{}, reserved: map[symbol]int32{},
	}
	if g.word != noSymbol {
		b.word = space.bit(g.word)
	}
	b.slot = make([]int32, b.items.ranks)
	for i := range b.slot {
		b.slot[i] = -1
	}
	for bit := range space.terminals + space.externals {
		s := space.symbol(bit)
		b.first[s], b.last[s] = space.of(s), space.of(s)
	}
	edge := func(v int, reserved *int32, pick func([]step) *step) tokenSet {
		set := space.empty()
		seen := map[int]bool{}
		stack := []int{v}
		for len(stack) > 0 {
			n := top(stack)
			pop(&stack)
			for _, p := range g.variables[n].productions {
				if len(p.steps) == 0 {
					continue
				}
				s := pick(p.steps)
				if !s.sym.isNonTerminal() {
					set.add(space.bit(s.sym))
				} else if !seen[s.sym.index()] {
					seen[s.sym.index()] = true
					stack = append(stack, s.sym.index())
				}
				*reserved = max(*reserved, int32(s.reserved))
			}
		}
		return set
	}
	for i := range g.variables {
		s := nonTerminal(i)
		var r, ignored int32
		b.first[s] = edge(i, &r, func(s []step) *step { return &s[0] })
		b.last[s] = edge(i, &ignored, func(s []step) *step { return &s[len(s)-1] })
		b.reserved[s] = r
	}
	b.additions = make([][]addition, len(g.variables))
	for i := range g.variables {
		b.additions[i] = b.additionsFor(i)
	}
	return b
}

// additionsFor precomputes what parsing non-terminal v can start with: the
// expansion depends only on v and on what follows it.
func (b *itemSetBuilder) additionsFor(v int) []addition {
	type follow struct {
		look       tokenSet
		reserved   int32
		propagates bool
	}
	type work struct {
		v          int
		look       tokenSet
		reserved   int32
		propagates bool
	}
	follows := map[int]*follow{}
	var order []int
	stack := []work{{v, b.space.empty(), 0, true}}
	for len(stack) > 0 {
		w := top(stack)
		pop(&stack)
		f := follows[w.v]
		if f == nil {
			f = &follow{look: b.space.empty()}
			follows[w.v] = f
			order = append(order, w.v)
		}
		changed := f.look.union(w.look)
		if w.reserved > f.reserved {
			f.reserved = w.reserved
			changed = true
		}
		if w.propagates && !f.propagates {
			f.propagates = true
			changed = true
		}
		if !changed {
			continue
		}
		for _, p := range b.g.variables[w.v].productions {
			if len(p.steps) == 0 || !p.steps[0].sym.isNonTerminal() {
				continue
			}
			n := p.steps[0].sym.index()
			if len(p.steps) > 1 {
				s := p.steps[1].sym
				stack = append(stack, work{n, b.first[s], b.reserved[s], false})
			} else {
				stack = append(stack, work{n, w.look, w.reserved, w.propagates})
			}
		}
	}
	var out []addition
	for _, n := range order {
		if slices.Contains(b.g.inline, nonTerminal(n)) {
			continue
		}
		f := follows[n]
		for _, p := range b.g.variables[n].productions {
			ps := []*production{p}
			if in, ok := b.g.inlined[inlineKey{p, 0}]; ok {
				ps = in
			}
			for _, q := range ps {
				out = append(out, addition{b.items.first[itemKey{int32(n), q}], f.reserved, f.propagates, f.look})
			}
		}
	}
	return out
}

// insert finds or creates the entry ranked like i in the closure being built.
func (b *itemSetBuilder) insert(i item) *entry {
	rank := b.items.info(i).rank
	if at := b.slot[rank]; at >= 0 {
		return &b.entries[at]
	}
	b.slot[rank] = int32(len(b.entries))
	w := b.space.words
	if len(b.arena) < b.used+w {
		// Sets already handed out keep the old block alive.
		b.arena, b.used = make([]uint64, max(256*w, 2*len(b.arena))), 0
	}
	b.entries = append(b.entries, entry{item: i, look: tokenSet(b.arena[b.used : b.used+w : b.used+w])})
	b.used += w
	return &b.entries[len(b.entries)-1]
}

func (b *itemSetBuilder) add(e entry) {
	info := b.items.info(e.item)
	if info.sym != noSymbol && info.sym.isNonTerminal() {
		following, reserved := e.look, e.reserved
		if n := int(info.step) + 1; n < len(info.production.steps) {
			s := info.production.steps[n].sym
			following, reserved = b.first[s], b.reserved[s]
		}
		adds := b.additions[info.sym.index()]
		for i := range adds {
			a := &adds[i]
			t := b.insert(a.item)
			t.look.union(a.look)
			if b.word >= 0 && a.look.has(b.word) {
				t.reserved = max(t.reserved, a.reserved)
			}
			if a.propagates {
				t.look.union(following)
				if b.word >= 0 && following.has(b.word) {
					t.reserved = max(t.reserved, reserved)
				}
			}
		}
	}
	t := b.insert(e.item)
	t.look.union(e.look)
	t.reserved = max(t.reserved, e.reserved)
}

// closure expands a kernel item set. The result is ordered by rank and is
// valid until the next call.
func (b *itemSetBuilder) closure(kernel []entry) []entry {
	b.entries = b.entries[:0]
	clear(b.arena[:b.used])
	b.used = 0
	for _, e := range kernel {
		info := b.items.info(e.item)
		ps, ok := b.g.inlined[inlineKey{info.production, int(info.step)}]
		if !ok {
			b.add(e)
			continue
		}
		for _, p := range ps {
			i := b.items.first[itemKey{info.variable, p}] + item(info.step)<<1
			b.add(entry{i | e.item&inheritsFields, e.reserved, e.look})
		}
	}
	for i := range b.entries {
		b.slot[b.items.info(b.entries[i].item).rank] = -1
	}
	slices.SortFunc(b.entries, func(x, y entry) int {
		return cmp.Compare(b.items.info(x.item).rank, b.items.info(y.item).rank)
	})
	return b.entries
}
