package lr

import (
	"errors"
	"math"
	"slices"
)

const (
	maxVersions      = 6
	maxVersionsExtra = 4 // more, but only while reducing
	maxCostGap       = 18 * costSkippedTree
	maxSummaryDepth  = 16
	opsPerCheck      = 1 << 10
)

// ErrTooLong is returned for sources of 2 GiB and more.
var ErrTooLong = errors.New("lr: source too long")

// Parser parses source text. It keeps its memory between parses; the zero
// value is ready to use. A Parser is not safe for concurrent use.
type Parser struct {
	// Check, if set, is called regularly with the number of parse steps made
	// since the last call. If it returns an error, the parse stops.
	Check func(steps int) error
	// Failed counts how often an external scanner failed.
	Failed int

	lang     *Language
	lexer    Lexer
	scanner  Scanner
	scanners map[*Language]Scanner
	saved    []byte // scanner state after the last token
	resumed  []byte // scanner state before it
	forest  forest
	stack   stack

	finished    uint32 // root of the best complete tree
	accepted    int
	extras        []uint32 // popped from the end of a rule
	otherExtras   []uint32
	reductions    []action
	recoverSlices []stackSlice
	recoverTrees  []uint32
	steps         int
	err         error

	// The last token read, which other stack versions may want too.
	cached struct {
		token, external, pos uint32
	}
	flat flattener

	// The token that reductions happen on, or 0 at the end of an extra rule,
	// and whether it was read in the state on top of the stack.
	look  uint32
	clean bool

	last uint32 // how far any version has got
	fork fork
	old  previous
	size int // of the forest after the last Parse
}

// Parse parses src completely; invalid parts become error nodes. The tree
// is appended to t's storage and does not refer to the parser.
func (p *Parser) Parse(lang *Language, src string, t *Tree) error {
	if len(src) > math.MaxInt32 {
		return ErrTooLong
	}
	if p.lang != lang {
		if p.lang != nil && p.scanner != nil {
			if p.scanners == nil {
				p.scanners = map[*Language]Scanner{}
			}
			p.scanners[p.lang] = p.scanner
		}
		p.lang = lang
		if lang.newScanner == nil {
			p.scanner = nil
		} else if sc := p.scanners[lang]; sc != nil {
			p.scanner = sc
		} else {
			p.scanner = lang.newScanner()
		}
	} else if p.scanner == nil && lang.newScanner != nil {
		p.scanner = lang.newScanner()
	}
	p.forest.reset(lang, len(src))
	p.old.root, p.old.active = 0, false
	if err := p.run(src); err != nil {
		return err
	}
	p.flat.run(&p.forest, p.finished, t)
	p.old.root, p.old.text, p.size = p.finished, src, len(p.forest.nodes)
	return nil
}

// run parses src and leaves the result in p.finished.
func (p *Parser) run(src string) error {
	p.lexer = Lexer{text: src}
	p.stack.trees = &p.forest
	p.stack.reset()
	p.finished, p.accepted, p.steps, p.err = 0, 0, 0, nil
	p.cached.token = 0
	p.fork, p.last = fork{}, 0

	for {
		for v := 0; v < len(p.stack.heads); v++ {
			for p.stack.heads[v].status == headActive {
				p.advance(v)
				if p.err != nil {
					return p.err
				}
				pos := p.stack.top(v).pos.bytes
				if pos > p.last || v > 0 && pos == p.last {
					p.last = pos
					break
				}
			}
		}
		best := p.condense()
		if p.err != nil {
			return p.err
		}
		if p.fork.open && len(p.stack.heads) == 1 {
			p.endFork()
		}
		if p.finished != 0 && p.forest.nodes[p.finished].cost < best || len(p.stack.heads) == 0 {
			break
		}
	}
	if p.Check != nil {
		return p.Check(p.steps)
	}
	return nil
}

