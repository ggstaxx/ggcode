package lr

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func naiveColumn(text string, pos uint32) uint32 {
	n := uint32(0)
	for i := int(pos); i > 0 && text[i-1] != '\n'; {
		r, size := utf8.DecodeLastRuneInString(text[:i])
		i -= size
		if i > 0 || r != '\ufeff' {
			n++
		}
	}
	return n
}

func TestLexerColumnMatchesNaive(t *testing.T) {
	t.Parallel()
	cases := []string{
		"hello world\nsecond line\nthird",
		"\ufeffabc\n\ufeffdef",
		"a한글b\xffc\xe2\x80d\nnext한\xffline",
		strings.Repeat("x", 512) + "한" + strings.Repeat("y", 512),
	}
	for _, text := range cases {
		l := Lexer{text: text}
		// Monotonic forward scan.
		for pos := 0; pos <= len(text); pos++ {
			l.pos.bytes = uint32(pos)
			if got, want := l.Column(), naiveColumn(text, uint32(pos)); got != want {
				t.Fatalf("forward %q pos=%d: got %d, want %d", text, pos, got, want)
			}
		}
		// Backward scan and jumps.
		for pos := len(text); pos >= 0; pos -= 3 {
			l.pos.bytes = uint32(pos)
			if got, want := l.Column(), naiveColumn(text, uint32(pos)); got != want {
				t.Fatalf("backward %q pos=%d: got %d, want %d", text, pos, got, want)
			}
		}
	}
}
