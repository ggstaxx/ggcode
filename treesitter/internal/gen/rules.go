// Package gen turns a tree-sitter grammar (the grammar.json that every
// grammar repository commits) into LR parse tables and lexer tables.
//
// It is a Go implementation of the algorithm used by the reference generator
// (tree-sitter, MIT, crates/generate): grammars written for tree-sitter rely
// on its exact conflict resolution, state merging and lexical precedence, so
// those steps follow the reference one for one. Data structures are our own:
// parse items are ranked integers and lookahead sets are fixed-width bitsets.
//
// The package runs at development time only. Nothing in it is linked into
// programs that parse source code.
package gen

import (
	"cmp"
	"strconv"
	"strings"
)

// symbolKind orders symbols the way the reference generator does; the order
// is observable, because parse states are numbered in symbol order.
type symbolKind uint8

const (
	kindExternal symbolKind = iota
	kindEnd
	kindEndOfExtra // end of a non-terminal extra rule
	kindTerminal
	kindNonTerminal
)

// symbol packs a kind and an index so that integer order is symbol order.
type symbol uint32

const symbolIndexBits = 24

func mkSymbol(k symbolKind, index int) symbol { return symbol(k)<<symbolIndexBits | symbol(index) }
func terminal(i int) symbol                   { return mkSymbol(kindTerminal, i) }
func nonTerminal(i int) symbol                { return mkSymbol(kindNonTerminal, i) }
func external(i int) symbol                   { return mkSymbol(kindExternal, i) }

const (
	symEnd        = symbol(kindEnd) << symbolIndexBits
	symEndOfExtra = symbol(kindEndOfExtra) << symbolIndexBits
	noSymbol      = ^symbol(0)
)

func (s symbol) kind() symbolKind    { return symbolKind(s >> symbolIndexBits) }
func (s symbol) index() int          { return int(s & (1<<symbolIndexBits - 1)) }
func (s symbol) isTerminal() bool    { return s.kind() == kindTerminal }
func (s symbol) isNonTerminal() bool { return s.kind() == kindNonTerminal }
func (s symbol) isExternal() bool    { return s.kind() == kindExternal }

type associativity uint8

const (
	assocNone associativity = iota
	assocLeft
	assocRight
)

type precedenceKind uint8

const (
	precNone precedenceKind = iota
	precInteger
	precName
)

type precedence struct {
	kind  precedenceKind
	value int
	name  string
}

func (p precedence) compare(q precedence) int {
	return cmp.Or(cmp.Compare(p.kind, q.kind), cmp.Compare(p.value, q.value), cmp.Compare(p.name, q.name))
}

func (p precedence) String() string {
	switch p.kind {
	case precInteger:
		return strconv.Itoa(p.value)
	case precName:
		return "'" + p.name + "'"
	}
	return "none"
}

// alias is the public name given to a node by alias(). The zero alias means
// "not aliased"; ok distinguishes it from an alias to the empty string.
type alias struct {
	ok    bool
	value string
	named bool
}

func (a alias) compare(b alias) int {
	return cmp.Or(compareBool(a.ok, b.ok), cmp.Compare(a.value, b.value), compareBool(a.named, b.named))
}