func (p *Parser) tick(n int) bool {
	if p.steps += n; p.steps >= opsPerCheck && p.Check != nil {
		if err := p.Check(p.steps); err != nil {
			p.err = err
		}
		p.steps = 0
	}
	return p.err == nil
}

// advance runs version v until it shifts a token, ends or fails.
func (p *Parser) advance(v int) {
	l, s, f := p.lang, &p.stack, &p.forest
	tokDense, tokRowOff, cells := l.onToken.dense, l.onToken.rowOff, l.cells
	tokens := l.tokens
	state := s.top(v).state
	pos := s.top(v).pos.bytes
	external := s.heads[v].external

	lexState := s.lexState(v)
	look := p.cachedToken(lexState, pos, external)
	var c cell
	from := state // where the action c is from
	needToken := look == 0
	if p.clean = false; !needToken {
		c, from = l.chooseCell(state, lexState, f.nodes[look].sym)
	}
	for {
		if needToken {
			needToken = false
			lexState = s.lexState(v)
			look = p.lex(v, lexState)
			p.clean = true
			if look != 0 {
				p.cached.token, p.cached.external, p.cached.pos = look, external, pos
				c, from = l.chooseCell(state, lexState, f.nodes[look].sym)
			} else {
				// At the end of an extra rule the only action is filed under the
				// end of input.
				c = l.cell(state, symEnd)
			}
		}
		if !p.tick(1) {
			return
		}
		p.look = look
		only := c.choices == 1 && len(s.heads) == 1
		if only && c.count == 1 {
			a := l.actions[c.first]
			switch a.kind {
			case actReduce:
				if p.reduceOnly(a, look == 0) {
					state = s.top(v).state
					if look == 0 {
						needToken = true
					} else if sym := f.nodes[look].leaf; tokDense != nil && int(sym) < tokens {
						c = cells[tokDense[tokRowOff[state]+uint32(sym)]]
					} else {
						c = l.cell(state, sym)
					}
					continue
				}
				if to := p.reduce(v, a, look == 0); to >= 0 {
					s.replace(to, v)
					state = s.top(v).state
					if look == 0 {
						needToken = true
					} else {
						c = l.cell(state, f.nodes[look].leaf)
					}
					continue
				}
				s.heads[v].status = headHalted
				return
			case actShift:
				if !a.repetition {
					look = f.withExtra(look, false)
					p.settleToken(&f.nodes[look], pos)
					if p.old.active {
						if id := p.reuse(v, from, look); id != 0 {
							p.shiftOld(v, id)
							return
						}
					}
					s.push(v, look, a.target)
					s.top(v).lexAs = 0
					if f.nodes[look].flags&fromScanner != 0 {
						s.heads[v].external = look
					}
					return
				}
			}
		}
		reduced, version := false, -1
		if !only {
			p.beginFork(s.heads[v].node)
		}
		for _, a := range l.actionsOf(c) {
			switch a.kind {
			case actShift, actShiftExtra:
				if a.repetition {
					continue
				}
				next := a.target
				if a.kind == actShiftExtra {
					next = state
				}
				look = f.withExtra(look, a.kind == actShiftExtra)
				p.settleToken(&f.nodes[look], pos)
				lexAs := s.top(v).lexAs
				if a.kind == actShift {
					lexAs = 0
					if only && p.old.active {
						if id := p.reuse(v, from, look); id != 0 {
							p.shiftOld(v, id)
							return
						}
					}
				}
				s.push(v, look, next)
				s.top(v).lexAs = lexAs
				if f.nodes[look].flags&fromScanner != 0 {
					s.heads[v].external = look
				}
				return
			case actReduce:
				reduced = true
				if only && p.reduceOnly(a, look == 0) {
					version = v
				} else if to := p.reduce(v, a, look == 0); to >= 0 {
					version = to
				}
			case actAccept:
				p.accept(v, look)
				return
			case actRecover:
				p.recover(v, look)
				return
			}
		}
		if version >= 0 {
			// Go on from the reduced stack with the same token.
			s.replace(version, v)
			state = s.top(v).state
			if look == 0 {
				needToken = true
			} else {
				c = l.cell(state, f.nodes[look].leaf)
			}
			continue
		}
		if reduced {
			// The result was merged into another version.
			s.heads[v].status = headHalted
			return
		}
		if n := &f.nodes[look]; n.flags&isKeyword != 0 && n.sym != l.word && !l.isReserved(state, n.sym) {
			if c = l.cell(state, l.word); c.count > 0 {
				// The keyword means nothing here, but a word would.
				word := *n
				word.sym, word.leaf = l.word, l.word
				word.flags = word.flags&^(isVisible|isNamed) | l.symbolFlags(l.word)
				look = f.add(word)
				p.clean = false
				continue
			}
		}
		if state == 0 {
			p.recover(v, look)
			return
		}
		h := &s.heads[v]
		h.status, h.lookahead = headPaused, look
		h.countAtError = s.top(v).count
		return
	}
}

