package ctogo

import (
	"encoding/json"
	"strconv"
	"strings"
)

// decl is a variable, function or enumeration constant.
type decl struct {
	name   string // in Go
	t      *ctype
	node   *node
	order  int // of a global in the file, 0 for a local
	enum   *enum
	value  int64 // of an enumeration constant
	body   *node // of a function
	params []*decl
	used   bool
}

type enum struct {
	t      *ctype
	consts []*decl
	used   bool
}

// tag registers a struct or enumeration.
func (g *gen) tag(n *node) {
	switch n.Kind {
	case "EnumDecl":
		e := &enum{t: &ctype{kind: integer, bits: 32}}
		next := int64(0)
		for _, c := range n.Inner {
			if c.Kind != "EnumConstantDecl" {
				continue
			}
			if len(c.Inner) > 0 {
				v, err := strconv.ParseInt(text(c.Inner[0]), 10, 64)
				if err != nil {
					fail("value of %s", c.Name)
				}
				next = v
			}
			d := &decl{name: goName(c.Name), t: i32, enum: e, value: next, order: g.nextOrder()}
			g.decls[c.ID] = d
			e.consts = append(e.consts, d)
			e.t.signed = e.t.signed || next < 0
			next++
		}
		g.enums = append(g.enums, e)
		g.tags[n.ID] = func() *ctype { return e.t }
		if n.Name != "" {
			g.typedefs["enum "+n.Name] = g.tags[n.ID]
		}
	case "RecordDecl":
		if n.Tag == "union" {
			fail("%s: unions are not supported", n.Name)
		}
		key := "struct " + n.Name
		r := g.records[key]
		if r == nil || n.Name == "" {
			r = new(record)
			g.all = append(g.all, r)
		}
		g.tags[n.ID] = func() *ctype { return &ctype{kind: structure, rec: r} }
		if n.Name != "" {
			g.records[key] = r
			g.typedefs[key] = g.tags[n.ID]
			r.name = g.typeName(n.Name)
		}
		for _, f := range n.Inner {
			switch f.Kind {
			case "EnumDecl", "RecordDecl":
				g.tag(f)
			case "FieldDecl":
				d := &field{name: goName(f.Name), t: g.typeOf(f)}
				r.fields = append(r.fields, d)
				g.fields[f.ID] = d
			}
		}
		if f := r.fields; len(f) >= 3 && f[0].name == "contents" && f[1].name == "size" && f[2].name == "capacity" {
			r.array = n.Name == "" && len(f) == 3
			r.embeds = !r.array
			f[0].name, f[1].name, f[2].name = "Contents", "Size", "Capacity"
			f[0].t.slice = true
		}
		if n.Name == "TSLexer" {
			r.name = "lr.Lexer"
			for _, f := range r.fields {
				f.name = lexerNames[f.name]
			}
		}
		if n.Name == "" {
			g.anonymous = g.tags[n.ID]
		}
	default:
		fail("%s", n.Kind)
	}
}

var lexerNames = map[string]string{
	"lookahead": "Lookahead", "result_symbol": "Token",
	"advance": "Advance", "mark_end": "MarkEnd", "get_column": "Column", "eof": "AtEOF",
}

func (g *gen) typedef(n *node) {
	t := func() *ctype { return g.parseType(n.Type.QualType) }
	if len(n.Inner) > 0 {
		in := n.Inner[0]
		for in.Kind == "ElaboratedType" && len(in.Inner) > 0 {
			in = in.Inner[0]
		}
		if in.Decl != nil && g.tags[in.Decl.ID] != nil {
			t = g.tags[in.Decl.ID]
			if u := t(); u.kind == structure && u.rec.name == "" && !u.rec.array {
				u.rec.name = g.typeName(n.Name)
			}
		}
	}
	g.typedefs[n.Name] = t
}

