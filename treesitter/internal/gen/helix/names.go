package main

import "strings"

// excluded lists grammars that cannot be part of a library under the Apache
// license, or that cannot be used, with the reason.
var excluded = map[string]string{
	"blueprint":    "AGPL",
	"drools":       "AGPL, and Helix has no queries",
	"gas":          "AGPL",
	"hare":         "GPL",
	"jinja2":       "AGPL",
	"nginx":        "GPL",
	"prolog":       "AGPL",
	"shellcheckrc": "no license",
	"vala":         "LGPL",
	"wren":         "LGPL",
}

// source is where a grammar comes from.
type source struct {
	git, rev, sub string
	queries       string // directory with queries to use instead of Helix's
}

// replaced lists later versions of grammars whose version in Helix has a
// scanner in C++ or lacks grammar.json.
var replaced = map[string]source{
	"astro":              {git: "https://github.com/virchau13/tree-sitter-astro", rev: "213f6e6973d9b456c6e50e86f19f66877e7ef0ee"},
	"haskell-persistent": {git: "https://github.com/MercuryTechnologies/tree-sitter-haskell-persistent", rev: "577259b4068b2c281c9ebf94c109bd50a74d5857"},
	"lean":               {git: "https://github.com/Julian/tree-sitter-lean", rev: "c7642ea8d749a4b03c836afeb339601426c9ab0b", queries: "queries"},
	"org":                {git: "https://github.com/milisims/tree-sitter-org", rev: "64cfbc213f5a83da17632c95382a5a0a2f3357c1"},
	"vue":                {git: "https://github.com/tree-sitter-grammars/tree-sitter-vue", rev: "8b28a02df3165b67723067d744b0c8987a6335ea"},
	"wit":                {git: "https://github.com/bytecodealliance/tree-sitter-wit", rev: "f777cdbe11281ccc68ffa30bd7ea34cdf4ddbec6", queries: "queries"},
}

// builtin maps the grammars that this module has anyway to their packages.
var builtin = map[string]string{
	"bash": "bashlang", "c": "clang", "cpp": "cpplang", "css": "csslang", "diff": "difflang", "go": "golang",
	"html": "htmllang", "javascript": "jslang", "json": "jsonlang", "markdown": "mdlang", "markdown_inline": "mdinline",
	"python": "pylang", "rust": "rustlang", "sql": "sqllang", "toml": "tomllang", "tsx": "tsxlang",
	"typescript": "tslang", "yaml": "yamllang",
}

// known lists the languages that the catalog in package treesitter has.
var known = map[string]bool{
	"bash": true, "c": true, "cpp": true, "css": true, "diff": true, "go": true, "html": true, "javascript": true,
	"json": true, "jsonc": true, "jsx": true, "markdown": true, "markdown.inline": true, "python": true, "rust": true,
	"sql": true, "toml": true, "tsx": true, "typescript": true, "yaml": true,
}

// titles has the names of languages that are not their identifiers with
// capitals.
var titles = map[string]string{
	"ada": "Ada", "adl": "ADL", "amber": "Amber", "awk": "AWK", "bass": "Bass", "batch": "Batch", "bibtex": "BibTeX",
	"bitbake": "BitBake", "c-sharp": "C#", "c3": "C3", "cel": "CEL", "chuck": "ChucK", "circom": "Circom",
	"cmake": "CMake", "codeql": "CodeQL", "common-lisp": "Common Lisp", "cpon": "CPON", "csv": "CSV", "cue": "CUE",
	"d": "D", "dbml": "DBML", "debian": "Debian Control", "devicetree": "Devicetree", "docker-bake": "Docker Bake",
	"docker-compose": "Docker Compose", "dot": "DOT", "dtd": "DTD", "ebnf": "EBNF", "edoc": "EDoc", "eex": "EEx",
	"ejs": "EJS", "elisp": "Emacs Lisp", "embedded-perl": "Embedded Perl", "env": "Dotenv", "erb": "ERB",
	"esdl": "ESDL", "fga": "OpenFGA", "fidl": "FIDL", "flatbuffers": "FlatBuffers", "freebasic": "FreeBASIC",
	"fsharp": "F#", "gdscript": "GDScript", "git-attributes": "Git Attributes", "git-cliff-config": "git-cliff",
	"github-action": "GitHub Actions", "gitlab-ci": "GitLab CI", "gjs": "Glimmer JavaScript", "glsl": "GLSL",
	"gn": "GN", "gomod": "Go Module", "gotmpl": "Go Template", "gowork": "Go Workspace", "gpr": "GPR",
	"graphql": "GraphQL", "gts": "Glimmer TypeScript", "haskell-literate": "Literate Haskell",
	"haskell-persistent": "Haskell Persistent", "hcl": "HCL", "hdl": "HDL", "heex": "HEEx", "hocon": "HOCON",
	"htmldjango": "Django", "iex": "IEx", "ini": "INI", "jjconfig": "Jujutsu Config",
	"jjdescription": "Jujutsu Description", "jjrevset": "Jujutsu Revset", "jjtemplate": "Jujutsu Template",
	"jq": "jq", "jsdoc": "JSDoc", "json-ld": "JSON-LD", "json5": "JSON5", "kcl": "KCL", "kdl": "KDL",
	"latex": "LaTeX", "ld": "Linker Script", "ldif": "LDIF", "llvm": "LLVM IR", "llvm-mir": "LLVM MIR",
	"lpf": "LPF", "matlab": "MATLAB", "miseconfig": "mise", "moonbit": "MoonBit", "msbuild": "MSBuild",
	"nasm": "NASM", "nestedtext": "NestedText", "ocaml": "OCaml", "ocaml-interface": "OCaml Interface",
	"opencl": "OpenCL", "openscad": "OpenSCAD", "pem": "PEM", "php": "PHP", "php-only": "PHP Only",
	"pip-requirements": "pip Requirements", "pkgbuild": "PKGBUILD", "po": "gettext", "ponylang": "Pony",
	"powershell": "PowerShell", "proverif": "ProVerif", "prql": "PRQL", "ptx": "PTX", "purescript": "PureScript",
	"qml": "QML", "rescript": "ReScript", "rmarkdown": "R Markdown", "ron": "RON", "robots.txt": "robots.txt",
	"rpmspec": "RPM Spec", "rshtml": "RsHtml", "rst": "reStructuredText", "scfg": "scfg", "scss": "SCSS",
	"sgf": "SGF", "sml": "Standard ML", "sourcepawn": "SourcePawn", "spicedb": "SpiceDB",
	"ssh_client_config": "SSH Config", "strictdoc": "StrictDoc", "supercollider": "SuperCollider", "sway": "Sway",
	"systemverilog": "SystemVerilog", "t32": "TRACE32", "tablegen": "TableGen", "tfvars": "Terraform Variables",
	"tlaplus": "TLA+", "todotxt": "todo.txt", "tql": "TQL", "tsq": "Tree-sitter Query", "typespec": "TypeSpec",
	"v": "V", "vhdl": "VHDL", "vhs": "VHS", "vim": "Vim Script", "wast": "WebAssembly Script",
	"wat": "WebAssembly Text", "webc": "WebC", "wesl": "WESL", "wgsl": "WGSL", "wikitext": "Wikitext",
	"wit": "WIT", "woodpecker-ci": "Woodpecker CI", "xit": "[x]it!", "xml": "XML", "xtc": "XTC", "xwiki": "XWiki",
	"yara": "YARA",
}

func title(name string) string {
	if t := titles[name]; t != "" {
		return t
	}
	words := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}
