package ctogo

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// expr is an expression in Go.
type expr struct {
	s    string
	prec int    // of its operator: 6 for unary ones, 7 without any
	t    *ctype // in C
	b    bool   // a bool in Go, although C may say int
	c    bool   // a constant ...
	v    int64  // ... with this value in C
}

const primary = 7

func (e expr) at(prec int) string {
	if e.prec < prec {
		return "(" + e.s + ")"
	}
	return e.s
}

func literal(v int64, t *ctype) expr {
	e := expr{prec: primary, t: t, c: true, v: v}
	u := goValue(v, t)
	switch {
	case t.root().kind == boolean:
		e.s, e.b = strconv.FormatBool(v != 0), true
	case u < 0:
		e.s, e.prec = strconv.FormatInt(u, 10), 6
	case u > 1024:
		e.s = fmt.Sprintf("%#x", u)
	default:
		e.s = strconv.FormatInt(u, 10)
	}
	return e
}

// goValue is the value in Go of a constant of type t: chars are unsigned.
func goValue(v int64, t *ctype) int64 {
	if t.root().char {
		return v & 255
	}
	return v
}

func wrap(v int64, t *ctype) int64 {
	t = t.root()
	switch {
	case t.bits == 64:
		return v
	case t.signed:
		return v << (64 - t.bits) >> (64 - t.bits)
	}
	return v & (1<<t.bits - 1)
}

// boolean converts e as in the condition of an if.
func (e expr) boolean() expr {
	switch {
	case e.b:
	case e.c:
		v := int64(0)
		if e.v != 0 {
			v = 1
		}
		return literal(v, boolType)
	case isPointer(e.t):
		e.s, e.prec, e.b = e.at(3)+" != nil", 3, true
	default:
		e.s, e.prec, e.b = e.at(3)+" != 0", 3, true
	}
	e.t = boolType
	return e
}

func (e expr) not() expr {
	switch {
	case e.c:
		v := int64(0)
		if e.v == 0 {
			v = 1
		}
		return literal(v, boolType)
	case e.b:
		e.s, e.prec = "!"+e.at(6), 6
	case isPointer(e.t):
		e.s, e.prec = e.at(4)+" == nil", 3
	default:
		e.s, e.prec = e.at(4)+" == 0", 3
	}
	e.t, e.b = boolType, true
	return e
}

// to converts e to a value of type t.
func (e expr) to(t *ctype) expr {
	u := t.root()
	if u.kind == boolean {
		return e.boolean()
	}
	if u.kind != integer {
		return e
	}
	if e.c {
		v := wrap(e.v, t)
		if e.b || goValue(v, t) != goValue(e.v, e.t) {
			return literal(v, t)
		}
		e.v, e.t = v, t
		return e
	}
	if e.b {
		e = expr{s: "crt.Int(" + e.s + ")", prec: primary, t: i32}
	}
	from := e.t.root()
	if from.char && (u.bits > 8 || u.signed && !u.char) {
		e = expr{s: "int8(" + e.s + ")", prec: primary, t: scalars["signed char"]}
	}
	if e.t.String() != t.String() {
		e.s, e.prec = t.String()+"("+e.s+")", primary
	}
	e.t = t
	return e
}

// typed is to for contexts where Go would give a constant another type.
func (e expr) typed(t *ctype) string {
	if e = e.to(t); e.c && !e.b {
		return t.String() + "(" + e.s + ")"
	}
	return e.s
}

// value returns n converted to t.
func (g *gen) value(n *node, t *ctype) expr {
	if n.Kind == "InitListExpr" {
		return g.composite(n, t)
	}
	return g.expr(n).to(t)
}

func (g *gen) cond(n *node) expr { return g.expr(n).boolean() }

