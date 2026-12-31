// Package ctogo translates the external scanner of a tree-sitter grammar
// from C to Go.
//
// Clang parses the C code and makes all conversions explicit. The result is
// ordinary Go: structs stay structs, and a pointer becomes a slice if it is
// ever indexed or moved, else a Go pointer. It covers the C that scanners
// use and fails on anything else, such as unions or pointers that move back.
package ctogo

import (
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ironpark/ggrep/regexp"
)

type gen struct {
	tags      map[string]func() *ctype // by ID of the declaration
	typedefs  map[string]func() *ctype // by spelling
	records   map[string]*record
	fields    map[string]*field
	decls     map[string]*decl
	funcs     map[string]*decl
	all       []*record
	enums     []*enum
	anonymous func() *ctype // last struct without a name
	names     map[string]bool
	order     int
	result    *ctype // of the current function

	out        strings.Builder
	queue      []*decl
	hoist      bool            // variables of this function are declared at its top
	gotos      map[string]bool // labels in use
	labels     map[string]string
	postponed  map[*node]bool
	usedLocals map[*decl]bool
	strings    map[string]string
	stringList []string
}

type failure struct{ error }

func fail(format string, args ...any) { panic(failure{fmt.Errorf(format, args...)}) }

// reserved are names that the generated code needs itself.
var reserved = strings.Fields(`break case chan const continue default defer else fallthrough for func go goto if import
interface map package range return select struct switch type var
append bool byte cap copy error false init int int8 int16 int32 int64 len make max min new nil panic string true
uint8 uint16 uint32 uint64 again crt lr`)

func goName(s string) string {
	if slices.Contains(reserved, s) {
		return s + "_"
	}
	return s
}

// globalName returns the name of a function or variable.
func (g *gen) globalName(s string) string {
	if _, r, ok := strings.Cut(s, "external_scanner_"); ok && strings.HasPrefix(s, "tree_sitter_") {
		s = "entry_" + r // the rest repeats the language
	}
	return g.typeName(s)
}

// typeName returns a new name for a type. Two functions may have types of
// the same name.
func (g *gen) typeName(s string) string {
	name := goName(s)
	for i := 2; g.names[name]; i++ {
		name = s + strconv.Itoa(i)
	}
	g.names[name] = true
	return name
}

// use queues a global for output.
func (g *gen) use(d *decl) {
	switch {
	case d.enum != nil:
		d.enum.used = true
	case d.order == 0:
		d.used = true
	case !d.used:
		d.used = true
		g.queue = append(g.queue, d)
	}
}