// shiftOld pushes node id of the previous tree.
func (p *Parser) shiftOld(v int, id uint32) {
	s := &p.stack
	n := &p.forest.nodes[id]
	top := s.top(v)
	next, lexAs := top.state, top.lexAs
	if n.flags&isExtra == 0 {
		next, lexAs = p.lang.next(top.state, n.sym), n.after
	}
	s.push(v, id, next)
	s.top(v).lexAs = lexAs
	if n.flags&fromScanner != 0 {
		s.heads[v].external = p.forest.lastExternal(id)
	}
	p.cached.token = 0
}

// scan runs the external scanner with the given state and puts its new state
// into p.saved. If it fails, as C code does in its own way when it reads
// outside of an array or never ends, it has found nothing.
func (p *Parser) scan(state []byte, valid []bool) (found bool) {
	defer func() {
		if r := recover(); r != nil {
			p.Failed++
			p.scanner = p.lang.newScanner()
			if p.scanners != nil {
				p.scanners[p.lang] = p.scanner
			}
			found = false
		}
	}()
	p.scanner.Restore(state)
	if !p.scanner.Scan(&p.lexer, valid) {
		return false
	}
	p.saved = p.scanner.Append(p.saved[:0])
	return true
}

func (p *Parser) cachedToken(state uint16, pos, external uint32) uint32 {
	t := p.cached.token
	if t == 0 || p.cached.pos != pos || !p.forest.sameScannerState(p.cached.external, external) {
		return 0
	}
	n := &p.forest.nodes[t]
	mode := p.lang.modes[state]
	if mode.lex == stateNone {
		return 0
	}
	c := p.lang.cell(state, n.sym)
	if c.count > 0 && mode == p.lang.modes[n.state] &&
		(n.sym != p.lang.word || n.flags&isKeyword == 0 && n.state == state) {
		return t
	}
	if n.size.bytes == 0 && n.sym != symEnd {
		return 0
	}
	if mode.external == 0 && c.reusable {
		return t
	}
	return 0
}

