package ctogo

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed shim.h
var shim []byte

// node is a node of clang's JSON syntax tree. Absent parts of a statement,
// such as the condition of for (;;), are nodes without a kind.
type node struct {
	facts
	Type    *qual
	Inner   []*node
	Filler  []*node
	ArgType *qual
	Ref     *node // the declaration that a name refers to
	Decl    *node
	Compute *qual

	t *ctype // set by the inferrer
}

// facts are the parts of a node that are not nodes.
type facts struct {
	qual
	ID       string
	Kind     string
	Name     string
	Opcode   string
	Postfix  bool `json:"isPostfix"`
	Arrow    bool `json:"isArrow"`
	HasElse  bool
	CastKind string
	Value    json.RawMessage
	Init     string
	Member   string `json:"referencedMemberDecl"`
	DeclID   string
	Tag      string `json:"tagUsed"`
	Label    string `json:"targetLabelDeclId"`
}

// qual is the spelling of a type.
type qual struct {
	QualType string
	Desugar  string `json:"desugaredQualType"`
}

// load returns the syntax tree of a C file after preprocessing and semantic
// analysis, which make every conversion explicit.
func load(clang, file string) (*node, error) {
	dir, err := os.MkdirTemp("", "ctogo")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "shim.h")
	if err := os.WriteFile(path, shim, 0o600); err != nil {
		return nil, err
	}
	// The shim replaces these headers.
	for _, d := range []string{"tree_sitter", "sys"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	for _, h := range []string{"assert", "ctype", "inttypes", "limits", "stdarg", "stdbool", "stddef", "stdint", "stdio", "stdlib", "string", "wchar", "wctype",
		"sys/cdefs", "sys/types", "tree_sitter/alloc", "tree_sitter/array", "tree_sitter/parser"} {
		if err := os.WriteFile(filepath.Join(dir, h+".h"), nil, 0o600); err != nil {
			return nil, err
		}
	}
	var stderr strings.Builder
	cmd := exec.Command(clang, "--target=x86_64-linux-gnu", "-std=c11", "-nostdinc", "-DNDEBUG",
		"-Wno-everything", "-Werror=implicit-function-declaration", "-I", dir, "-include", path,
		"-fsyntax-only", "-Xclang", "-ast-dump=json", file)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w\n%s", clang, err, stderr.String())
	}
	root, err := decode(out)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", clang, err)
	}
	return root, nil
}

// strip removes parentheses and casts.
func strip(n *node) *node {
	for {
		switch n.Kind {
		case "ParenExpr", "ImplicitCastExpr", "CStyleCastExpr", "ConstantExpr":
			n = n.Inner[0]
		default:
			return n
		}
	}
}

// walk calls f for n and everything below it.
func walk(n *node, f func(*node)) {
	f(n)
	for _, c := range n.Inner {
		walk(c, f)
	}
}

// pure reports whether evaluating n changes nothing.
func pure(n *node) bool {
	ok := true
	walk(n, func(n *node) {
		switch n.Kind {
		case "CallExpr", "CompoundAssignOperator":
			ok = false
		case "UnaryOperator":
			ok = ok && n.Opcode != "++" && n.Opcode != "--"
		case "BinaryOperator":
			ok = ok && n.Opcode != "="
		}
	})
	return ok
}

// decode is json.Unmarshal for a syntax tree. That fails on deeply nested
// ones, such as those of long chains of ||, so each object is decoded by itself
// with numbers in place of the objects in it.
func decode(data []byte) (*node, error) {
	type object struct {
		text  []byte
		start int // of what is not in text yet
		kids  []*node
	}
	var stack []object
	inString := false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '{':
			if n := len(stack); n > 0 {
				top := &stack[n-1]
				top.text = append(top.text, data[top.start:i]...)
			}
			stack = append(stack, object{start: i})
		case c == '}' && len(stack) > 0:
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			n, err := decodeOne(append(top.text, data[top.start:i+1]...), top.kids)
			if err != nil || len(stack) == 0 {
				return n, err
			}
			up := &stack[len(stack)-1]
			up.text = strconv.AppendInt(up.text, int64(len(up.kids)), 10)
			up.kids = append(up.kids, n)
			up.start = i + 1
		}
	}
	return nil, errors.New("unexpected end of the syntax tree")
}

func decodeOne(text []byte, kids []*node) (*node, error) {
	var raw struct {
		facts
		Type    *int
		Inner   []int
		Filler  []int `json:"array_filler"`
		ArgType *int
		Ref     *int `json:"referencedDecl"`
		Decl    *int
		Compute *int `json:"computeLHSType"`
	}
	if err := json.Unmarshal(text, &raw); err != nil {
		return nil, err
	}
	one := func(i *int) *node {
		if i == nil {
			return nil
		}
		return kids[*i]
	}
	spelling := func(i *int) *qual {
		if i == nil {
			return nil
		}
		return &kids[*i].qual
	}
	list := func(is []int) []*node {
		var out []*node
		for _, i := range is {
			out = append(out, kids[i])
		}
		return out
	}
	return &node{
		facts: raw.facts, Type: spelling(raw.Type), Inner: list(raw.Inner), Filler: list(raw.Filler),
		ArgType: spelling(raw.ArgType), Ref: one(raw.Ref), Decl: one(raw.Decl), Compute: spelling(raw.Compute),
	}, nil
}
