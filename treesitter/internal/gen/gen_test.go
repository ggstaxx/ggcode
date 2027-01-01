package gen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

// calc is a grammar of sums and products. The products' precedence is a
// parameter.
const calc = `{
  "name": "calc",
  "rules": {
    "source": {"type": "REPEAT", "content": {"type": "SEQ", "members": [
      {"type": "FIELD", "name": "value", "content": {"type": "SYMBOL", "name": "_expr"}},
      {"type": "STRING", "value": ";"}]}},
    "_expr": {"type": "CHOICE", "members": [
      {"type": "SYMBOL", "name": "sum"}, {"type": "SYMBOL", "name": "product"},
      {"type": "SYMBOL", "name": "number"}, {"type": "SYMBOL", "name": "name"}]},
    "sum": {"type": "PREC_LEFT", "value": 1, "content": {"type": "SEQ", "members": [
      {"type": "SYMBOL", "name": "_expr"}, {"type": "STRING", "value": "+"}, {"type": "SYMBOL", "name": "_expr"}]}},
    "product": {"type": "%s", "value": 2, "content": {"type": "SEQ", "members": [
      {"type": "SYMBOL", "name": "_expr"}, {"type": "STRING", "value": "*"}, {"type": "SYMBOL", "name": "_expr"}]}},
    "number": {"type": "PATTERN", "value": "\\d+"},
    "name": {"type": "PATTERN", "value": "[^\\s\\d+*;]+"}
  },
  "extras": [{"type": "PATTERN", "value": "\\s"}],
  "conflicts": [], "precedences": [], "externals": [], "inline": [], "supertypes": []
}`

func TestGenerate(t *testing.T) {
	name, data, err := Generate(fmt.Appendf(nil, calc, "PREC_LEFT"))
	if err != nil || name != "calc" {
		t.Fatal(name, err)
	}
	lang := lr.Load(data, nil)()
	for _, c := range []struct{ src, want string }{
		{"", "(source)"},
		{"1;", "(source value:(number))"},
		{"1+2*3+x;", "(source value:(sum (sum (number) (product (number) (number))) (name)))"},
		{"1*2*3;", "(source value:(product (product (number) (number)) (number)))"},
		{" 한글 + \xff ;", "(source value:(sum (name) (name)))"},
		{"1+;2;", "(source value:(sum (number) (ERROR) (number)))"},
	} {
		var p lr.Parser
		var tree lr.Tree
		if err := p.Parse(lang, c.src, &tree); err != nil {
			t.Fatal(err)
		}
		if got := sexp(lang, &tree); got != c.want {
			t.Errorf("%q: got  %s\nwant %s", c.src, got, c.want)
		}
	}
}

func TestGenerateConflict(t *testing.T) {
	_, _, err := Generate(fmt.Appendf(nil, calc, "PREC"))
	if err == nil || !strings.Contains(err.Error(), "unresolved conflict") || !strings.Contains(err.Error(), "product") {
		t.Errorf("a product without associativity: got %v", err)
	}
}

func TestParseRegexEscapedBackslashShorthands(t *testing.T) {
	// \\w must parse as a literal backslash followed by 'w', not \[0-9A-Za-z_].
	r, err := parseRegex(`\\w`, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.kind != reLiteral || string(r.text) != `\w` {
		t.Fatalf(`parseRegex("\\w") = %+v, want literal \w`, r)
	}

	// Shorthand classes inside brackets and with trailing '-' must still parse cleanly.
	r, err = parseRegex(`[\w-z]`, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.kind != reClass || !r.class.has('a') || !r.class.has('-') || !r.class.has('z') || r.class.has('!') {
		t.Fatalf("unexpected class for [\\w-z]: %+v", r)
	}
}

// sexp formats the named nodes of a tree.
func sexp(l *lr.Language, t *lr.Tree) string {
	var b strings.Builder
	var node func(i uint32) uint32
	node = func(i uint32) uint32 {
		n := &t.Nodes[i]
		named := n.Flags()&lr.Named != 0
		if named {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			if f := n.Field(); f != 0 {
				b.WriteString(l.FieldName(f) + ":")
			}
			b.WriteString("(" + l.SymbolName(n.Symbol))
		}
		for c := i + 1; c < n.Next; {
			c = node(c)
		}
		if named {
			b.WriteByte(')')
		}
		return n.Next
	}
	node(0)
	return b.String()
}