func (g *gen) expr(n *node) expr {
	e := expr{prec: primary, t: n.t}
	switch n.Kind {
	case "ParenExpr", "ConstantExpr":
		return g.expr(n.Inner[0])
	case "IntegerLiteral":
		v, err := strconv.ParseUint(text(n), 10, 64)
		if err != nil {
			fail("number %s", text(n))
		}
		return literal(int64(v), n.t)
	case "CharacterLiteral":
		v, _ := strconv.ParseInt(text(n), 10, 64)
		e = literal(v, n.t)
		if 0 < v && v < 0x7f {
			e.s = strconv.QuoteRune(rune(v))
		}
		return e
	case "UnaryExprOrTypeTraitExpr":
		var t *ctype
		if n.ArgType != nil {
			if t = new(ctype); !strings.Contains(n.ArgType.QualType, "(unnamed") {
				t = g.parseType(n.ArgType.QualType)
			}
		} else {
			t = n.Inner[0].t
		}
		if n.Name != "sizeof" {
			fail("%s", n.Name)
		}
		if t.root().kind == void && strings.Contains(n.ArgType.QualType, "(unnamed") {
			return literal(16, n.t) // sizeof(Array(T))
		}
		size, _ := t.size()
		return literal(int64(size), n.t)
	case "ImplicitValueInitExpr":
		return g.zero(n.t)
	case "CompoundLiteralExpr":
		return g.composite(n.Inner[0], n.t)
	case "DeclRefExpr":
		d := g.decls[n.Ref.ID]
		g.use(d)
		e.s = d.name
		if d.enum != nil {
			e.c, e.v = true, d.value
		}
	case "MemberExpr":
		in := n.Inner[0]
		if !n.Arrow {
			// (*p).f is p.f.
			if p := parens(in); p.Kind == "UnaryOperator" && p.Opcode == "*" && !p.Inner[0].t.root().slice {
				in = p.Inner[0]
			}
			e.s = g.expr(in).at(primary)
		} else if in.t.root().slice {
			e.s = g.expr(in).at(primary) + "[0]"
		} else if p := object(in); p.Kind == "UnaryOperator" && p.Opcode == "&" {
			e.s = g.expr(p.Inner[0]).at(primary)
		} else {
			e.s = g.expr(in).at(primary)
		}
		name := g.fields[n.Member].name
		if name == "" {
			fail("lexer field %s", n.Name)
		}
		e.s += "." + name
	case "ArraySubscriptExpr":
		e.s = g.array(n.Inner[0]) + "[" + g.index(n.Inner[1]) + "]"
	case "UnaryOperator":
		return g.unary(n)
	case "BinaryOperator":
		return g.binary(n)
	case "CompoundAssignOperator":
		l := g.expr(n.Inner[0])
		e.s = "crt.Assign(&" + l.at(6) + ", " + g.compound(n).typed(n.Inner[0].t) + ")"
	case "ConditionalOperator":
		return g.conditional(n)
	case "ImplicitCastExpr", "CStyleCastExpr":
		return g.cast(n)
	case "CallExpr":
		return g.call(n)
	default:
		fail("%s", n.Kind)
	}
	e.b = e.t.root().kind == boolean
	return e
}

func parens(n *node) *node {
	for n.Kind == "ParenExpr" {
		n = n.Inner[0]
	}
	return n
}

// array returns the operand of an index expression.
func (g *gen) array(n *node) string {
	n = object(n)
	if n.t.root().cursor {
		fail("index of a pointer that moves back")
	}
	if n.CastKind == "ArrayToPointerDecay" && parens(n.Inner[0]).Kind != "StringLiteral" {
		return g.expr(n.Inner[0]).at(primary)
	}
	return g.expr(n).at(primary)
}

func (g *gen) index(n *node) string {
	e := g.expr(n)
	if e.b {
		e = e.to(i32)
	}
	return e.s
}

func (g *gen) cast(n *node) expr {
	in := n.Inner[0]
	switch n.CastKind {
	case "LValueToRValue", "NoOp", "FunctionToPointerDecay":
		return g.expr(in)
	case "NullToPointer":
		return expr{s: "nil", prec: primary, t: n.t}
	case "ArrayToPointerDecay":
		if s := parens(in); s.Kind == "StringLiteral" {
			return expr{s: g.str(s), prec: primary, t: n.t}
		}
		return expr{s: g.expr(in).at(primary) + "[:]", prec: primary, t: n.t}
	case "BitCast":
		e := g.expr(in)
		if n.t.root() == in.t.root() {
			return e
		}
		if k := n.t.root().elem.root().kind; n.t.root().slice || k != integer && k != structure || in.t.root().elem.String() != "byte" {
			fail("cast from %s to %s", in.t, n.t)
		}
		return expr{s: "crt.At[" + n.t.root().elem.String() + "](" + e.s + ")", prec: primary, t: n.t}
	case "IntegralCast", "IntegralToBoolean", "PointerToBoolean", "BooleanToSignedIntegral":
		e := g.expr(in)
		if e.b && !e.c && n.t.root().kind == integer {
			e.t = n.t // stays a bool until a number is needed
			return e
		}
		return e.to(n.t)
	}
	fail("cast %s", n.CastKind)
	return expr{}
}

