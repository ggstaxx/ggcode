package ctogo

import (
	"fmt"
	"slices"
	"strings"
)

func (g *gen) p(format string, args ...any) { fmt.Fprintf(&g.out, format+"\n", args...) }

func (g *gen) body(d *decl) {
	g.result, g.hoist, g.gotos = d.t.result, false, map[string]bool{}
	walk(d.body, func(n *node) {
		switch n.Kind {
		case "GotoStmt":
			g.gotos[n.Label] = true
		case "LabelStmt":
			g.labels[n.DeclID] = goName(n.Name)
		}
	})
	params := make([]string, len(d.params))
	for i, p := range d.params {
		params[i] = p.name + " " + p.t.String()
	}
	result := ""
	if d.t.result.root().kind != void {
		result = d.t.result.String()
	}
	g.p("func %s(%s) %s {", d.name, strings.Join(params, ", "), result)
	if len(g.gotos) > 0 {
		// Go does not jump over declarations.
		g.hoist = true
		names := map[string]int{}
		walk(d.body, func(n *node) {
			if n.Kind != "VarDecl" {
				return
			}
			v := g.decls[n.ID]
			if names[v.name]++; names[v.name] > 1 {
				v.name += fmt.Sprint(names[v.name])
			}
			g.p("var %s %s", v.name, v.t)
			g.p("\x00%s\x00", n.ID)
		})
	}
	g.list(d.body.Inner)
	if result != "" && !ends(d.body) {
		g.p("return %s", g.zero(d.t.result).s)
	}
	g.p("}\n")
}

// list writes statements up to the first that cannot be reached.
func (g *gen) list(stmts []*node) {
	dead := false
	for _, n := range stmts {
		if n.Kind == "LabelStmt" && g.gotos[n.DeclID] {
			dead = false
		}
		if !dead {
			g.stmt(n)
		}
		dead = dead || leaves(n)
	}
}

func (g *gen) block(n *node) {
	if n.Kind == "CompoundStmt" {
		g.list(n.Inner)
	} else {
		g.stmt(n)
	}
}

func (g *gen) stmt(n *node) {
	switch n.Kind {
	case "NullStmt":
	case "CompoundStmt":
		g.p("{")
		g.list(n.Inner)
		g.p("}")
	case "DeclStmt":
		for _, c := range n.Inner {
			if c.Kind == "VarDecl" {
				g.local(c)
			}
		}
	case "ReturnStmt":
		if len(n.Inner) == 0 {
			g.p("return")
			return
		}
		g.choose(n.Inner[0], g.result, "return %s")
	case "IfStmt":
		g.ifStmt(n)
	case "ForStmt":
		g.forStmt(n)
	case "WhileStmt":
		g.loop("", n.Inner[0], "", n.Inner[1])
	case "DoStmt":
		g.p("for again := true; again; again = %s {", g.cond(n.Inner[1]).s)
		g.block(n.Inner[0])
		g.p("}")
	case "SwitchStmt":
		g.switchStmt(n)
	case "BreakStmt":
		g.p("break")
	case "ContinueStmt":
		g.p("continue")
	case "GotoStmt":
		g.p("goto %s", g.labels[n.Label])
	case "LabelStmt":
		if g.gotos[n.DeclID] {
			g.p("%s:", g.labels[n.DeclID])
		}
		g.stmt(n.Inner[0])
	case "CaseStmt", "DefaultStmt":
		fail("case inside another statement")
	default:
		g.exprStmt(n)
	}
}

func (g *gen) local(n *node) {
	d := g.decls[n.ID]
	if n.Init == "" {
		if !g.hoist {
			g.p("var %s %s", d.name, d.t)
			g.p("\x00%s\x00", n.ID)
		}
		return
	}
	in := n.Inner[0]
	after := g.postpone(in)
	defer after()
	if parens(in).Kind == "StringLiteral" && g.hoist {
		g.p("%s = %s", d.name, g.element(in, d.t).s)
		return
	}
	if g.hoist {
		g.choose(in, d.t, d.name+" = %s")
		return
	}
	if parens(in).Kind == "ConditionalOperator" && !simple(in) || strip(in).Kind == "ConditionalOperator" && !simple(in) && !isBool(d.t) {
		g.p("var %s %s", d.name, d.t)
		g.choose(in, d.t, d.name+" = %s")
	} else if v := g.element(in, d.t); isZero(v) && !v.b {
		g.p("var %s %s", d.name, d.t)
	} else {
		g.p("%s := %s", d.name, v.typed(d.t))
	}
	g.p("\x00%s\x00", n.ID)
}

func isBool(t *ctype) bool { return t.root().kind == boolean }