// typeOf makes the type of a declaration or expression.
func (g *gen) typeOf(n *node) *ctype {
	q := n.Type
	// Structs without any name are spelled by their position. The first use
	// follows the declaration.
	for _, s := range []string{q.QualType, q.Desugar} {
		if i := strings.Index(s, "(unnamed"); i >= 0 {
			s = strings.TrimPrefix(s[:i+strings.IndexByte(s[i:], ')')+1], "const ")
			if g.typedefs[s] == nil {
				g.typedefs[s] = g.anonymous
			}
		}
	}
	return g.parseType(q.QualType)
}

func (g *gen) nextOrder() int { g.order++; return g.order }

func (g *gen) global(n *node) {
	switch n.Kind {
	case "EnumDecl", "RecordDecl":
		g.tag(n)
	case "TypedefDecl":
		if !strings.HasPrefix(n.Name, "__") {
			g.typedef(n)
		}
	case "VarDecl":
		d := &decl{name: g.globalName(n.Name), t: g.typeOf(n), node: n, order: g.nextOrder()}
		g.decls[n.ID] = d
		if n.Init != "" {
			g.init(n.Inner[0], d.t)
		}
	case "FunctionDecl":
		if n.Name != "bsearch" || g.funcs[n.Name] == nil { // some scanners bring their own
			g.function(n)
		}
	case "EmptyDecl", "StaticAssertDecl":
	default:
		fail("%s", n.Kind)
	}
}

func (g *gen) function(n *node) {
	d := &decl{t: g.typeOf(n), node: n, order: g.nextOrder()}
	d.t.params = nil
	for _, p := range n.Inner {
		switch p.Kind {
		case "ParmVarDecl":
			v := &decl{name: g.localName(p.Name), t: g.typeOf(p), node: p}
			g.decls[p.ID] = v
			d.params = append(d.params, v)
			d.t.params = append(d.t.params, v.t)
		case "CompoundStmt":
			d.body = p
		}
	}
	if old := g.funcs[n.Name]; old != nil {
		unify(old.t.result, d.t.result)
		for i, p := range old.t.params {
			unify(p, d.t.params[i])
		}
		d.name = old.name
		if d.body == nil {
			g.decls[n.ID] = old
			return
		}
		// Calls through the prototype find the definition.
		*old = *d
		d = old
	} else {
		d.name = g.globalName(n.Name)
		g.funcs[n.Name] = d
	}
	g.decls[n.ID] = d
	if d.body != nil {
		g.result = d.t.result
		g.inferStmt(d.body)
	}
}

func (g *gen) inferStmt(n *node) {
	switch n.Kind {
	case "":
	case "DeclStmt":
		for _, c := range n.Inner {
			switch c.Kind {
			case "VarDecl":
				d := &decl{name: g.localName(c.Name), t: g.typeOf(c), node: c}
				if c.Name == "" || d.t.kind == function {
					fail("declaration of %s", c.Name)
				}
				g.decls[c.ID] = d
				if c.Init != "" {
					g.init(c.Inner[0], d.t)
				}
			case "TypedefDecl":
				g.typedef(c)
			case "StaticAssertDecl":
			default:
				g.tag(c)
			}
		}
	case "ReturnStmt":
		if len(n.Inner) > 0 {
			g.init(n.Inner[0], g.result)
		}
	case "CompoundStmt", "IfStmt", "ForStmt", "WhileStmt", "DoStmt", "SwitchStmt", "CaseStmt", "DefaultStmt",
		"LabelStmt", "BreakStmt", "ContinueStmt", "GotoStmt", "NullStmt":
		for _, c := range n.Inner {
			g.inferStmt(c)
		}
	default:
		g.typ(n)
	}
}

// init infers the types of a value stored in something of type t.
func (g *gen) init(n *node, t *ctype) {
	if n.Kind != "InitListExpr" {
		if u := g.typ(n); u.root().kind == pointer || t.root().kind == structure {
			unify(t, u)
		}
		return
	}
	n.t, t = t, t.root()
	switch t.kind {
	case structure:
		for i, c := range n.Inner {
			g.init(c, t.rec.fields[i].t)
		}
	case array:
		for _, c := range append(n.Filler, n.Inner...) {
			g.init(c, t.elem)
		}
	default:
		g.init(n.Inner[0], t)
	}
}

