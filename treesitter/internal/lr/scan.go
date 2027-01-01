package lr

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// span is a distance in the source. Rows count newlines; the parser only
// needs them to weigh errors.
type span struct{ bytes, rows uint32 }

func (a span) add(b span) span { return span{a.bytes + b.bytes, a.rows + b.rows} }
func (a span) sub(b span) span { return span{a.bytes - b.bytes, a.rows - b.rows} }

// Scanner recognizes tokens that a grammar cannot describe. The parser may
// go back and forth, so it saves the scanner's state after each token and
// restores it before the next.
type Scanner interface {
	// Scan looks for one of the valid tokens and reports whether it set
	// Lexer.Token to one.
	Scan(l *Lexer, valid []bool) bool
	// Append appends the scanner's state to b.
	Append(b []byte) []byte
	// Restore sets the state to one saved by Append. An empty state is that
	// of a new scanner. The scanner must not keep the slice.
	Restore(state []byte)
}

// EOF is the value of Lexer.Lookahead at the end of input.
const EOF rune = 0

// Lexer is the input as a Scanner sees it.
type Lexer struct {
	Lookahead rune   // next character, -1 if it is not UTF-8
	Token     uint16 // index of the token found

	text   string
	pos    span
	start  span
	end    span
	marked bool
	stuck  int // how often a scanner advanced at the end of the text
	width  uint32
	read   uint32 // end of the text looked at
	column bool   // Column was called

	colValid bool
	colStart uint32 // byte offset of the start of the cached line
	colByte  uint32 // byte offset where colCount was computed
	colCount uint32
}

// touch records that the text at offset pos was looked at.
func (l *Lexer) touch(pos uint32) {
	pos++ // even at the end of the text, as something may be added there
	if int(pos) <= len(l.text) && l.text[pos-1] >= utf8.RuneSelf {
		pos += utf8.UTFMax - 1
	}
	l.read = max(l.read, pos)
}

func (l *Lexer) peek() {
	l.touch(l.pos.bytes)
	if int(l.pos.bytes) >= len(l.text) {
		l.Lookahead, l.width = EOF, 0
		return
	}
	c := l.text[l.pos.bytes]
	if c < utf8.RuneSelf {
		l.Lookahead, l.width = rune(c), 1
		return
	}
	r, n := utf8.DecodeRuneInString(l.text[l.pos.bytes:])
	if r == utf8.RuneError && n == 1 {
		r = -1
	}
	l.Lookahead, l.width = r, uint32(n)
}

// Advance consumes the lookahead character. With skip set, the character is
// white space before the token rather than part of it.
func (l *Lexer) Advance(skip bool) {
	if l.Lookahead == '\n' {
		l.pos.rows++
	}
	if l.width == 0 {
		// Some scanners look for the end of a line that has none.
		if l.stuck++; l.stuck > maxStuck {
			panic(errStuck)
		}
	}
	l.pos.bytes += l.width
	if skip {
		l.start = l.pos
	}
	l.peek()
}

// MarkEnd ends the token here even if the scanner looks further ahead.
func (l *Lexer) MarkEnd() { l.end, l.marked = l.pos, true }

// AtEOF reports whether the input is exhausted.
func (l *Lexer) AtEOF() bool { return int(l.pos.bytes) >= len(l.text) }

// Column returns the number of characters before the lookahead on its line.
func (l *Lexer) Column() uint32 {
	l.column = true
	pos := l.pos.bytes
	if l.colValid && pos >= l.colByte {
		if pos == l.colByte {
			return l.colCount
		}
		seg := l.text[l.colByte:pos]
		ascii, hasNL := scanASCIIAndNewline(seg)
		if !hasNL {
			if ascii {
				l.colCount += uint32(len(seg))
				l.colByte = pos
				return l.colCount
			}
			if l.colByte == l.colStart || l.text[l.colByte-1] < utf8.RuneSelf {
				l.colCount += countRunesBackward(l.text, l.colByte, pos)
				l.colByte = pos
				return l.colCount
			}
		}
	}
	lineStart := uint32(0)
	if nl := strings.LastIndexByte(l.text[:pos], '\n'); nl >= 0 {
		lineStart = uint32(nl + 1)
	}
	n := countRunesBackward(l.text, lineStart, pos)
	l.colValid, l.colStart, l.colByte, l.colCount = true, lineStart, pos, n
	return n
}