// choose writes a statement that uses the value of n, as one for each
// outcome of c ? a : b.
func (g *gen) choose(n *node, t *ctype, format string) {
	c := n
	for c.Kind == "ParenExpr" || c.Kind == "ImplicitCastExpr" && (c.CastKind == "IntegralCast" || c.CastKind == "IntegralToBoolean") {
		c = c.Inner[0]
	}
	if c.Kind != "ConditionalOperator" {
		var d *decl
		if ref := strip(n); ref.Kind == "DeclRefExpr" {
			d = g.decls[ref.Ref.ID]
		}
		wasUsed := d == nil || d.used
		val := g.value(n, t).s
		if lhs, ok := strings.CutSuffix(format, " = %s"); ok && strings.ReplaceAll(lhs, "%%", "%") == val && pure(n) {
			if d != nil && !wasUsed {
				d.used = false
			}
			return
		}
		g.p(format, val)
		return
	}
	g.p("if %s {", g.cond(c.Inner[0]).s)
	g.choose(c.Inner[1], t, format)
	if format == "return %s" {
		g.p("}")
		g.choose(c.Inner[2], t, format)
		return
	}
	elsePos := g.out.Len()
	g.p("} else {")
	bodyPos := g.out.Len()
	g.choose(c.Inner[2], t, format)
	if g.out.Len() == bodyPos {
		s := g.out.String()[:elsePos]
		g.out.Reset()
		g.out.WriteString(s)
	}
	g.p("}")
}

func (g *gen) ifStmt(n *node) {
	var unused []*decl
	walk(n.Inner[0], func(n *node) {
		if n.Kind == "DeclRefExpr" {
			if d := g.decls[n.Ref.ID]; !d.used {
				unused = append(unused, d)
			}
		}
	})
	c := g.cond(n.Inner[0])
	if c.c {
		if c.v != 0 {
			g.stmt(n.Inner[1])
		} else if n.HasElse {
			g.stmt(n.Inner[2])
		}
		return
	}
	before := g.out.String()
	g.p("if %s {", c.s)
	head := g.out.Len()
	g.block(n.Inner[1])
	switch {
	case !n.HasElse && g.out.Len() == head && pure(n.Inner[0]) && !strings.HasSuffix(before, "else "):
		// Only a call of free is left out.
		g.out.Reset()
		g.out.WriteString(before)
		for _, d := range unused {
			d.used = d.used && d.order > 0
		}
	case !n.HasElse:
		g.p("}")
	case n.Inner[2].Kind == "IfStmt":
		g.out.WriteString("} else ")
		g.ifStmt(n.Inner[2])
	default:
		g.p("} else {")
		g.block(n.Inner[2])
		g.p("}")
	}
}

func (g *gen) forStmt(n *node) {
	init, cond, inc, body := n.Inner[0], n.Inner[2], n.Inner[3], n.Inner[4]
	first := ""
	if init.Kind == "DeclStmt" && len(init.Inner) == 1 && init.Inner[0].Init != "" && !g.hoist {
		v := init.Inner[0]
		d := g.decls[v.ID]
		first = d.name + " := " + g.value(v.Inner[0], d.t).typed(d.t)
	} else if init.Kind == "DeclStmt" {
		g.p("{")
		g.stmt(init)
		defer g.p("}")
	} else if init.Kind != "" {
		first = g.simple(init)
	}
	next := ""
	if inc.Kind != "" {
		next = g.simple(inc)
	}
	g.loop(first, cond, next, body)
}

func (g *gen) loop(init string, cond *node, next string, body *node) {
	c := ""
	if cond.Kind != "" {
		if e := g.cond(cond); !e.c || e.v == 0 {
			c = e.s
		}
	}
	if init == "" && next == "" {
		g.p("for %s {", c)
	} else {
		g.p("for %s; %s; %s {", init, c, next)
	}
	g.block(body)
	g.p("}")
}

// simple returns an expression statement as one simple statement.
func (g *gen) simple(n *node) string {
	save := g.out
	g.out = strings.Builder{}
	var parts []*node
	for n = parens(n); n.Kind == "BinaryOperator" && n.Opcode == ","; n = parens(n.Inner[0]) {
		parts = append(parts, parens(n.Inner[1]))
	}
	parts = append(parts, n)
	var left, right []string
	for _, p := range slices.Backward(parts) {
		if len(parts) > 1 {
			if p.Kind != "UnaryOperator" || p.Opcode != "++" && p.Opcode != "--" || p.t.root().cursor {
				fail("comma expression")
			}
			x := g.expr(p.Inner[0]).s
			left = append(left, x)
			if isPointer(p.t) {
				right = append(right, x+"[1:]")
			} else {
				right = append(right, x+p.Opcode[:1]+"1")
			}
		} else {
			g.exprStmt(p)
		}
	}
	s := strings.TrimSpace(g.out.String())
	g.out = save
	if len(parts) > 1 {
		return strings.Join(left, ", ") + " = " + strings.Join(right, ", ")
	}
	if strings.Contains(s, "\n") {
		fail("statement in the head of a loop")
	}
	return s
}