func (g *gen) typ(n *node) *ctype {
	if n.t == nil {
		if n.t = g.infer(n); n.t == nil {
			fail("no type for %s %s %s", n.Kind, n.Opcode, n.CastKind)
		}
	}
	return n.t
}

// indexed returns t after noting that it points into an array.
func indexed(t *ctype) *ctype {
	if r := t.root(); r.kind == pointer {
		r.slice = true
	}
	return t
}

func isPointer(t *ctype) bool { return t.root().kind == pointer }

func (g *gen) infer(n *node) *ctype {
	switch n.Kind {
	case "ParenExpr", "ConstantExpr":
		return g.typ(n.Inner[0])
	case "IntegerLiteral", "CharacterLiteral", "StringLiteral", "UnaryExprOrTypeTraitExpr", "ImplicitValueInitExpr":
		for _, c := range n.Inner {
			g.typ(c)
		}
		return g.typeOf(n)
	case "DeclRefExpr":
		d := g.decls[n.Ref.ID]
		if d == nil {
			fail("unknown name %s", n.Ref.Name)
		}
		return d.t
	case "MemberExpr":
		g.typ(n.Inner[0])
		return g.fields[n.Member].t
	case "ArraySubscriptExpr":
		g.typ(n.Inner[1])
		t := g.typ(n.Inner[0]).root()
		if t.kind != pointer {
			fail("index of %s", t)
		}
		return indexed(t).elem
	case "CompoundLiteralExpr":
		t := g.typeOf(n)
		g.init(n.Inner[0], t)
		return t
	case "UnaryOperator":
		t := g.typ(n.Inner[0])
		switch n.Opcode {
		case "&":
			return &ctype{kind: pointer, elem: t}
		case "*":
			return t.root().elem
		case "++", "--":
			if r := indexed(t).root(); r.kind == pointer && n.Opcode == "--" {
				r.cursor = true
			}
			return t
		}
		return g.typeOf(n)
	case "BinaryOperator", "CompoundAssignOperator":
		l, r := g.typ(n.Inner[0]), g.typ(n.Inner[1])
		switch n.Opcode {
		case "=":
			if isPointer(l) || l.root().kind == structure {
				unify(l, r)
			}
			return l
		case ",":
			return r
		case "+", "-", "+=", "-=":
			switch {
			case isPointer(l) && isPointer(r):
				indexed(l)
				unify(l, r)
			case isPointer(l) && n.Opcode[1:] == "=":
				indexed(l).root().cursor = l.root().cursor || n.Opcode == "-="
				return l
			case isPointer(l):
				return &ctype{kind: pointer, elem: indexed(l).root().elem, slice: true, cursor: n.Opcode == "-"}
			case isPointer(r):
				return &ctype{kind: pointer, elem: indexed(r).root().elem, slice: true}
			}
		case "==", "!=", "<", ">", "<=", ">=":
			if isPointer(l) && isPointer(r) {
				unify(l, r)
			}
		}
		return g.typeOf(n)
	case "ConditionalOperator":
		g.typ(n.Inner[0])
		l, r := g.typ(n.Inner[1]), g.typ(n.Inner[2])
		if isPointer(l) || l.root().kind == structure {
			unify(l, r)
			return l
		}
		return g.typeOf(n)
	case "ImplicitCastExpr", "CStyleCastExpr":
		t := g.typ(n.Inner[0])
		switch n.CastKind {
		case "LValueToRValue", "NoOp":
			return t
		case "NullToPointer":
			return &ctype{kind: pointer, elem: new(ctype)}
		case "ArrayToPointerDecay":
			return &ctype{kind: pointer, elem: t.root().elem, slice: true}
		case "FunctionToPointerDecay":
			return &ctype{kind: pointer, elem: t}
		case "BitCast":
			u := g.typeOf(n)
			a, b := t.root().elem.root(), u.elem.root()
			if a.kind == void || b.kind == void || a.kind == b.kind && (a.kind != integer || a.String() == b.String()) {
				unify(t, u)
				return t
			}
			indexed(t)
			return u
		}
		return g.typeOf(n)
	case "CallExpr":
		return g.inferCall(n)
	}
	fail("%s", n.Kind)
	return nil
}