// lex reads the token at the top of version v, or 0 if the state does not
// depend on it.
func (p *Parser) lex(v int, state uint16) uint32 {
	lang, l, f := p.lang, &p.lexer, &p.forest
	mode := lang.modes[state]
	if mode.lex == stateNone {
		return 0
	}
	start := p.stack.top(v).pos
	external := p.stack.heads[v].external
	inError, skipped := state == 0, false
	var badStart, badEnd span
	var scannerState uint32
	var sym uint16
	var need uint32
	flags := nodeFlags(0)
	l.pos, l.read, l.column = start, 0, false
	for {
		at := l.pos
		if mode.external != 0 {
			l.begin()
			l.peek()
			p.resumed = append(p.resumed[:0], f.scanners[f.nodes[external].scanner]...)
			resumed := p.resumed
			if external == 0 {
				resumed = nil
			}
			found := p.scan(resumed, lang.externalSets[mode.external])
			l.finish()
			if found {
				sym = lang.externalSyms[l.Token]
				scannerState = f.scannerState(p.saved)
				changed := scannerState != f.nodes[external].scanner
				if l.end.bytes <= at.bytes && !changed {
					// Empty tokens that change nothing would repeat forever.
					next := lang.next(state, sym)
					if n := p.stack.top(v); n.link.tree == 0 || n.pos == p.stack.nodes[n.link.node].pos {
						need = needAll // it may depend on more than the last node
					}
					if inError || next == state || !p.stack.advancedSinceError(v) {
						found = false
					}
				}
				if found {
					flags |= fromScanner
					if changed {
						flags |= changesScanner
					}
					break
				}
			}
			l.pos = at
		}
		var ok bool
		if sym, ok = lang.main.match(lang, l, mode.lex); ok {
			break
		}
		if !inError {
			inError = true
			mode = lang.modes[0]
			l.pos = start
			continue
		}
		if !skipped {
			skipped = true
			badStart, badEnd = l.start, l.start
		}
		if l.pos.bytes == badEnd.bytes {
			if l.AtEOF() {
				break
			}
			l.peek()
			l.Advance(false)
		}
		badEnd = l.pos
		if !p.tick(1) {
			return 0
		}
	}
	if skipped {
		t := f.token(symError, badStart.sub(start), badEnd.sub(badStart), state, 0)
		f.nodes[t].entry = f.nodes[external].scanner
		return t
	}
	end := l.end.bytes
	pad, size := l.start.sub(start), l.end.sub(l.start)
	if flags&fromScanner == 0 && sym == lang.word && sym != 0 {
		if kw, kwEnd, ok := lang.keywords.matchWord(lang, l, end); ok {
			flags |= isKeyword
			if kwEnd == end && (lang.cell(state, kw).count > 0 || lang.isReserved(state, kw)) {
				sym = kw
			}
		}
	}
	if l.column {
		flags |= usesColumn
	}
	if p.fork.open {
		p.fork.read = max(p.fork.read, l.read)
		p.fork.column = p.fork.column || l.column
		need = max(need, needFork)
	}
	t := f.token(sym, pad, size, state, flags)
	f.nodes[t].entry = f.nodes[external].scanner
	f.nodes[t].reach, f.nodes[t].need = max(l.read, end)-end, need
	if flags&fromScanner != 0 {
		f.nodes[t].scanner = scannerState
	}
	return t
}

// reduceOnly is reduce for the common case: a single version whose top has
// a single history. It reports false, having done nothing, otherwise.
func (p *Parser) reduceOnly(a action, endOfExtra bool) bool {
	s, f := &p.stack, &p.forest
	h := &s.heads[0]
	p.extras = p.extras[:0]
	at := h.node
	first := len(f.kids)
	for left := int(a.count); left > 0; {
		n := &s.nodes[at]
		if n.base || n.more != 0 || n.link.tree == 0 {
			f.kids = f.kids[:first]
			return false
		}
		t := n.link.tree
		at = n.link.node
		if f.nodes[t].flags&isExtra == 0 {
			left--
		} else if len(f.kids) == first {
			p.extras = append(p.extras, t)
			continue
		}
		f.kids = append(f.kids, t)
	}
	if k := f.kids[first:]; len(k) == 2 {
		k[0], k[1] = k[1], k[0]
	} else if len(k) > 2 {
		slices.Reverse(k)
	}
	state := s.nodes[at].state
	parent := f.nodeAt(a.target, uint32(first), a.production)
	var next uint16
	if d := p.lang.onRule.dense; d != nil && int(a.target) >= p.lang.tokens {
		col := a.target - p.lang.onRule.base
		if col < p.lang.onRule.cols {
			next = d[p.lang.onRule.rowOff[state]+uint32(col)]
		}
		if next == gotoSelf {
			next = state
		}
	} else {
		next = p.lang.next(state, a.target)
	}
	n := &f.nodes[parent]
	if endOfExtra && next == state {
		n.flags |= isExtra
	}
	n.prec += int32(a.dynamic)
	n.state = state
	var lexAs uint16
	if n.flags&isExtra != 0 {
		if lexAs = s.nodes[at].lexAs; lexAs != 0 {
			n.state = lexAs
		}
	}
	if len(p.extras) > 1 {
		slices.Reverse(p.extras)
	}
	p.settle(n, p.extras)
	p.fork.reached(at)
	h.node = at
	s.forget(at)
	s.push(0, parent, next)
	s.top(0).lexAs = lexAs
	for _, t := range p.extras {
		s.push(0, t, next)
	}
	return true
}

