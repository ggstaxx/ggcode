package lr

import (
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"
)

// Query is a set of patterns in tree-sitter's query language, compiled for
// one language. It is immutable and safe for concurrent use.
//
// Supported are nodes, anonymous nodes, wildcards, fields, negated fields,
// alternations, groups, quantifiers, anchors, captures, predicates and
// supertypes. MISSING patterns are not.
type Query struct {
	// Captures lists the capture names without the leading @.
	Captures []string
	Patterns []Pattern
	// Unknown lists the node types and fields that the language does not have.
	// What asks for them never matches.
	Unknown []string

	bySymbol [][]uint16 // patterns by symbol of their first node
	onError  []uint16   // patterns that start with an error node
	anywhere []uint16   // patterns that start with a wildcard
	siblings bool       // some pattern matches several siblings
}

// Local reports whether each match lies inside of the node that the match
// starts with.
func (q *Query) Local() bool { return !q.siblings }

// Pattern is one top-level pattern of a query.
type Pattern struct {
	// Predicates are the (#name? ...) forms inside the pattern, starting with
	// their name. The query does not evaluate them.
	Predicates [][]PredicateArg

	seq    []element
	last   bool // anchored at the end
	leaf   bool // single non-optional, non-repeated leaf element with no children
	direct bool // leaf whose symbol match is guaranteed by bySymbol/onError
}

// PredicateArg is a capture or, if Capture is negative, a string.
type PredicateArg struct {
	Capture int
	Text    string
}

type elementKind uint8

const (
	matchSymbol elementKind = iota
	matchSymbolSet
	matchAny
	matchNamed
	matchGroup
	matchOneOf
	matchSubtype
	matchNothing
)

type element struct {
	kind       elementKind
	sym        uint16
	syms       []uint16 // for matchSubtype
	symBits    []uint64 // for matchSymbolSet
	matchError bool     // for matchSymbolSet when symError is included
	field      uint16
	anchored   bool // no named sibling may be skipped before it
	optional   bool
	repeated   bool
	captures   []uint16
	captured   bool     // it or something inside is captured
	without    []uint16 // fields the node must not have
	seq        []element
	last       bool // the last of seq must be the last named child
}

// QueryError reports a query that cannot be compiled.
type QueryError struct {
	Offset int
	Reason string
}

func (e *QueryError) Error() string {
	return fmt.Sprintf("query error at byte %d: %s", e.Offset, e.Reason)
}

type queryParser struct {
	lang *Language
	src  string
	pos  int
	q    *Query
	pat  *Pattern
}

// NewQuery compiles a query.
func NewQuery(l *Language, src string) (q *Query, err error) {
	p := &queryParser{lang: l, src: src, q: &Query{}}
	defer func() {
		switch e := recover().(type) {
		case nil:
		case *QueryError:
			q, err = nil, e
		default:
			panic(e)
		}
	}()
	for p.space(); p.pos < len(p.src); p.space() {
		p.q.Patterns = append(p.q.Patterns, Pattern{})
		p.pat = &p.q.Patterns[len(p.q.Patterns)-1]
		e := p.element(0, false)
		if e.kind == matchGroup && !e.optional && !e.repeated && len(e.captures) == 0 {
			p.pat.seq, p.pat.last = e.seq, e.last
		} else {
			p.pat.seq = []element{e}
		}
		if len(p.pat.seq) == 0 {
			p.fail("empty pattern")
		}
	}
	p.q.optimize()
	p.q.index(l)
	return p.q, nil
}

// optimize collapses flat symbol-only alternations (such as keyword/operator
// lists in highlights.scm) into O(1) bitset checks.
func (q *Query) optimize() {
	var visit func(seq []element)
	visit = func(seq []element) {
		for i := range seq {
			e := &seq[i]
			visit(e.seq)
			if e.kind == matchOneOf {
				collapseOneOf(e)
			}
		}
	}
	for i := range q.Patterns {
		visit(q.Patterns[i].seq)
	}
}

