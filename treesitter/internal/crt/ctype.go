package crt

import "unicode"

// IsSpace is iswspace as in musl: white space at which a line may break.
func IsSpace(c int32) bool {
	switch {
	case c <= ' ':
		return c == ' ' || '\t' <= c && c <= '\r'
	case c < 0x2000:
		return c == 0x85
	}
	return c <= 0x200a && c != 0x2007 || c == 0x2028 || c == 0x2029 || c == 0x205f || c == 0x3000
}

// IsAlpha is iswalpha as in musl, where the digits of other scripts are
// letters.
func IsAlpha(c int32) bool {
	if c < 0x80 {
		return 'a' <= c|0x20 && c|0x20 <= 'z' && c > 0
	}
	return unicode.In(c, unicode.L, unicode.Nl, unicode.Nd, unicode.Other_Alphabetic)
}

// IsDigit is iswdigit and isdigit.
func IsDigit(c int32) bool { return '0' <= c && c <= '9' }

// IsAlnum is iswalnum.
func IsAlnum(c int32) bool { return IsDigit(c) || IsAlpha(c) }

// ToUpper is towupper.
func ToUpper(c uint32) uint32 { return uint32(unicode.ToUpper(rune(c))) }

// ToLower is towlower.
func ToLower(c uint32) uint32 { return uint32(unicode.ToLower(rune(c))) }