// splitExtras moves extras from the end of trees to dst.
func (f *forest) splitExtras(trees, dst []uint32) (kept, extras []uint32) {
	n := len(trees)
	for n > 0 && f.isExtra(trees[n-1]) {
		n--
	}
	return trees[:n], append(dst[:0], trees[n:]...)
}

// reduce replaces children on the stack by their parent, once for each path
// they can be popped along. It returns the first version created, or -1.
func (p *Parser) reduce(v int, a action, endOfExtra bool) int {
	s, f := &p.stack, &p.forest
	before := len(s.heads)
	halted := 0
	for i := range s.heads {
		if s.heads[i].status == headHalted {
			halted++
		}
	}
	pop := s.walk(v, popCount, int(a.count))
	for _, slice := range pop {
		p.fork.reached(s.heads[slice.version].node)
	}
	removed := 0
	for i := 0; i < len(pop); i++ {
		slice := pop[i]
		version := slice.version - removed
		if version > maxVersions+maxVersionsExtra+halted {
			s.remove(version)
			removed++
			for i+1 < len(pop) && pop[i+1].version == slice.version {
				i++
			}
			continue
		}
		var kids []uint32
		kids, p.extras = f.splitExtras(slice.trees, p.extras)
		parent := f.node(a.target, kids, a.production)
		// Several paths to the same node: keep the best children.
		for i+1 < len(pop) && pop[i+1].version == slice.version {
			i++
			kids, p.otherExtras = f.splitExtras(pop[i].trees, p.otherExtras)
			if other := f.node(a.target, kids, a.production); p.better(parent, other) {
				parent = other
				p.extras, p.otherExtras = p.otherExtras, p.extras
			}
		}
		state := s.top(version).state
		next := p.lang.next(state, a.target)
		n := &f.nodes[parent]
		if endOfExtra && next == state {
			n.flags |= isExtra
		}
		n.prec += int32(a.dynamic)
		n.state = state
		lexAs := uint16(0)
		if n.flags&isExtra != 0 {
			lexAs = s.top(version).lexAs
		}
		p.settle(n, p.extras)
		s.push(version, parent, next)
		s.top(version).lexAs = lexAs
		for _, t := range p.extras {
			s.push(version, t, next)
		}
		for j := range version {
			if j != v && s.merge(j, version) {
				removed++
				break
			}
		}
	}
	if len(s.heads) > before {
		return before
	}
	return -1
}

// better reports whether tree b should replace tree a.
func (p *Parser) better(a, b uint32) bool {
	if a == 0 {
		return true
	}
	x, y := &p.forest.nodes[a], &p.forest.nodes[b]
	switch {
	case x.cost != y.cost:
		return y.cost < x.cost
	case x.prec != y.prec:
		return y.prec > x.prec
	case x.cost > 0:
		return true
	}
	return p.forest.compare(a, b) > 0
}

