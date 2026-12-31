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

// IsBlank is iswblank.
func IsBlank(c int32) bool { return c == ' ' || c == '\t' }

// IsCntrl is iswcntrl.
func IsCntrl(c int32) bool {
	return 0 <= c && c < 0x20 || 0x7f <= c && c < 0xa0 || c == 0x2028 || c == 0x2029 || 0xfff9 <= c && c <= 0xfffb
}

// IsXDigit is iswxdigit.
func IsXDigit(c int32) bool { return IsDigit(c) || 'a' <= c|0x20 && c|0x20 <= 'f' }

// IsLower is iswlower.
func IsLower(c int32) bool { return unicode.ToUpper(c) != c }

// IsUpper is iswupper.
func IsUpper(c int32) bool { return unicode.ToLower(c) != c }

// IsPunct is iswpunct.
func IsPunct(c int32) bool {
	if c < 0x80 {
		return c > ' ' && c < 0x7f && !IsAlnum(c)
	}
	return unicode.In(c, unicode.P, unicode.S, unicode.M, unicode.Cf, unicode.No) && !IsAlpha(c)
}

// ASCII is the function for char that belongs to f, which is for wchar_t.
func ASCII(f func(int32) bool, c int32) bool { return 0 <= c && c < 0x80 && f(c) }