func (a alias) kind() variableKind {
	if a.named {
		return varNamed
	}
	return varAnonymous
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

type ruleKind uint8

const (
	ruleBlank ruleKind = iota
	ruleString
	rulePattern
	ruleNamed
	ruleSymbol
	ruleChoice
	ruleSeq
	ruleRepeat
	ruleMetadata
	ruleReserved
)

// metadata holds everything prec(), alias(), field() and token() attach to a
// rule. It is comparable on purpose.
type metadata struct {
	prec    precedence
	dynamic int
	assoc   associativity
	token   bool
	main    bool // token.immediate
	alias   alias
	field   string
}

// rule is an immutable grammar expression.
type rule struct {
	kind  ruleKind
	text  string // string value, pattern, symbol name or reserved context
	flags string // pattern flags
	sym   symbol
	meta  metadata
	subs  []*rule
}

var blank = &rule{kind: ruleBlank}

func (r *rule) sub() *rule { return r.subs[0] }

// with returns r with different children.
func (r *rule) with(subs []*rule) *rule {
	c := *r
	c.subs = subs
	return &c
}

// mapSubs rebuilds r with f applied to every child.
func (r *rule) mapSubs(f func(*rule) *rule) *rule {
	if len(r.subs) == 0 {
		return r
	}
	subs := make([]*rule, len(r.subs))
	for i, s := range r.subs {
		subs[i] = f(s)
	}
	return r.with(subs)
}

func (r *rule) equal(o *rule) bool {
	if r == o {
		return true
	}
	if r.kind != o.kind || r.text != o.text || r.flags != o.flags || r.sym != o.sym ||
		r.meta != o.meta || len(r.subs) != len(o.subs) {
		return false
	}
	for i := range r.subs {
		if !r.subs[i].equal(o.subs[i]) {
			return false
		}
	}
	return true
}

// key is a canonical encoding: two rules are equal exactly when their keys
// are.
func (r *rule) key() string {
	var b strings.Builder
	r.writeKey(&b)
	return b.String()
}

func (r *rule) writeKey(b *strings.Builder) {
	b.WriteByte('(')
	b.WriteByte('a' + byte(r.kind))
	switch r.kind {
	case ruleSymbol:
		b.WriteString(strconv.Itoa(int(r.sym)))
	case ruleMetadata:
		m := r.meta
		for _, n := range []int{int(m.prec.kind), m.prec.value, m.dynamic, int(m.assoc)} {
			b.WriteString(strconv.Itoa(n))
			b.WriteByte(',')
		}
		for _, f := range []bool{m.token, m.main, m.alias.ok, m.alias.named} {
			b.WriteString(strconv.FormatBool(f)[:1])
		}
		b.WriteString(strconv.Quote(m.prec.name))
		b.WriteString(strconv.Quote(m.alias.value))
		b.WriteString(strconv.Quote(m.field))
	default:
		b.WriteString(strconv.Quote(r.text))
		b.WriteString(r.flags)
	}
	for _, s := range r.subs {
		s.writeKey(b)
	}
	b.WriteByte(')')
}

func (r *rule) isEmpty() bool {
	switch r.kind {
	case ruleString:
		return r.text == ""
	case ruleMetadata, ruleRepeat, ruleReserved:
		return r.sub().isEmpty()
	case ruleChoice:
		for _, s := range r.subs {
			if s.isEmpty() {
				return true
			}
		}
		return false
	case ruleSeq:
		for _, s := range r.subs {
			if !s.isEmpty() {
				return false
			}
		}
		return true
	}
	return false
}

func ruleOf(s symbol) *rule { return &rule{kind: ruleSymbol, sym: s} }
func repeat(r *rule) *rule  { return &rule{kind: ruleRepeat, subs: []*rule{r}} }
func seq(rs ...*rule) *rule { return &rule{kind: ruleSeq, subs: rs} }

// choice flattens nested choices and drops duplicate members.
func choice(rs ...*rule) *rule {
	var out []*rule
	var add func(*rule)
	add = func(r *rule) {
		if r.kind == ruleChoice {
			for _, s := range r.subs {
				add(s)
			}
			return
		}
		for _, have := range out {
			if have.equal(r) {
				return
			}
		}
		out = append(out, r)
	}
	for _, r := range rs {
		add(r)
	}
	return &rule{kind: ruleChoice, subs: out}
}

// annotate attaches metadata, folding it into an existing metadata node
// unless that node marks a token boundary.
func annotate(r *rule, f func(*metadata)) *rule {
	if r.kind == ruleMetadata && !r.meta.token {
		c := *r
		f(&c.meta)
		return &c
	}
	m := &rule{kind: ruleMetadata, subs: []*rule{r}}
	f(&m.meta)
	return m
}