func (p *Parser) accept(v int, look uint32) {
	s, f := &p.stack, &p.forest
	s.push(v, look, 1)
	pop := s.walk(v, popAll, 0)
	for _, slice := range pop {
		for j, t := range slices.Backward(slice.trees) {
			if f.isExtra(t) {
				continue
			}
			// The root takes in the extras around it.
			trees := slices.Concat(slice.trees[:j], f.children(t), slice.trees[j+1:])
			root := f.node(f.nodes[t].sym, trees, f.nodes[t].production)
			p.accepted++
			if p.better(p.finished, root) {
				p.finished = root
			}
			break
		}
	}
	if len(pop) > 0 {
		s.remove(pop[0].version)
	}
	s.heads[v].status = headHalted
}

// reduceAll performs every reduction possible in version v, whatever the
// next token, or those possible before sym if that is not 0. It reports
// whether some resulting version can shift the token.
func (p *Parser) reduceAll(start int, sym uint16) bool {
	s, l := &p.stack, p.lang
	before := len(s.heads)
	canShift := false
	v := start
	for i := 0; v < len(s.heads); i++ {
		count := len(s.heads)
		merged := false
		for j := before; j < v; j++ {
			if s.merge(j, v) {
				merged = true
				break
			}
		}
		if merged {
			continue
		}
		state := s.top(v).state
		p.reductions = p.reductions[:0]
		shifts := false
		from, to := int(sym), int(sym)+1
		if sym == 0 {
			from, to = 1, l.tokens
		}
		for t := from; t < to; t++ {
			for _, a := range l.actionsOf(l.cell(state, uint16(t))) {
				switch a.kind {
				case actShift, actRecover:
					shifts = shifts || !a.repetition
				case actReduce:
					if a.count > 0 && !slices.ContainsFunc(p.reductions, func(b action) bool {
						return a.target == b.target && a.count == b.count
					}) {
						p.reductions = append(p.reductions, a)
					}
				}
			}
		}
		version := -1
		for _, a := range p.reductions {
			version = p.reduce(v, a, false)
		}
		if !p.tick(1 + len(p.reductions)) {
			return false
		}
		switch {
		case shifts:
			canShift = true
		case version >= 0 && i < maxVersions:
			s.replace(version, v)
			continue
		case sym != 0:
			s.remove(v)
		}
		if v == start {
			v = count
		} else {
			v++
		}
	}
	return canShift
}

// handleError starts recovery in version v, which cannot use look.
func (p *Parser) handleError(v int, look uint32) {
	s, l, f := &p.stack, p.lang, &p.forest
	before := len(s.heads)
	p.beginFork(0) // recovery looks at the whole stack
	p.fork.reached(0)
	p.reduceAll(v, 0)
	count := len(s.heads)
	leaf := f.nodes[look].leaf

	inserted := false
	for u := v; u < count; {
		if !inserted {
			// Perhaps only one token is missing.
			state := s.top(u).state
			for sym := uint16(1); int(sym) < l.tokens; sym++ {
				next := l.next(state, sym)
				if next == 0 || next == state || !l.reducesOn(next, leaf) {
					continue
				}
				w := s.copyVersion(u)
				missing := f.token(sym, span{}, span{}, 0, isMissing)
				s.push(w, missing, next)
				if p.reduceAll(w, leaf) {
					inserted = true
					break
				}
				if p.err != nil {
					return
				}
			}
		}
		s.push(u, 0, 0)
		if u == v {
			u = before
		} else {
			u++
		}
	}
	for range count - before {
		s.merge(v, before)
	}
	s.walk(v, popSummary, maxSummaryDepth)
	p.recover(v, look)
}

func (l *Language) reducesOn(state, sym uint16) bool {
	c := l.cell(state, sym)
	return c.count > 0 && l.actions[c.first].kind == actReduce
}