// postpone finds each i++ in an expression that uses i only there and that
// always evaluates it, so that it can follow as a statement of its own.
func (g *gen) postpone(n *node) func() {
	uses := map[string]int{}
	var incs []*node
	var find func(n *node, always bool)
	find = func(n *node, always bool) {
		switch {
		case n.Kind == "DeclRefExpr":
			uses[n.Ref.ID]++
		case always && n.Kind == "UnaryOperator" && n.Postfix && n.t.root().kind == integer && parens(n.Inner[0]).Kind == "DeclRefExpr":
			incs = append(incs, n)
		}
		for i, c := range n.Inner {
			find(c, always && (i == 0 || n.Kind != "ConditionalOperator" && n.Opcode != "&&" && n.Opcode != "||"))
		}
	}
	find(n, true)
	kept := incs[:0]
	for _, n := range incs {
		if uses[parens(n.Inner[0]).Ref.ID] == 1 {
			g.postponed[n] = true
			kept = append(kept, n)
		}
	}
	return func() {
		for _, n := range kept {
			g.p("%s%s", g.expr(n.Inner[0]).s, n.Opcode)
		}
	}
}

func (g *gen) exprStmt(n *node) {
	for n.Kind == "ParenExpr" || n.CastKind == "ToVoid" {
		n = n.Inner[0]
	}
	if n.Kind == "UnaryOperator" && (n.Opcode == "++" || n.Opcode == "--") {
		x := g.expr(n.Inner[0])
		if n.t.root().cursor {
			g.p("%s.I%s", x.at(primary), n.Opcode)
		} else if isPointer(n.t) {
			g.p("%s = %s[1:]", x.s, x.at(primary))
		} else {
			g.p("%s%s", x.s, n.Opcode)
		}
		return
	}
	defer g.postpone(n)()
	switch n.Kind {
	case "BinaryOperator":
		switch n.Opcode {
		case "=":
			l := n.Inner[0]
			if r := object(n.Inner[1]); r.Kind == "BinaryOperator" && r.Opcode == "=" && pure(r.Inner[0]) {
				g.exprStmt(r)
				g.p("%s = %s", g.target(l), g.expr(r.Inner[0]).to(l.t).s)
				return
			}
			g.choose(n.Inner[1], l.t, strings.ReplaceAll(g.target(l), "%", "%%")+" = %s")
			return
		case ",":
			g.exprStmt(n.Inner[0])
			g.exprStmt(n.Inner[1])
			return
		}
	case "CompoundAssignOperator":
		l, op := n.Inner[0], n.Opcode
		if l.t.root().cursor {
			g.p("%s.I %s int(%s)", g.expr(l).at(primary), op, g.index(n.Inner[1]))
			return
		}
		switch op {
		case "+=", "-=", "*=", "&=", "|=", "^=":
			if l.t.root().kind == integer {
				// The low bits do not depend on the width of the operation.
				r := n.Inner[1]
				if r.Kind == "ImplicitCastExpr" && r.CastKind == "IntegralCast" && r.Inner[0].t.root().kind == integer {
					r = r.Inner[0]
				}
				g.p("%s %s %s", g.expr(l).s, op, g.expr(r).to(l.t).s)
				return
			}
		}
		if !pure(l) {
			fail("side effects in the target of %s", op)
		}
		g.p("%s = %s", g.expr(l).s, g.compound(n).s)
		return
	case "ConditionalOperator":
		g.p("if %s {", g.cond(n.Inner[0]).s)
		g.exprStmt(n.Inner[1])
		g.p("} else {")
		g.exprStmt(n.Inner[2])
		g.p("}")
		return
	case "CallExpr":
		switch callee(n) {
		case "free":
			if arg := object(n.Inner[1]); !pure(arg) {
				g.exprStmt(arg)
			}
		case "memset":
			p, c, size := object(n.Inner[1]), g.expr(n.Inner[2]), g.expr(n.Inner[3])
			if elem := p.t.root().elem; elem != nil && !p.t.root().slice && c.c && c.v == 0 && size.c {
				if s, _ := elem.size(); int64(s) == size.v {
					g.p("*%s = %s", g.expr(p).at(6), g.zero(elem).s)
					return
				}
			}
			fallthrough
		default:
			g.p("%s", g.expr(n).s)
		}
		return
	}
	// Only the side effects matter.
	for _, c := range n.Inner {
		if !pure(c) {
			g.exprStmt(c)
		}
	}
}