func collapseOneOf(e *element) {
	if len(e.seq) < 2 {
		return
	}
	var caps []uint16
	haveCaps := false
	maxSym := uint16(0)
	hasError := false
	hasRegular := false
	for i := range e.seq {
		a := &e.seq[i]
		if a.optional || a.repeated || len(a.seq) > 0 || a.last || len(a.without) > 0 || a.field != e.field {
			return
		}
		if a.kind == matchNothing {
			continue
		}
		if !haveCaps {
			caps, haveCaps = a.captures, true
		} else if !slices.Equal(a.captures, caps) {
			return
		}
		switch a.kind {
		case matchSymbol:
			if a.sym == symError {
				hasError = true
			} else {
				hasRegular = true
				maxSym = max(maxSym, a.sym)
			}
		case matchSubtype:
			for _, s := range a.syms {
				if s == symError {
					hasError = true
				} else {
					hasRegular = true
					maxSym = max(maxSym, s)
				}
			}
		default:
			return
		}
	}
	if !hasRegular && !hasError {
		e.kind = matchNothing
		e.seq = nil
		return
	}
	var symBits []uint64
	if hasRegular {
		symBits = make([]uint64, int(maxSym>>6)+1)
	}
	seenError := false
	addSym := func(s uint16) bool {
		if s == symError {
			if seenError {
				return false // duplicate: preserve original multi-report semantics
			}
			seenError = true
			return true
		}
		w, bit := int(s>>6), uint64(1)<<(s&63)
		if symBits[w]&bit != 0 {
			return false
		}
		symBits[w] |= bit
		return true
	}
	for i := range e.seq {
		switch a := &e.seq[i]; a.kind {
		case matchSymbol:
			if !addSym(a.sym) {
				return
			}
		case matchSubtype:
			for _, s := range a.syms {
				if !addSym(s) {
					return
				}
			}
		}
	}
	e.kind = matchSymbolSet
	e.symBits = symBits
	e.matchError = seenError
	e.captures = caps
	e.captured = len(caps) > 0
	e.seq = nil
}

func (p *queryParser) fail(format string, args ...any) {
	panic(&QueryError{p.pos, fmt.Sprintf(format, args...)})
}

func (p *queryParser) space() {
	for p.pos < len(p.src) {
		switch c := p.src[p.pos]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			p.pos++
		case c == ';':
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
		default:
			return
		}
	}
}

func (p *queryParser) peek() byte {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

func (p *queryParser) accept(c byte) bool {
	if p.peek() != c {
		return false
	}
	p.pos++
	return true
}

func (p *queryParser) word() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("_-.", c) >= 0 || c >= 0x80 {
			p.pos++
			continue
		}
		break
	}
	if start == p.pos {
		p.fail("expected a name")
	}
	return p.src[start:p.pos]
}

func (p *queryParser) string() string {
	p.pos++ // the quote
	var b strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		p.pos++
		switch c {
		case '"':
			return b.String()
		case '\n':
			p.fail("unterminated string")
		case '\\':
			c = p.peek()
			p.pos++
			switch c {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case '0':
				c = 0
			}
		}
		b.WriteByte(c)
	}
	p.fail("unterminated string")
	return ""
}

// symbol makes e match a node type.
func (p *queryParser) symbol(e *element, name string, named bool) {
	if named && name == "ERROR" {
		e.sym = symError
		return
	}
	for i := range p.lang.symbols {
		s := &p.lang.symbols[i]
		if s.name != name || s.named != named {
			continue
		}
		if s.supertype {
			e.kind, e.syms = matchSubtype, s.subtypes
			return
		}
		if s.visible {
			e.sym = s.public
			return
		}
	}
	e.kind = matchNothing
	p.q.Unknown = append(p.q.Unknown, name)
}