func (g *gen) unary(n *node) expr {
	in := n.Inner[0]
	e := expr{prec: 6, t: n.t}
	switch n.Opcode {
	case "&":
		in = parens(in)
		if in.Kind == "UnaryOperator" && in.Opcode == "*" {
			return g.expr(in.Inner[0])
		}
		if in.t.root().kind == function {
			return g.expr(in)
		}
		if !n.t.root().slice {
			e.s = "&" + g.expr(in).at(primary)
			return e
		}
		e.prec = primary
		if in.Kind == "ArraySubscriptExpr" {
			e.s = g.array(in.Inner[0]) + "[" + g.index(in.Inner[1]) + ":]"
		} else {
			e.s = "crt.Ref(&" + g.expr(in).at(primary) + ")"
		}
		return e
	case "*":
		if p := parens(in); p.Kind == "UnaryOperator" && p.Opcode == "&" && !p.t.root().slice {
			return g.expr(p.Inner[0])
		}
		p := g.expr(in)
		if n.t.root().kind == function {
			return p
		}
		if in.t.root().cursor {
			e.s = "*" + p.at(primary) + ".At()"
		} else if in.t.root().slice {
			e.s, e.prec = p.at(primary)+"[0]", primary
		} else {
			e.s = "*" + p.at(6)
		}
		e.b = n.t.root().kind == boolean
		return e
	case "!":
		return g.expr(in).not()
	case "+":
		return g.expr(in).to(n.t)
	case "-", "~":
		x := g.expr(in).to(n.t)
		op := "-"
		v := -x.v
		if n.Opcode == "~" {
			op, v = "^", ^x.v
		}
		if x.c {
			if w := wrap(v, n.t); w != v {
				return literal(w, n.t)
			}
		}
		return expr{s: op + x.at(6), prec: 6, t: n.t, c: x.c, v: v}
	case "++", "--":
		x := g.expr(in)
		if g.postponed[n] {
			return x
		}
		if n.t.root().cursor && n.Postfix {
			return expr{s: x.at(primary) + map[string]string{"++": ".PostInc()", "--": ".PostDec()"}[n.Opcode], prec: primary, t: n.t}
		}
		if n.t.root().slice && !n.t.root().cursor && n.Opcode == "++" {
			name := "crt.Next(&"
			if !n.Postfix {
				name = "crt.Skip(&"
			}
			return expr{s: name + x.at(primary) + ")", prec: primary, t: n.t}
		}
		if n.t.root().kind != integer {
			fail("value of %s on %s", n.Opcode, n.t)
		}
		name := map[string]string{"++": "Inc", "--": "Dec"}[n.Opcode]
		if n.Postfix {
			name = "crt.Post" + name
		} else {
			name = "crt.Pre" + name
		}
		return expr{s: name + "(&" + x.at(primary) + ")", prec: primary, t: n.t}
	}
	fail("operator %s", n.Opcode)
	return expr{}
}

var precedence = map[string]int{
	"*": 5, "/": 5, "%": 5, "<<": 5, ">>": 5, "&": 5, "+": 4, "-": 4, "|": 4, "^": 4,
	"==": 3, "!=": 3, "<": 3, "<=": 3, ">": 3, ">=": 3, "&&": 2, "||": 1,
}

