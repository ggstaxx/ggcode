package ctogo

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed shim.h
var shim []byte

// node is a node of clang's JSON syntax tree. Absent parts of a statement,
// such as the condition of for (;;), are nodes without a kind.
type node struct {
	ID       string
	Kind     string
	Name     string
	Type     *qual
	Inner    []*node
	Filler   []*node `json:"array_filler"`
	Opcode   string
	Postfix  bool `json:"isPostfix"`
	Arrow    bool `json:"isArrow"`
	HasElse  bool
	CastKind string
	Value    json.RawMessage
	Init     string
	ArgType  *qual
	Ref      *node  `json:"referencedDecl"`
	Member   string `json:"referencedMemberDecl"`
	Decl     *node
	DeclID   string
	Tag      string `json:"tagUsed"`
	Label    string `json:"targetLabelDeclId"`
	Compute  *qual  `json:"computeLHSType"`

	t *ctype // set by the inferrer
}

// qual is the spelling of a type.
type qual struct {
	QualType string
	Desugar  string `json:"desugaredQualType"`
	Alias    string `json:"typeAliasDeclId"`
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
	if err := os.Mkdir(filepath.Join(dir, "tree_sitter"), 0o700); err != nil {
		return nil, err
	}
	for _, h := range []string{"assert", "ctype", "stdbool", "stdint", "stdio", "stdlib", "string", "wchar", "wctype",
		"tree_sitter/alloc", "tree_sitter/array", "tree_sitter/parser"} {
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
	root := new(node)
	if err := json.Unmarshal(out, root); err != nil {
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