// field returns the number of a field, or noField.
func (p *queryParser) field(name string) uint16 {
	i := slices.Index(p.lang.fields, name)
	if i < 0 {
		p.q.Unknown = append(p.q.Unknown, name+":")
		return noField
	}
	return uint16(i + 1)
}

// noField is a field that no node has.
const noField = math.MaxUint16

func (p *queryParser) capture() uint16 {
	name := p.word()
	i := slices.Index(p.q.Captures, name)
	if i < 0 {
		i = len(p.q.Captures)
		p.q.Captures = append(p.q.Captures, name)
	}
	return uint16(i)
}

// element parses one pattern with its field, quantifier and captures.
func (p *queryParser) element(field uint16, anchored bool) element {
	e := element{field: field, anchored: anchored}
	switch c := p.peek(); {
	case c == '"':
		p.symbol(&e, p.string(), false)
	case c == '[':
		p.pos++
		e.kind = matchOneOf
		for p.space(); !p.accept(']'); p.space() {
			if p.pos == len(p.src) {
				p.fail("missing ]")
			}
			if p.predicate() {
				continue
			}
			e.seq = append(e.seq, p.element(field, anchored))
		}
	case c == '(':
		p.pos++
		p.space()
		switch c := p.peek(); {
		case c == '(' || c == '[' || c == '"' || c == '.':
			e.kind = matchGroup
		default:
			at := p.pos
			name := p.word()
			p.space()
			if p.peek() == ':' { // a group that starts with a field
				p.pos = at
				e.kind = matchGroup
			} else if name == "MISSING" {
				p.fail("unsupported pattern")
			} else if p.accept('/') {
				// Below a supertype, only this node.
				p.symbol(&e, p.word(), true)
			} else if name == "_" {
				e.kind = matchNamed
			} else {
				p.symbol(&e, name, true)
			}
		}
		p.children(&e)
	default:
		name := p.word()
		if name == "_" {
			e.kind = matchAny
			break
		}
		p.space()
		if !p.accept(':') {
			p.fail("unexpected %q", name)
		}
		p.space()
		return p.element(p.field(name), anchored)
	}
	for {
		p.space()
		switch {
		case p.accept('?'):
			e.optional = true
		case p.accept('*'):
			e.optional, e.repeated = true, true
		case p.accept('+'):
			e.repeated = true
		case p.accept('@'):
			e.capture(p.capture())
		default:
			e.captured = len(e.captures) > 0 ||
				slices.ContainsFunc(e.seq, func(s element) bool { return s.captured })
			return e
		}
	}
}

// capture adds a capture to the nodes e matches.
func (e *element) capture(id uint16) {
	if e.kind != matchOneOf && e.kind != matchGroup {
		e.captures = append(e.captures, id)
		return
	}
	for i := range e.seq {
		e.seq[i].capture(id)
		e.seq[i].captured = true
	}
}

// children parses the rest of a parenthesized form.
func (p *queryParser) children(e *element) {
	anchored := false
	for {
		p.space()
		switch p.peek() {
		case 0:
			p.fail("missing )")
		case ')':
			p.pos++
			e.last = anchored
			return
		case '.':
			p.pos++
			anchored = true
		case '!':
			p.pos++
			e.without = append(e.without, p.field(p.word()))
		case '(':
			if p.predicate() {
				continue
			}
			fallthrough
		default:
			e.seq = append(e.seq, p.element(0, anchored))
			anchored = false
		}
	}
}

// predicate parses a (#name? ...) form if there is one.
func (p *queryParser) predicate() bool {
	at := p.pos
	if p.accept('(') {
		p.space()
	}
	if !p.accept('#') {
		p.pos = at
		return false
	}
	name := p.word()
	if c := p.peek(); c == '?' || c == '!' {
		p.pos++
		name += string(c)
	}
	args := []PredicateArg{{-1, name}}
	for {
		p.space()
		switch p.peek() {
		case 0:
			p.fail("missing )")
		case ')':
			p.pos++
			p.pat.Predicates = append(p.pat.Predicates, args)
			return true
		case '@':
			p.pos++
			at := p.pos
			name := p.word()
			i := slices.Index(p.q.Captures, name)
			if i < 0 {
				p.pos = at
				p.fail("unknown capture @%s", name)
			}
			args = append(args, PredicateArg{i, name})
		case '"':
			args = append(args, PredicateArg{-1, p.string()})
		default:
			args = append(args, PredicateArg{-1, p.word()})
		}
	}
}