func (g *gen) binary(n *node) expr {
	a, b := n.Inner[0], n.Inner[1]
	op, prec := n.Opcode, precedence[n.Opcode]
	switch op {
	case "=":
		return expr{s: "crt.Assign(&" + g.expr(a).at(primary) + ", " + g.value(b, a.t).typed(a.t) + ")", prec: primary, t: n.t,
			b: a.t.root().kind == boolean}
	case "&&", "||":
		x, y := g.cond(a).at(prec), g.cond(b).at(prec+1)
		if pure(b) && !strings.Contains(x, "(") && slices.Contains(strings.Split(x, " "+op+" "), y) {
			return expr{s: x, prec: prec, t: n.t, b: true} // go vet rejects x || x
		}
		return expr{s: x + " " + op + " " + y, prec: prec, t: n.t, b: true}
	case "==", "!=", "<", "<=", ">", ">=":
		x, y := g.expr(a), g.expr(b)
		e := expr{prec: prec, t: n.t, b: true}
		switch {
		case isPointer(a.t) && x.s != "nil" && y.s != "nil" && a.t.root().slice && !a.t.root().cursor:
			if op != "==" && op != "!=" {
				fail("order of pointers")
			}
			e.s, e.prec = "crt.Same("+x.s+", "+y.s+")", primary
			if op == "!=" {
				e.s, e.prec = "!"+e.s, 6
			}
			return e
		case isPointer(a.t) && a.t.root().cursor:
			e.s = x.at(primary) + ".I " + op + " " + y.at(primary) + ".I"
			return e
		case isPointer(a.t):
		case (op == "==" || op == "!=") && (x.b && y.b || x.b && y.c && y.v>>1 == 0 || y.b && x.c && x.v>>1 == 0):
			x, y = x.boolean(), y.boolean()
		default:
			x, y = x.to(a.t), y.to(b.t)
		}
		e.s = x.at(prec+1) + " " + op + " " + y.at(prec+1)
		return e
	case "&", "|":
		if x, y := g.expr(a), g.expr(b); x.b && y.b && pure(b) {
			op += op
			prec = precedence[op]
			return expr{s: x.at(prec) + " " + op + " " + y.at(prec+1), prec: prec, t: n.t, b: true}
		}
	case "+", "-":
		switch {
		case isPointer(a.t) && isPointer(b.t):
			return expr{s: "int64(cap(" + g.expr(b).s + ") - cap(" + g.expr(a).s + "))", prec: primary, t: n.t}
		case isPointer(a.t) || isPointer(b.t):
			base, offset := g.offset(n)
			e := expr{prec: primary, t: n.t}
			switch from := base.t.root().cursor; {
			case !n.t.root().cursor && !from:
				e.s = g.array(base) + "[" + offset + ":]"
			case n.t.root().cursor && !from:
				e.s = n.t.String() + "{Array: " + g.expr(base).s + ", I: " + offset + "}"
			default:
				fail("sum with a pointer that moves back")
			}
			return e
		}
	}
	return arithmetic(op, g.expr(a), g.expr(b), n.t)
}

// offset splits a sum with a pointer into the pointer and an index.
func (g *gen) offset(n *node) (base *node, index string) {
	n = object(n)
	if n.Kind != "BinaryOperator" {
		return n, ""
	}
	p, i := n.Inner[0], n.Inner[1]
	if !isPointer(p.t) {
		p, i = i, p
	}
	base, index = g.offset(p)
	x := g.expr(i)
	if !n.t.root().cursor && index == "" {
		return base, g.index(i)
	}
	if !x.c {
		x = expr{s: "int(" + x.s + ")", prec: primary}
	}
	if index == "" && n.Opcode == "-" {
		return base, "-" + x.at(6)
	} else if index == "" {
		return base, x.s
	}
	if !strings.HasPrefix(index, "int(") {
		index = "int(" + index + ")"
	}
	return base, index + " " + n.Opcode + " " + x.at(5)
}

// arithmetic returns the operation on x and y in the type t.
func arithmetic(op string, x, y expr, t *ctype) expr {
	prec := precedence[op]
	if prec < 4 {
		fail("operator %s", op)
	}
	x = x.to(t)
	shift := op == "<<" || op == ">>"
	if !shift {
		y = y.to(t)
	} else if y.b {
		y = y.to(i32)
	}
	if y.c && y.v == 1 && (op == "*" || op == "/") {
		return x
	}
	e := expr{s: x.at(prec) + " " + op + " " + y.at(prec+1), prec: prec, t: t}
	if !x.c || !y.c {
		if shift && x.c {
			e.s = x.typed(t) + " " + op + " " + y.at(prec+1)
		}
		return e
	}
	e.c = true
	switch op {
	case "+":
		e.v = x.v + y.v
	case "-":
		e.v = x.v - y.v
	case "*":
		e.v = x.v * y.v
	case "/", "%":
		if y.v == 0 || !t.root().signed && x.v < 0 {
			fail("constant division")
		}
		if e.v = x.v / y.v; op == "%" {
			e.v = x.v % y.v
		}
	case "<<":
		e.v = x.v << y.v
	case ">>":
		e.v = x.v >> y.v
	case "&":
		e.v = x.v & y.v
	case "|":
		e.v = x.v | y.v
	case "^":
		e.v = x.v ^ y.v
	}
	if w := wrap(e.v, t); w != e.v || !strings.ContainsFunc(e.s, unicode.IsLetter) {
		return literal(w, t)
	}
	return e
}