// recover deals with token look in the error state: it goes back to an
// earlier state that can use the token, skips the token, or tries both.
func (p *Parser) recover(v int, look uint32) {
	s, l, f := &p.stack, p.lang, &p.forest
	before := len(s.heads)
	p.beginFork(0)
	p.fork.reached(0)
	pos := s.top(v).pos
	since := s.countSinceError(v)
	cost := s.errorCost(v)
	recovered := false
	sym := f.nodes[look].sym

	if sym != symError {
		for _, e := range s.heads[v].summary {
			if e.state == 0 || e.pos.bytes == pos.bytes {
				continue
			}
			depth := e.depth
			if since > 0 {
				depth++
			}
			redundant := false
			for j := range before {
				if n := s.top(j); n.state == e.state && n.pos.bytes == pos.bytes {
					redundant = true
					break
				}
			}
			if redundant {
				continue
			}
			skipped := pos.sub(e.pos)
			if p.betterExists(v, false, cost+uint32(e.depth)*costSkippedTree+
				skipped.bytes*costSkippedChar+skipped.rows*costSkippedLine) {
				break
			}
			if l.cell(e.state, sym).count > 0 && p.recoverTo(v, depth, e.state) {
				recovered = true
				break
			}
		}
	}
	for i := before; i < len(s.heads); i++ {
		if s.heads[i].status != headActive {
			s.remove(i)
			i--
		}
	}
	if sym == symEnd {
		s.push(v, f.node(symError, nil, 0), 1)
		p.accept(v, look)
		return
	}
	n := &f.nodes[look]
	whole := n.pad.add(n.size)
	if recovered && (len(s.heads) > maxVersions || n.flags&changesScanner != 0) ||
		p.betterExists(v, false, cost+costSkippedTree+whole.bytes*costSkippedChar+whole.rows*costSkippedLine) {
		s.heads[v].status = headHalted
		return
	}
	if c := l.cell(1, sym); c.count > 0 && l.actions[c.first+uint32(c.count)-1].kind == actShiftExtra {
		look = f.withExtra(look, true)
	}
	firstKid := uint32(len(f.kids))
	f.kids = append(f.kids, look)
	skipped := f.nodeAt(symErrorRepeat, firstKid, 0)
	if since > 0 {
		// Join it with the tokens skipped before.
		if pop := s.walk(v, popCount, 1); len(pop) > 0 {
			first := pop[0]
			for len(s.heads) > first.version+1 {
				s.remove(first.version + 1)
			}
			s.replace(first.version, v)
			firstKid := uint32(len(f.kids))
			f.kids = append(f.kids, first.trees...)
			f.kids = append(f.kids, skipped)
			skipped = f.nodeAt(symErrorRepeat, firstKid, 0)
		}
	}
	s.push(v, skipped, 0)
	if f.nodes[look].flags&fromScanner != 0 {
		s.heads[v].external = f.lastExternal(look)
	}
}

// recoverTo makes new versions that are back in state goal, with everything
// since then in an error node.
func (p *Parser) recoverTo(v, depth int, goal uint16) bool {
	s, f := &p.stack, &p.forest
	previous := -1
	p.recoverSlices = append(p.recoverSlices[:0], s.walk(v, popCount, depth)...)
	for _, slice := range p.recoverSlices {
		if slice.version == previous {
			continue
		}
		if s.top(slice.version).state != goal {
			s.heads[slice.version].status = headHalted
			continue
		}
		trees := slice.trees
		if errs := s.popErrorTree(slice.version); len(errs) > 0 {
			if kids := f.children(errs[0]); len(kids) > 0 {
				// Copy kids out of f.kids before appending to f.kids.
				p.recoverTrees = append(p.recoverTrees[:0], kids...)
				errRep := f.node(symErrorRepeat, p.recoverTrees, 0)
				p.recoverTrees = append(append(p.recoverTrees[:0], errRep), trees...)
				trees = p.recoverTrees
			}
		}
		trees, p.extras = f.splitExtras(trees, p.extras)
		if len(trees) > 0 {
			e := f.node(symError, trees, 0)
			f.nodes[e].flags |= isExtra
			s.push(slice.version, e, goal)
		}
		for _, t := range p.extras {
			s.push(slice.version, t, goal)
		}
		previous = slice.version
	}
	return previous >= 0
}