// index files each pattern under the symbols its first node can have.
func (q *Query) index(l *Language) {
	q.bySymbol = make([][]uint16, len(l.symbols))
	for i := range q.Patterns {
		p := &q.Patterns[i]
		seq := p.seq
		if len(seq) == 1 && !p.last {
			e := &seq[0]
			if !e.optional && !e.repeated && len(e.seq) == 0 && !e.last {
				switch e.kind {
				case matchSymbol, matchSymbolSet, matchSubtype:
					p.leaf = true
					p.direct = e.field == 0 && len(e.without) == 0
				case matchNamed, matchAny:
					p.leaf = true
				}
			}
		}
		q.siblings = q.siblings || len(seq) > 1 || seq[0].kind == matchGroup || seq[0].repeated
		var syms []uint16
		any := false
		var first func(seq []element)
		first = func(seq []element) {
			for i := range seq {
				switch e := &seq[i]; e.kind {
				case matchSymbol:
					syms = append(syms, e.sym)
				case matchSymbolSet:
					if e.matchError {
						syms = append(syms, symError)
					}
					for w, word := range e.symBits {
						for word != 0 {
							b := bits.TrailingZeros64(word)
							syms = append(syms, uint16(w<<6|b))
							word &= word - 1
						}
					}
				case matchSubtype:
					syms = append(syms, e.syms...)
				case matchNothing:
				case matchGroup:
					first(e.seq)
				case matchOneOf:
					for j := range e.seq {
						first(e.seq[j : j+1])
					}
				default:
					any = true
				}
				if !seq[i].optional {
					return
				}
			}
		}
		first(seq)
		if any {
			q.anywhere = append(q.anywhere, uint16(i))
			continue
		}
		slices.Sort(syms)
		for _, s := range slices.Compact(syms) {
			if s == symError {
				q.onError = append(q.onError, uint16(i))
			} else {
				q.bySymbol[s] = append(q.bySymbol[s], uint16(i))
			}
		}
	}
}

// Capture is a node matched by a named part of a pattern.
type Capture struct {
	ID   uint16 // index into Query.Captures
	Node uint32 // index into Tree.Nodes
}

// Matcher runs queries. The zero value is ready to use; reusing it saves
// allocations.
type Matcher struct {
	// Check is as in Parser.
	Check func(steps int) error

	nodes   []Node
	pattern int
	report  func(pattern int, root uint32, captures []Capture) error
	root    uint32
	frames  []frame
	caps    []Capture
	ends    []uint32
	found   int
	steps   int
	err     error
}

// frame is a sequence of patterns being matched against siblings, and what
// remains to be matched after it.
type frame struct {
	seq     []element
	last    bool
	again   bool // seq[0] has matched before and may match again
	inline  bool // a group: what follows continues after its last node
	at, end uint32
	then    int32 // frame to continue with, or -1
}