func (g *gen) inferCall(n *node) *ctype {
	name := callee(n)
	for _, a := range n.Inner[1:] {
		if raw[name] {
			// The conversion to a void pointer says nothing about the type.
			a = object(a)
		}
		t := g.typ(a).root()
		if raw[name] && name != "free" && t.kind == pointer && (a.Kind != "UnaryOperator" || a.Opcode != "&" || a.Inner[0].Kind == "ArraySubscriptExpr") {
			switch t.elem.root().kind {
			case void, boolean, integer:
				t.slice = true
			}
		}
	}
	switch name {
	case "malloc", "calloc", "realloc":
		p := &ctype{kind: pointer, elem: new(ctype)}
		if name == "realloc" {
			unify(p, object(n.Inner[1]).t)
			indexed(p)
		}
		return p
	case "strchr", "memchr":
		if t := object(n.Inner[1]).t; t.root().elem.root().kind != array {
			return t
		}
		return g.typeOf(n)
	case "bsearch":
		return indexed(object(n.Inner[2]).t)
	case "array_extend_":
		t := object(n.Inner[3]).t.root().elem
		if t.root().kind == array {
			t = t.root().elem
		}
		if u := arrayElem(object(n.Inner[1])); u.root().kind == t.root().kind && t.root().kind != integer {
			unify(u, t)
		}
		return new(ctype)
	case "array_push_", "array_insert_":
		if t, v := arrayElem(object(n.Inner[1])), n.Inner[len(n.Inner)-1]; t.root().kind == structure || isPointer(t) {
			unify(t, g.typ(v))
		}
		return new(ctype)
	}
	t := g.typ(n.Inner[0]).root()
	if t.kind == pointer {
		t = t.elem.root()
	}
	if t.kind != function {
		fail("call of %s", t)
	}
	if !raw[name] {
		for i, p := range t.params {
			if isPointer(p) {
				unify(p, g.typ(n.Inner[1+i]))
			}
		}
	}
	return t.result
}

// raw are functions that take pointers to anything.
var raw = map[string]bool{
	"memcpy": true, "memmove": true, "memset": true, "memcmp": true, "strlen": true, "strcmp": true, "strncpy": true,
	"strncmp": true, "strnlen": true, "strcat": true, "strchr": true, "memchr": true, "realloc": true, "free": true, "bsearch": true,
	"array_init_": true, "array_delete_": true, "array_reserve_": true, "array_push_": true,
	"array_grow_by_": true, "array_erase_": true, "array_insert_": true, "array_extend_": true,
}

func arrayElem(n *node) *ctype {
	t := n.t.root().elem.root()
	if t.kind != structure || !t.rec.array && !t.rec.embeds {
		fail("array function on %s", t)
	}
	return t.rec.fields[0].t.root().elem
}

// callee returns the name of the function called, if it has one.
func callee(n *node) string {
	if f := strip(n.Inner[0]); f.Kind == "DeclRefExpr" && f.Ref.Kind == "FunctionDecl" {
		return f.Ref.Name
	}
	return ""
}

// object removes the conversions between pointer types from n.
func object(n *node) *node {
	for n.Kind == "ParenExpr" || (n.Kind == "ImplicitCastExpr" || n.Kind == "CStyleCastExpr") && (n.CastKind == "BitCast" || n.CastKind == "NoOp") {
		n = n.Inner[0]
	}
	return n
}

// text returns the value of a literal or constant expression.
func text(n *node) string {
	var s string
	if json.Unmarshal(n.Value, &s) == nil {
		return s
	}
	return string(n.Value)
}