// scanASCIIAndNewline checks whether s contains any '\n' and whether all bytes
// are ASCII (< 0x80), processing 8 bytes per word via SWAR.
func scanASCIIAndNewline(s string) (ascii, hasNL bool) {
	ascii = true
	i := 0
	for ; i+8 <= len(s); i += 8 {
		w := uint64(s[i]) | uint64(s[i+1])<<8 | uint64(s[i+2])<<16 | uint64(s[i+3])<<24 |
			uint64(s[i+4])<<32 | uint64(s[i+5])<<40 | uint64(s[i+6])<<48 | uint64(s[i+7])<<56
		if w&0x8080808080808080 != 0 {
			ascii = false
		}
		x := w ^ 0x0a0a0a0a0a0a0a0a
		if (x-0x0101010101010101)&^x&0x8080808080808080 != 0 {
			return ascii, true
		}
	}
	for ; i < len(s); i++ {
		c := s[i]
		if c == '\n' {
			return ascii, true
		}
		if c >= utf8.RuneSelf {
			ascii = false
		}
	}
	return ascii, false
}

func countRunesBackward(text string, from, to uint32) uint32 {
	n := uint32(0)
	for i := int(to); i > int(from); {
		if text[i-1] < utf8.RuneSelf {
			i--
			n++
			continue
		}
		r, size := utf8.DecodeLastRuneInString(text[from:i])
		i -= size
		if i > 0 || r != '\ufeff' {
			n++
		}
	}
	return n
}

// maxStuck is how often a scanner may advance at the end of the text.
const maxStuck = 1000

var errStuck = errors.New("lr: the scanner does not stop")

func (l *Lexer) begin() {
	if l.pos.bytes == 0 && len(l.text) >= 3 && l.text[:3] == "\ufeff" {
		l.pos.bytes = 3
	}
	l.start, l.marked, l.Token, l.stuck = l.pos, false, 0, 0
}

func (l *Lexer) finish() {
	if !l.marked {
		l.end = l.pos
	}
	if l.end.bytes < l.start.bytes {
		l.start = l.end
	}
}

// match runs a generated lexer from l.pos and returns the longest token.
func (x *lexer) match(lang *Language, l *Lexer, state uint16) (sym uint16, ok bool) {
	l.begin()
	text, pos := l.text, l.pos
	classes := lang.classes
	for {
		if a := x.accept[state]; a != noToken {
			sym, ok = a, true
			l.end, l.marked = pos, true
		}
		if int(pos.bytes) >= len(text) {
			to := x.eof[state]
			if to == 0 {
				break
			}
			state = to - 1
			continue
		}
		c := text[pos.bytes]
		var class uint16
		width := uint32(1)
		if c < utf8.RuneSelf {
			class = lang.ascii[c]
		} else {
			r, n := utf8.DecodeRuneInString(text[pos.bytes:])
			if r == utf8.RuneError && n == 1 {
				class = lang.badClass
			} else {
				class = lang.class(r)
				width = uint32(n)
			}
		}
		to := x.next[int(state)*classes+int(class)]
		if to == 0 {
			break
		}
		if c == '\n' {
			pos.rows++
		}
		pos.bytes += width
		if to&nextSkip != 0 {
			l.start = pos
			to &^= nextSkip
		}
		state = to - 1
	}
	l.pos = pos
	l.touch(pos.bytes)
	l.finish()
	return sym, ok
}
