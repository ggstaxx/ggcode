package gen

import (
	"fmt"
	"io"
	"strings"
)

func (n *numbered) dump(w io.Writer) {
	p := n.parse
	fmt.Fprintf(w, "counts %d %d %d %d %d %d %d %d %d\n", n.rules, len(n.symbols)-n.rules, n.tokens,
		len(n.g.externals), len(p.states), len(n.infos), len(n.fields), p.maxChild, n.word)
	for i, s := range n.symbols {
		fmt.Fprintf(w, "sym %d %d %d %d %d %s\n", i, b2i(s.visible), b2i(s.named), b2i(s.supertype), s.public,
			strings.TrimRight(s.name, "\x00")) // C ends names there
	}
	for i, f := range n.fields {
		fmt.Fprintf(w, "field %d %s\n", i+1, f)
	}
	for i, info := range n.infos {
		fmt.Fprintf(w, "prod %d", i)
		for j, a := range info.aliases {
			if a != 0 {
				fmt.Fprintf(w, " a%d:%d", j, a)
			}
		}
		for _, f := range info.fields {
			fmt.Fprintf(w, " f%d:%d:%d", f.child, f.field, b2i(f.inherited))
		}
		fmt.Fprintln(w)
	}
	for i := range p.states {
		s := &p.states[i]
		lex, ext := s.lex, p.extStates[s.extLex]
		if s.term(symEndOfExtra) != nil {
			lex, ext = -1, nil
		}
		fmt.Fprintf(w, "state %d %d x", i, lex)
		ext.each(func(bit int) { fmt.Fprintf(w, ",%d", n.space.symbol(bit).index()) })
		fmt.Fprintln(w)
		for _, t := range s.terms {
			fmt.Fprintf(w, "t %d %d", n.ids[t.sym], b2i(t.reusable))
			for _, a := range t.actions {
				switch a.kind {
				case actShift:
					fmt.Fprintf(w, " S%d", a.state)
					if a.repetition {
						fmt.Fprint(w, "r")
					}
				case actShiftExtra:
					fmt.Fprint(w, " X")
				case actAccept:
					fmt.Fprint(w, " A")
				case actRecover:
					fmt.Fprint(w, " E")
				case actReduce:
					fmt.Fprintf(w, " R%d,%d,%d,%d", n.ids[a.sym], a.count, a.dynamic, a.production)
				}
			}
			fmt.Fprintln(w)
		}
		for _, g := range s.gotos {
			to := g.state
			if to == gotoExtra {
				to = int32(i)
			}
			if to == 0 {
				continue // the reference has no way to say this
			}
			fmt.Fprintf(w, "g %d %d\n", n.ids[g.sym], to)
		}
	}
}