// Translate returns a Go file for the package pkg with a function NewScanner
// that makes the scanner in the C file.
func Translate(clang, file, pkg string) (src []byte, err error) {
	root, err := load(clang, file)
	if err != nil {
		return nil, err
	}
	g := &gen{
		tags: map[string]func() *ctype{}, typedefs: map[string]func() *ctype{}, records: map[string]*record{},
		fields: map[string]*field{}, decls: map[string]*decl{}, funcs: map[string]*decl{}, names: map[string]bool{},
		labels: map[string]string{}, postponed: map[*node]bool{}, strings: map[string]string{},
	}
	for _, name := range []string{"NewScanner", "external", "stateSize", "tables", "Language"} {
		g.names[name] = true
	}
	where := ""
	defer func() {
		switch r := recover().(type) {
		case nil:
		case failure:
			src, err = nil, fmt.Errorf("%s: %s: %w", file, where, r.error)
		default:
			panic(r)
		}
	}()
	for _, n := range root.Inner {
		where = n.Name
		g.global(n)
	}

	entry := map[string]*decl{}
	for name, d := range g.funcs {
		if _, short, ok := strings.Cut(name, "external_scanner_"); ok && strings.HasPrefix(name, "tree_sitter_") {
			entry[short] = d
		}
	}
	create, scan, serialize, deserialize := entry["create"], entry["scan"], entry["serialize"], entry["deserialize"]
	if create == nil || scan == nil || serialize == nil || deserialize == nil {
		return nil, fmt.Errorf("%s: no external scanner", file)
	}
	payload := create.t.result
	for _, d := range []*decl{scan, serialize, deserialize} {
		unify(payload, d.t.params[0])
	}
	serialize.t.params[1].root().slice = true
	deserialize.t.params[1].root().slice = true

	type piece struct {
		order int
		text  string
	}
	var pieces []piece
	for _, d := range []*decl{create, scan, serialize, deserialize} {
		g.use(d)
	}
	for len(g.queue) > 0 {
		d := g.queue[0]
		g.queue = g.queue[1:]
		where = d.name
		g.out.Reset()
		switch {
		case d.body != nil:
			g.body(d)
		case d.t.kind == function:
			fail("no definition")
		case d.node.Init != "":
			g.p("var %s = %s\n", d.name, g.value(d.node.Inner[0], d.t).typed(d.t))
		default:
			g.p("var %s %s\n", d.name, d.t)
		}
		pieces = append(pieces, piece{d.order, marker.ReplaceAllStringFunc(g.out.String(), func(m string) string {
			if v := g.decls[m[1:len(m)-2]]; !v.used {
				return "_ = " + v.name + "\n"
			}
			return ""
		})})
	}
	for _, e := range g.enums {
		if !e.used {
			continue
		}
		var b strings.Builder
		b.WriteString("const (\n")
		for i, d := range e.consts {
			switch {
			case i > 0 && d.value == e.consts[i-1].value+1 && e.consts[0].value == 0 && d.value == int64(i):
				b.WriteString(d.name + "\n")
			case i == 0 && d.value == 0:
				b.WriteString(d.name + " = iota\n")
			default:
				fmt.Fprintf(&b, "%s = %d\n", d.name, d.value)
			}
		}
		b.WriteString(")\n\n")
		pieces = append(pieces, piece{e.consts[0].order, b.String()})
	}
	slices.SortStableFunc(pieces, func(a, b piece) int { return a.order - b.order })

	var code strings.Builder
	for _, p := range pieces {
		code.WriteString(p.text)
	}
	if len(g.stringList) > 0 {
		code.WriteString("var (\n")
		for i, s := range g.stringList {
			fmt.Fprintf(&code, "str%d = []byte(%q)\n", i, s+"\x00")
		}
		code.WriteString(")\n\n")
	}
	reset, first, value := "", "", ""
	if p := payload.root(); p.elem != nil && p.elem.root().rec != nil {
		// In C, what deserialize forgets to reset stays as an earlier scan left
		// it. Here a scan must only depend on the state it is given.
		var arrays, renewed strings.Builder
		for _, f := range p.elem.root().rec.fields {
			if r := f.t.root().rec; r != nil && r.array {
				fmt.Fprintf(&arrays, "%s := p.%[1]s\n", f.name)
				fmt.Fprintf(&renewed, "%s.Renew(s.first.%[1]s)\np.%[1]s = %[1]s\n", f.name)
			}
		}
		reset = "p := s.payload\n" + arrays.String() + "*p = s.first\n" + renewed.String()
		first, value = "first "+p.elem.String()+" // a new scanner\n", ", first: *entry_create()"
	}
	fmt.Fprintf(&code, adapter, payload, first, value, reset)

	// Declare the structs that the code mentions, and those they mention.
	var types strings.Builder
	for again := true; again; {
		again = false
		for _, r := range g.all {
			if r.global || r.array || r.name == "" || r.name == "lr.Lexer" {
				continue
			}
			if regexp.MustCompile(`\b` + r.name + `\b`).MatchString(code.String() + types.String()) {
				r.global, again = true, true
				fmt.Fprintf(&types, "type %s %s\n\n", r.name, r.body())
			}
		}
	}
	text := types.String() + code.String()
	imports := `"github.com/ggstaxx/ggcode/treesitter/internal/lr"`
	if strings.Contains(text, "crt.") {
		imports = `"github.com/ggstaxx/ggcode/treesitter/internal/crt"` + "\n" + imports
	}
	text = fmt.Sprintf("// Code generated by lrgen from %s. DO NOT EDIT.\n\npackage %s\n\nimport (\n%s\n)\n\n%s",
		filepath.Base(file), pkg, imports, text)
	src, err = format.Source([]byte(text))
	if err != nil {
		if tmp := os.Getenv("CTOGO_DEBUG"); tmp != "" {
			os.WriteFile(tmp, []byte(text), 0o600)
		}
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return src, nil
}

// marker stands where the use of a variable would satisfy the compiler.
var marker = regexp.MustCompile("\x00[^\x00]*\x00\n")

const adapter = `type external struct {
	payload %s
	%sbuf     [stateSize + 16]byte // some scanners write a little too far
}

const stateSize = 1024

// NewScanner returns the external scanner of the grammar.
func NewScanner() lr.Scanner { return &external{payload: entry_create()%s} }

func (s *external) Scan(l *lr.Lexer, valid []bool) bool {
	return entry_scan(s.payload, l, valid)
}

func (s *external) Append(b []byte) []byte {
	n := entry_serialize(s.payload, s.buf[:])
	return append(b, s.buf[:min(n, stateSize)]...)
}

func (s *external) Restore(state []byte) {
	%s	entry_deserialize(s.payload, state, uint32(len(state)))
}
`