// Run reports the matches of q that overlap the bytes from up to to, in the
// order of their first nodes. The captures passed to report are only valid
// during the call; an error it returns ends the run. root is the node that
// the first node of the pattern matched.
//
// Matches whose root is in one of the segments are left out: for each segment,
// skip is called instead. That requires that q is Local and that from and to
// cover the whole text.
func (m *Matcher) Run(q *Query, t *Tree, from, to int, segments []Segment, skip func(Segment), report func(pattern int, root uint32, captures []Capture) error) error {
	m.nodes, m.report = t.Nodes, report
	m.frames, m.caps, m.ends = m.frames[:0], m.caps[:0], m.ends[:0]
	m.steps, m.err = 0, nil
	for i := uint32(0); int(i) < len(m.nodes); {
		if len(segments) > 0 && segments[0].From == i {
			skip(segments[0])
			i, segments = segments[0].To, segments[1:]
			continue
		}
		n := &m.nodes[i]
		end := n.Next
		if q.siblings {
			for len(m.ends) > 0 && m.ends[len(m.ends)-1] <= i {
				m.ends = m.ends[:len(m.ends)-1]
			}
			if len(m.ends) > 0 {
				end = m.ends[len(m.ends)-1]
			}
			m.ends = append(m.ends, n.Next)
		}
		inside := int(n.End) > from && int(n.Start) < to || n.Start == n.End && int(n.Start) >= from && int(n.Start) < to
		if inside || q.siblings {
			direct := q.onError
			if n.Symbol != symError {
				direct = q.bySymbol[n.Symbol]
				for _, pid := range q.anywhere {
					p := &q.Patterns[pid]
					if p.leaf {
						if inside {
							m.matchLeaf(p, int(pid), i, n, false)
						}
					} else {
						m.start(p, int(pid), i, n.Next, end, inside)
					}
				}
			}
			for _, pid := range direct {
				p := &q.Patterns[pid]
				if p.leaf {
					if inside {
						m.matchLeaf(p, int(pid), i, n, p.direct)
					}
				} else {
					m.start(p, int(pid), i, n.Next, end, inside)
				}
			}
			if m.err != nil {
				return m.err
			}
		}
		if inside {
			i++
		} else {
			i = n.Next
		}
	}
	if m.Check != nil {
		m.err = m.Check(m.steps)
	}
	return m.err
}

func (m *Matcher) matchLeaf(p *Pattern, id int, node uint32, n *Node, guaranteed bool) {
	if m.steps += 2; m.steps >= opsPerCheck {
		if m.Check != nil && m.err == nil {
			m.err = m.Check(m.steps)
		}
		m.steps = 0
	}
	if m.err != nil {
		return
	}
	e := &p.seq[0]
	if !guaranteed && !m.accepts(e, node, n) {
		return
	}
	m.caps = m.caps[:0]
	for _, cid := range e.captures {
		m.caps = append(m.caps, Capture{cid, node})
	}
	m.err = m.report(id, node, m.caps)
	m.caps = m.caps[:0]
}

func (m *Matcher) start(p *Pattern, id int, node, next, end uint32, inside bool) {
	if len(p.seq) == 1 && p.seq[0].kind != matchGroup && !p.seq[0].repeated {
		if !inside {
			return
		}
		end = next
	}
	m.pattern, m.root, m.found = id, node, 0
	m.match(frame{seq: p.seq, last: p.last, at: node, end: end, then: -1}, true)
}

// match matches the rest of f and everything after it, in all ways that
// make a difference. If fixed is set, the first node must match.
func (m *Matcher) match(f frame, fixed bool) {
	if m.steps++; m.steps >= opsPerCheck {
		if m.Check != nil && m.err == nil {
			m.err = m.Check(m.steps)
		}
		m.steps = 0
	}
	if m.err != nil {
		return
	}
	if len(f.seq) == 0 {
		if f.last {
			for c := f.at; c < f.end; c = m.nodes[c].Next {
				if m.nodes[c].Flags()&Named != 0 {
					return
				}
			}
		}
		if f.then < 0 {
			m.found++
			m.err = m.report(m.pattern, m.root, m.caps)
			return
		}
		then := m.frames[f.then]
		if f.inline {
			then.at = f.at
		}
		m.match(then, false)
		return
	}
	e := &f.seq[0]
	before := m.found
	m.one(e, &f, fixed)
	if m.found == before && (e.optional || f.again) {
		// Only the longest match counts, so skip e only if it cannot match.
		f.seq, f.again = f.seq[1:], false
		m.match(f, fixed)
	}
}