type versionStatus struct {
	cost, count uint32
	prec        int32
	inError     bool
}

func (p *Parser) status(v int) versionStatus {
	s := &p.stack
	n := s.top(v)
	paused := s.heads[v].status == headPaused
	st := versionStatus{s.errorCost(v), s.countSinceError(v), n.prec, paused || n.state == 0}
	if paused {
		st.cost += costSkippedTree
	}
	return st
}

type preference int8

const (
	takeLeft preference = iota
	preferLeft
	noPreference
	preferRight
	takeRight
)

func compareVersions(a, b versionStatus) preference {
	switch {
	case a.inError != b.inError:
		if b.inError {
			if a.cost < b.cost {
				return takeLeft
			}
			return preferLeft
		}
		if b.cost < a.cost {
			return takeRight
		}
		return preferRight
	case a.cost < b.cost:
		if (b.cost-a.cost)*(1+a.count) > maxCostGap {
			return takeLeft
		}
		return preferLeft
	case b.cost < a.cost:
		if (a.cost-b.cost)*(1+b.count) > maxCostGap {
			return takeRight
		}
		return preferRight
	case a.prec > b.prec:
		return preferLeft
	case b.prec > a.prec:
		return preferRight
	}
	return noPreference
}

// betterExists reports whether some other version beats version v if that
// had the given cost.
func (p *Parser) betterExists(v int, inError bool, cost uint32) bool {
	s := &p.stack
	if p.finished != 0 && p.forest.nodes[p.finished].cost <= cost {
		return true
	}
	n := s.top(v)
	mine := versionStatus{cost, s.countSinceError(v), n.prec, inError}
	for i := range s.heads {
		if i == v || s.heads[i].status != headActive || s.top(i).pos.bytes < n.pos.bytes {
			continue
		}
		switch compareVersions(mine, p.status(i)) {
		case takeRight:
			return true
		case preferRight:
			if s.canMerge(i, v) {
				return true
			}
		}
	}
	return false
}

// condense drops hopeless versions, merges equal ones and puts the best
// first. If all versions are stuck it starts recovery in the best. It
// returns the lowest error cost.
func (p *Parser) condense() uint32 {
	s := &p.stack
	best := uint32(math.MaxUint32)
	if len(s.heads) == 1 && s.heads[0].status == headActive {
		if n := s.top(0); n.state != 0 {
			return s.errorCost(0)
		}
		return best
	}
	for i := 0; i < len(s.heads); i++ {
		if s.heads[i].status == headHalted {
			s.remove(i)
			i--
			continue
		}
		mine := p.status(i)
		if !mine.inError && mine.cost < best {
			best = mine.cost
		}
		for j := 0; j < i; j++ {
			switch compareVersions(p.status(j), mine) {
			case takeLeft:
				s.remove(i)
				i--
				j = i
			case preferLeft, noPreference:
				if s.merge(j, i) {
					i--
					j = i
				}
			case preferRight:
				if s.merge(j, i) {
					i--
					j = i
				} else {
					s.heads[i], s.heads[j] = s.heads[j], s.heads[i]
				}
			case takeRight:
				s.remove(j)
				i--
				j--
			}
		}
	}
	if len(s.heads) > maxVersions {
		clear(s.heads[maxVersions:])
		s.heads = s.heads[:maxVersions]
	}
	running := false
	for i, n := 0, len(s.heads); i < n; i++ {
		if s.heads[i].status != headPaused {
			running = true
			continue
		}
		if !running && p.accepted < maxVersions {
			best = s.errorCost(i)
			h := &s.heads[i]
			look := h.lookahead
			h.status, h.lookahead = headActive, 0
			p.handleError(i, look)
			if p.err != nil {
				return best
			}
			running = true
		} else {
			s.remove(i)
			i--
			n--
		}
	}
	return best
}
