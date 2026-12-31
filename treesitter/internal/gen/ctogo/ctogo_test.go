package ctogo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const scanner = `
#include "tree_sitter/array.h"
#include "tree_sitter/parser.h"
#include <wctype.h>

enum TokenType { WORD, END };

typedef struct { Array(char) open; } Scanner;

static inline void skip(TSLexer *lexer) { lexer->advance(lexer, true); }

void *tree_sitter_x_external_scanner_create() { return ts_calloc(1, sizeof(Scanner)); }
void tree_sitter_x_external_scanner_destroy(void *payload) {
  Scanner *s = payload;
  array_delete(&s->open);
  ts_free(s);
}
unsigned tree_sitter_x_external_scanner_serialize(void *payload, char *buffer) {
  Scanner *s = payload;
  memcpy(buffer, s->open.contents, s->open.size);
  return s->open.size;
}
void tree_sitter_x_external_scanner_deserialize(void *payload, const char *buffer, unsigned length) {
  Scanner *s = payload;
  s->open.size = 0;
  for (unsigned i = 0; i < length; i++) array_push(&s->open, buffer[i]);
}
bool tree_sitter_x_external_scanner_scan(void *payload, TSLexer *lexer, const bool *valid_symbols) {
  Scanner *s = payload;
  int n = 0;
  while (iswspace(lexer->lookahead)) skip(lexer);
  if (valid_symbols[END] && lexer->eof(lexer)) goto end;
  do { n++; lexer->advance(lexer, false); } while (iswalnum(lexer->lookahead));
  lexer->result_symbol = WORD;
  array_push(&s->open, (char)n);
  return n > 1 ? true : s->open.size == 0;
end:
  lexer->result_symbol = END;
  return true;
}
`

func translate(t *testing.T, src string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang is not installed")
	}
	file := filepath.Join(t.TempDir(), "scanner.c")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := Translate("clang", file, "x", "x")
	return string(out), err
}

func TestTranslate(t *testing.T) {
	got, err := translate(t, scanner)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"package x\n",
		"WORD = iota",
		"open crt.Array[byte]",
		"func skip(lexer *lr.Lexer) {\n\tlexer.Advance(true)\n}",
		"for crt.IsSpace(lexer.Lookahead) {",
		"goto end",
		"end:\n",
		"func NewScanner() lr.Scanner",
		"\topen.Renew(s.first.open)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in the translation", want)
		}
	}
	if t.Failed() {
		t.Log(got)
	}
}

func TestTranslateFails(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"syntax error": {"int n = 0;", "int n = ;", "expected expression"},
		"union":        {"int n = 0;", "int n = 0; union { int a; char b; } u; u.a = n;", "union"},
	} {
		if got, err := translate(t, strings.Replace(scanner, c.old, c.new, 1)); err == nil {
			t.Errorf("%s: no error, but\n%s", name, got)
		} else if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