// one matches e once, then the rest of f.
func (m *Matcher) one(e *element, f *frame, fixed bool) {
	depth := len(m.frames)
	switch e.kind {
	case matchOneOf:
		next := m.rest(e, f, f.at)
		m.frames = append(m.frames[:depth], next)
		var fixedSym uint16
		hasFixed := fixed && f.at < f.end
		if hasFixed {
			fixedSym = m.nodes[f.at].Symbol
		}
		for i := range e.seq {
			alt := &e.seq[i]
			if hasFixed && !alt.optional {
				switch alt.kind {
				case matchSymbol:
					if alt.sym != fixedSym {
						continue
					}
				case matchSymbolSet:
					if fixedSym == symError {
						if !alt.matchError {
							continue
						}
					} else if w := int(fixedSym >> 6); w >= len(alt.symBits) || alt.symBits[w]&(uint64(1)<<(fixedSym&63)) == 0 {
						continue
					}
				case matchNothing:
					continue
				}
			}
			// Continue with the rest of f after the chosen alternative.
			m.frames = m.frames[:depth+1]
			m.frames[depth] = next
			m.match(frame{seq: e.seq[i : i+1], inline: true, at: f.at, end: f.end, then: int32(depth)}, fixed)
			if m.err != nil {
				break
			}
		}
		m.frames = m.frames[:depth]
		return
	case matchGroup:
		m.frames = append(m.frames, m.rest(e, f, f.at))
		m.match(frame{seq: e.seq, last: e.last, inline: true, at: f.at, end: f.end, then: int32(depth)}, fixed)
		m.frames = m.frames[:depth]
		return
	}
	before := m.found
	for c := f.at; c < f.end; {
		n := &m.nodes[c]
		named := n.Flags()&Named != 0
		if m.accepts(e, c, n) {
			caps := len(m.caps)
			for _, id := range e.captures {
				m.caps = append(m.caps, Capture{id, c})
			}
			next := m.rest(e, f, n.Next)
			if len(e.seq) == 0 && !e.last {
				m.match(next, false)
			} else {
				m.frames = append(m.frames[:depth], next)
				m.match(frame{seq: e.seq, last: e.last, at: c + 1, end: n.Next, then: int32(depth)}, false)
				m.frames = m.frames[:depth]
			}
			m.caps = m.caps[:caps]
			if m.found > before && (!e.captured || e.repeated) {
				return // later siblings add nothing new
			}
		}
		if fixed || e.anchored && named || m.err != nil {
			return
		}
		c = n.Next
	}
}

// rest is what remains of f after e matched up to node at.
func (m *Matcher) rest(e *element, f *frame, at uint32) frame {
	next := *f
	next.at = at
	if e.repeated {
		next.again = true
	} else {
		next.seq, next.again = next.seq[1:], false
	}
	return next
}

func (m *Matcher) accepts(e *element, i uint32, n *Node) bool {
	switch e.kind {
	case matchSymbol:
		if n.Symbol != e.sym {
			return false
		}
	case matchSymbolSet:
		if n.Symbol == symError {
			if !e.matchError {
				return false
			}
		} else if w := int(n.Symbol >> 6); w >= len(e.symBits) || e.symBits[w]&(uint64(1)<<(n.Symbol&63)) == 0 {
			return false
		}
	case matchSubtype:
		if !slices.Contains(e.syms, n.Symbol) {
			return false
		}
	case matchNothing:
		return false
	case matchNamed:
		if n.Flags()&Named == 0 || n.Symbol == symError {
			return false
		}
	case matchAny:
		if n.Symbol == symError {
			return false
		}
	}
	if e.field != 0 && n.Field() != e.field {
		return false
	}
	if len(e.without) > 0 {
		for c := i + 1; c < n.Next; c = m.nodes[c].Next {
			if slices.Contains(e.without, m.nodes[c].Field()) {
				return false
			}
		}
	}
	return true
}