// compound returns the value that a compound assignment stores.
func (g *gen) compound(n *node) expr {
	t := i32
	if n.Compute != nil {
		t = g.parseType(n.Compute.QualType)
	}
	op := strings.TrimSuffix(n.Opcode, "=")
	x, y := g.expr(n.Inner[0]), g.expr(n.Inner[1])
	if isPointer(n.t) {
		if op != "+" {
			fail("pointer moves back")
		}
		x.s += "[" + y.s + ":]"
		return x
	}
	return arithmetic(op, x, y, t).to(n.Inner[0].t)
}

func (g *gen) conditional(n *node) expr {
	c, a, b := g.cond(n.Inner[0]), n.Inner[1], n.Inner[2]
	if c.c {
		if c.v != 0 {
			return g.expr(a).to(n.t)
		}
		return g.expr(b).to(n.t)
	}
	x, y := g.expr(a), g.expr(b)
	if (x.b || y.b) && (x.b || x.c) && (y.b || y.c) && n.t.root().kind != pointer && pure(n.Inner[0]) {
		x, y = x.boolean(), y.boolean()
		no := g.expr(n.Inner[0]).not()
		return expr{s: c.at(2) + " && " + x.at(3) + " || " + no.at(2) + " && " + y.at(3), prec: 1, t: n.t, b: true}
	}
	x, y = x.to(n.t), y.to(n.t)
	if simple(a) && simple(b) {
		return expr{s: "crt.If[" + n.t.String() + "](" + c.s + ", " + x.s + ", " + y.s + ")", prec: primary, t: n.t,
			b: n.t.root().kind == boolean}
	}
	return expr{s: fmt.Sprintf("func() %s {\nif %s {\nreturn %s\n}\nreturn %s\n}()", n.t, c.s, x.s, y.s), prec: primary, t: n.t,
		b: n.t.root().kind == boolean}
}

// simple reports whether n may be evaluated even if C would not.
func simple(n *node) bool {
	ok := pure(n)
	walk(n, func(n *node) {
		switch n.Kind {
		case "ArraySubscriptExpr", "MemberExpr":
			ok = false
		case "UnaryOperator":
			ok = ok && n.Opcode != "*"
		case "BinaryOperator":
			ok = ok && n.Opcode != "/" && n.Opcode != "%"
		}
	})
	return ok
}

func (g *gen) zero(t *ctype) expr {
	switch t.root().kind {
	case boolean, integer:
		return literal(0, t)
	case pointer:
		return expr{s: "nil", prec: primary, t: t}
	}
	return expr{s: t.String() + "{}", prec: primary, t: t}
}

func isZero(e expr) bool { return e.c && e.v == 0 || e.s == "nil" || strings.HasSuffix(e.s, "]{}") }

func (g *gen) composite(n *node, t *ctype) expr {
	r := t.root()
	if n.Kind != "InitListExpr" {
		return g.value(n, t)
	}
	if r.kind != structure && r.kind != array {
		return g.value(n.Inner[0], t)
	}
	var b strings.Builder
	b.WriteString(t.String() + "{")
	if r.kind == structure {
		for i, c := range n.Inner {
			f := r.rec.fields[i]
			if v := g.element(c, f.t); !isZero(v) && c.Kind != "ImplicitValueInitExpr" {
				if r.rec.embeds && i < 3 {
					fail("literal of an array with contents")
				}
				b.WriteString(f.name + ": " + v.s + ", ")
			}
		}
	} else {
		elems := n.Inner
		if len(n.Filler) > 0 {
			elems = n.Filler[1:]
		}
		lines := r.elem.root().kind != integer && r.elem.root().kind != boolean
		for i, c := range elems {
			if lines || i%16 == 0 && len(elems) > 16 {
				b.WriteString("\n")
			}
			// The type of an element is implied.
			s := g.element(c, r.elem).s
			if t := r.elem.String(); strings.HasPrefix(s, t+"{") {
				s = s[len(t):]
			}
			b.WriteString(s + ",")
		}
		if lines {
			b.WriteString("\n")
		}
	}
	return expr{s: strings.TrimSuffix(b.String(), ", ") + "}", prec: primary, t: t}
}