// target returns the left side of an assignment, which does not count as a
// use of a variable.
func (g *gen) target(n *node) string {
	if n = parens(n); n.Kind == "DeclRefExpr" {
		if d := g.decls[n.Ref.ID]; d.order == 0 {
			return d.name
		}
	}
	return g.expr(n).s
}

type clause struct {
	labels []string
	other  bool // default
	body   []*node
}

func clauses(n *node, label func(*node) string) []*clause {
	var list []*clause
	for _, c := range n.Inner[1].Inner {
		var cur *clause
		for c.Kind == "CaseStmt" || c.Kind == "DefaultStmt" {
			if cur == nil {
				cur = new(clause)
				list = append(list, cur)
			}
			if c.Kind == "DefaultStmt" {
				cur.other = true
				c = c.Inner[0]
			} else {
				if len(c.Inner) != 2 {
					fail("range of cases")
				}
				cur.labels = append(cur.labels, label(c.Inner[0]))
				c = c.Inner[1]
			}
		}
		if len(list) == 0 {
			fail("statement before the first case")
		}
		cur = list[len(list)-1]
		cur.body = append(cur.body, c)
	}
	return list
}

func (g *gen) switchStmt(n *node) {
	tag := n.Inner[0]
	g.p("switch %s {", g.value(tag, tag.t).s)
	list := clauses(n, func(l *node) string { return g.value(l, tag.t).s })
	for i, c := range list {
		if c.other {
			g.p("default:")
		} else {
			g.p("case %s:", strings.Join(c.labels, ", "))
		}
		body := trimBreak(c.body)
		g.list(body)
		if i < len(list)-1 && !leavesList(c.body) {
			g.p("fallthrough")
		}
	}
	g.p("}")
}

// trimBreak removes the break at the end of a case.
func trimBreak(stmts []*node) []*node {
	for i, n := range slices.Backward(stmts) {
		switch n.Kind {
		case "NullStmt":
			continue
		case "BreakStmt":
			return stmts[:i]
		case "CompoundStmt":
			c := *n
			c.Inner = trimBreak(n.Inner)
			return append(stmts[:i:i], &c)
		}
		break
	}
	return stmts
}

// leaves reports whether control never reaches the statement after n.
func leaves(n *node) bool {
	return n.Kind == "BreakStmt" || n.Kind == "ContinueStmt" || flows(n, leaves)
}

func leavesList(stmts []*node) bool {
	return slices.ContainsFunc(stmts, leaves)
}

// ends is leaves as Go defines it for the end of a function.
func ends(n *node) bool { return flows(n, ends) }

func flows(n *node, end func(*node) bool) bool {
	switch n.Kind {
	case "ReturnStmt", "GotoStmt":
		return true
	case "CallExpr":
		return callee(n) == "abort" || callee(n) == "exit"
	case "CompoundStmt":
		for i, v := range slices.Backward(n.Inner) {
			if v.Kind != "NullStmt" {
				// list drops what follows a statement that leaves.
				return end(v) || leavesList(n.Inner[:i]) && v.Kind != "LabelStmt"
			}
		}
	case "IfStmt":
		return n.HasElse && end(n.Inner[1]) && end(n.Inner[2])
	case "LabelStmt":
		return end(n.Inner[0])
	case "ForStmt":
		return alwaysTrue(n.Inner[2]) && !breaks(n.Inner[4])
	case "WhileStmt":
		return alwaysTrue(n.Inner[0]) && !breaks(n.Inner[1])
	case "SwitchStmt":
		list := clauses(n, func(*node) string { return "" })
		other := false
		for i, c := range list {
			other = other || c.other
			if breaksList(c.body) {
				return false
			}
			if !leavesList(c.body) && i == len(list)-1 {
				return false
			}
		}
		return other
	}
	return false
}

func alwaysTrue(n *node) bool {
	if n.Kind == "" {
		return true
	}
	c := strip(n)
	switch c.Kind {
	case "IntegerLiteral":
		return text(c) != "0"
	case "CXXBoolLiteralExpr":
		return text(c) == "true"
	}
	return false
}

// breaksList reports whether any reachable statement in stmts breaks out of
// the enclosing loop or switch, mirroring list's dead-code pruning.
func breaksList(stmts []*node) bool {
	dead := false
	for _, s := range stmts {
		if s.Kind == "LabelStmt" {
			dead = false
		}
		if !dead && breaks(s) {
			return true
		}
		dead = dead || leaves(s)
	}
	return false
}

// breaks reports whether n breaks out of the statement around it.
func breaks(n *node) bool {
	switch n.Kind {
	case "BreakStmt":
		return true
	case "ForStmt", "WhileStmt", "DoStmt", "SwitchStmt":
		return false
	case "CompoundStmt":
		return breaksList(n.Inner)
	}
	return slices.ContainsFunc(n.Inner, breaks)
}