// element returns a part of a composite literal.
func (g *gen) element(n *node, t *ctype) expr {
	if s := parens(n); s.Kind == "StringLiteral" && t.root().kind == array {
		var b strings.Builder
		b.WriteString(t.String() + "{")
		for i, c := range []byte(unquote(s)) {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(strconv.QuoteRune(rune(c)))
		}
		return expr{s: b.String() + "}", prec: primary, t: t}
	}
	return g.value(n, t)
}

func unquote(n *node) string {
	s, err := strconv.Unquote(text(n))
	if err != nil {
		fail("string %s", text(n))
	}
	return s
}

// str returns the variable for a string literal.
func (g *gen) str(n *node) string {
	s := unquote(n)
	if g.strings[s] == "" {
		g.strings[s] = "str" + strconv.Itoa(len(g.stringList))
		g.stringList = append(g.stringList, s)
	}
	return g.strings[s]
}

// receiver returns the array that a function of array.h is called on.
func (g *gen) receiver(n *node) string {
	n = object(n)
	if n.Kind == "UnaryOperator" && n.Opcode == "&" {
		return g.expr(n.Inner[0]).at(primary)
	}
	return g.expr(n).at(primary)
}

// memory returns an argument of a function on raw memory.
func (g *gen) memory(n *node) string {
	n = object(n)
	if n.Kind == "UnaryOperator" && n.Opcode == "&" && n.Inner[0].t.root().kind == array {
		return g.expr(n.Inner[0]).at(primary) + "[:]"
	}
	if e := g.expr(n); n.t.root().slice {
		return e.s
	} else {
		return "crt.Ref(" + e.s + ")"
	}
}

var wctype = map[string]string{
	"iswspace": "crt.IsSpace", "iswalpha": "crt.IsAlpha", "iswdigit": "crt.IsDigit", "isdigit": "crt.IsDigit", "iswalnum": "crt.IsAlnum",
	"iswblank": "crt.IsBlank", "iswcntrl": "crt.IsCntrl", "iswlower": "crt.IsLower", "iswpunct": "crt.IsPunct", "iswupper": "crt.IsUpper",
	"iswxdigit": "crt.IsXDigit", "isblank": "crt.IsBlank", "isxdigit": "crt.IsXDigit",
	"isalnum": "crt.ASCII(crt.IsAlnum, ", "isalpha": "crt.ASCII(crt.IsAlpha, ", "islower": "crt.ASCII(crt.IsLower, ",
	"ispunct": "crt.ASCII(crt.IsPunct, ", "isspace": "crt.ASCII(crt.IsSpace, ", "isupper": "crt.ASCII(crt.IsUpper, ",
}

// bytewise are functions on raw memory. A letter tells how to pass each
// argument: m for memory, i for int, u for size_t.
var bytewise = map[string]struct{ name, args string }{
	"memcpy": {"crt.Memcpy", "mmu"}, "memmove": {"crt.Memcpy", "mmu"}, "memset": {"crt.Memset", "miu"},
	"memcmp": {"crt.Memcmp", "mmu"}, "memchr": {"crt.Memchr", "miu"},
	"strlen": {"crt.Strlen", "m"}, "strnlen": {"crt.Strnlen", "mu"}, "strcmp": {"crt.Strcmp", "mm"},
	"strncmp": {"crt.Strncmp", "mmu"}, "strncpy": {"crt.Strncpy", "mmu"}, "strcat": {"crt.Strcat", "mm"},
	"strchr": {"crt.Strchr", "mi"},
}

func (g *gen) call(n *node) expr {
	e := expr{prec: primary, t: n.t}
	name, args := callee(n), n.Inner[1:]
	if f := strip(n.Inner[0]); f.Kind == "MemberExpr" && f.Inner[0].t.root().elem != nil && f.Inner[0].t.root().elem.root().rec.name == "lr.Lexer" {
		if f.Name == "is_at_included_range_start" {
			return literal(0, boolType) // the engine parses the whole text
		}
		args = args[1:]
	}
	if f := wctype[name]; f != "" {
		a := args[0]
		if a.CastKind == "IntegralCast" && a.Inner[0].t.root().kind == integer && a.Inner[0].t.root().bits == 32 {
			a = a.Inner[0]
		}
		if !strings.HasSuffix(f, " ") {
			f += "("
		}
		e.s, e.b = f+g.value(a, i32).s+")", true
		return e
	}
	if f, ok := bytewise[name]; ok {
		list := make([]string, len(args))
		for i, a := range args {
			switch f.args[i] {
			case 'm':
				list[i] = g.memory(a)
			case 'i':
				list[i] = g.value(a, i32).s
			case 'u':
				list[i] = g.value(a, u64).s
			}
		}
		e.s = f.name + "(" + strings.Join(list, ", ") + ")"
		return e
	}
	switch name {
	case "bsearch":
		// The elements that the arguments count and measure are those of the array.
		e.s = "crt.Bsearch(" + g.expr(object(args[0])).s + ", " + g.memory(args[1]) + ", " + g.value(args[2], u64).s + ", " + g.expr(args[4]).s + ")"
		return e
	case "abort", "exit":
		e.s = `panic("` + name + `")`
		return e
	case "toupper", "tolower":
		e.s = "int32(crt.To" + map[string]string{"toupper": "Upper", "tolower": "Lower"}[name] + "(uint32(" + g.value(args[0], i32).s + ")))"
		return e
	case "towupper":
		e.s = "crt.ToUpper(" + g.value(args[0], u32).s + ")"
		return e
	case "towlower":
		e.s = "crt.ToLower(" + g.value(args[0], u32).s + ")"
		return e
	case "malloc", "calloc", "realloc":
		size, _ := n.t.root().elem.size()
		bytes := g.value(args[len(args)-1], u64)
		if name == "calloc" {
			bytes = arithmetic("*", g.expr(args[0]), bytes, u64)
		}
		if !n.t.root().slice {
			if !bytes.c || bytes.v != int64(size) {
				fail("allocation of %s for one %s", bytes.s, n.t.root().elem)
			}
			e.s = "new(" + n.t.root().elem.String() + ")"
			return e
		}
		count := bytes
		if size != 1 {
			count = arithmetic("/", bytes, literal(int64(size), u64), u64)
		}
		if name == "realloc" {
			e.s = "crt.Realloc(" + g.memory(args[0]) + ", " + count.typed(u64) + ")"
		} else {
			e.s = "make(" + n.t.String() + ", " + count.s + ")"
		}
		return e
	case "array_init_":
		e.s = g.receiver(args[0]) + ".Init()"
		return e
	case "array_delete_":
		e.s = g.receiver(args[0]) + ".Delete()"
		return e
	case "array_reserve_":
		e.s = g.receiver(args[0]) + ".Reserve(" + g.value(args[1], u32).s + ")"
		return e
	case "array_grow_by_", "array_erase_":
		e.s = g.receiver(args[0]) + map[string]string{"array_grow_by_": ".Grow(", "array_erase_": ".Erase("}[name] + g.value(args[1], u32).s + ")"
		return e
	case "array_extend_":
		if t, p := arrayElem(object(args[0])), object(args[2]).t.root().elem; t.root() != p.root() && t.String() != p.String() {
			e.s = "crt.ExtendRaw(&" + g.receiver(args[0]) + ", " + g.value(args[1], u32).s + ", " + g.memory(args[2]) + ")"
			return e
		}
		e.s = g.receiver(args[0]) + ".Extend(" + g.value(args[1], u32).s + ", " + g.memory(args[2]) + ")"
		return e
	case "array_push_", "array_insert_":
		v := args[len(args)-1]
		if v.Kind == "ImplicitCastExpr" && v.CastKind == "IntegralCast" {
			v = v.Inner[0] // promotion of a variadic argument
		}
		e.s = g.receiver(args[0]) + ".Push("
		if name == "array_insert_" {
			e.s = g.receiver(args[0]) + ".Insert(" + g.value(args[1], u32).s + ", "
		}
		e.s += g.value(v, arrayElem(object(args[0]))).s + ")"
		return e
	}
	t := n.Inner[0].t.root()
	if t.kind == pointer {
		t = t.elem.root()
	}
	params := t.params
	if len(params) > len(args) {
		params = params[len(params)-len(args):] // without the lexer
	}
	args = args[:len(params)] // without those of a variadic debugging function
	list := make([]string, len(args))
	for i, a := range args {
		list[i] = g.value(a, params[i]).s
	}
	e.s = g.expr(n.Inner[0]).at(primary) + "(" + strings.Join(list, ", ") + ")"
	e.b = e.t.root().kind == boolean
	return e
}
