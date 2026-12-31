package crt_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/ggstaxx/ggcode/treesitter/internal/crt"
)

func TestArrayOperations(t *testing.T) {
	t.Parallel()
	var a crt.Array[int32]
	a.Push(10)
	a.Push(20)
	a.Insert(1, 15)
	if got := a.Contents[:a.Size]; !slices.Equal(got, []int32{10, 15, 20}) {
		t.Fatalf("after Push/Insert = %v", got)
	}
	a.Erase(1)
	if got := a.Contents[:a.Size]; !slices.Equal(got, []int32{10, 20}) {
		t.Fatalf("after Erase = %v", got)
	}
	a.Extend(2, []int32{30, 40})
	if got := a.Contents[:a.Size]; !slices.Equal(got, []int32{10, 20, 30, 40}) {
		t.Fatalf("after Extend = %v", got)
	}
	a.Grow(2)
	if got := a.Contents[:a.Size]; !slices.Equal(got, []int32{10, 20, 30, 40, 0, 0}) {
		t.Fatalf("after Grow = %v", got)
	}

	var b crt.Array[int32]
	b.Push(99)
	b.Renew(a)
	if got := b.Contents[:b.Size]; !slices.Equal(got, []int32{10, 20, 30, 40, 0, 0}) {
		t.Fatalf("after Renew = %v", got)
	}
	a.Delete()
	if a.Size != 0 || a.Capacity != 0 || cap(a.Contents) == 0 {
		t.Fatalf("Delete should keep backing capacity: size=%d cap=%d sliceCap=%d", a.Size, a.Capacity, cap(a.Contents))
	}
	a.Init()
	if a.Size != 0 || a.Capacity != 0 || a.Contents != nil {
		t.Fatalf("Init should reset Array: %+v", a)
	}
}

func TestExtendRawAndMemoryOps(t *testing.T) {
	t.Parallel()
	var a crt.Array[uint16]
	raw := []byte{1, 0, 2, 0}
	crt.ExtendRaw(&a, 2, raw)
	if a.Size != 2 || a.Contents[0] != 1 || a.Contents[1] != 2 {
		t.Fatalf("ExtendRaw = %v", a.Contents[:a.Size])
	}

	dst := make([]byte, 8)
	crt.Memset(dst, 'x', 5)
	if string(dst[:5]) != "xxxxx" || dst[5] != 0 {
		t.Fatalf("Memset = %q", dst)
	}
	crt.Memcpy(dst[2:], dst[:4], 4)
	if crt.Memcmp(dst, []byte("xxxxxx"), 6) != 0 {
		t.Fatalf("Memcpy/Memcmp = %q", dst)
	}

	// Zero-size type in Memcpy/Memset must not divide by zero.
	var empty [2]struct{}
	crt.Memcpy(empty[:], empty[:], 0)
	crt.Memset(empty[:], 1, 0)
}

func TestReallocRenewAndSame(t *testing.T) {
	t.Parallel()
	p := crt.Realloc([]int32(nil), 3)
	p[0], p[1], p[2] = 1, 2, 3
	p = crt.Realloc(p, 5)
	if p[0] != 1 || p[1] != 2 || p[2] != 3 || p[3] != 0 || p[4] != 0 {
		t.Fatalf("Realloc grow = %v", p)
	}
	p = crt.Realloc(p, 2)
	if p[0] != 1 || p[1] != 2 || p[2] != 0 {
		t.Fatalf("Realloc shrink should clear tail = %v", p)
	}

	if crt.Renew(p, nil) != nil {
		t.Fatal("Renew with nil first must return nil")
	}
	r := crt.Renew(p, []int32{7, 8})
	if !slices.Equal(r, []int32{7, 8}) {
		t.Fatalf("Renew = %v", r)
	}

	a := make([]byte, 4)
	b := make([]byte, 4)
	if crt.Same(a, b) {
		t.Fatal("Same must be false for distinct arrays of equal capacity")
	}
	if !crt.Same(a[2:], a[2:]) {
		t.Fatal("Same must be true for identical slices into same array")
	}
	if crt.Same(a[len(a):], nil) {
		t.Fatal("Same must be false for end-of-slice vs nil")
	}
	if !crt.Same([]byte(nil), []byte(nil)) {
		t.Fatal("Same must be true for nil == nil")
	}
}

func TestPtrAtAndCStrings(t *testing.T) {
	t.Parallel()
	arr := []int32{10, 20, 30}
	ptr := crt.Ptr[int32]{Array: arr, I: 1}
	if *ptr.PostInc().At() != 20 || *ptr.At() != 30 {
		t.Fatal("Ptr.PostInc failed")
	}
	if *ptr.PostDec().At() != 30 || *ptr.At() != 20 {
		t.Fatal("Ptr.PostDec failed")
	}

	s := []int32{1, 2, 3}
	if prev := crt.Next(&s); prev[0] != 1 || s[0] != 2 {
		t.Fatal("Next failed")
	}
	if cur := crt.Skip(&s); cur[0] != 3 || s[0] != 3 {
		t.Fatal("Skip failed")
	}

	buf := make([]byte, 8)
	*crt.At[uint32](buf) = 0x12345678
	if got := *crt.At[uint32](buf); got != 0x12345678 {
		t.Fatalf("At round-trip = %#x", got)
	}
	if got := *crt.At[uint32]([]byte{1}); got != 1 {
		t.Fatalf("At short slice zero-extension = %#x", got)
	}

	hello := []byte("hello\x00world")
	if crt.Strlen(hello) != 5 || crt.Strnlen(hello, 3) != 3 {
		t.Fatal("Strlen/Strnlen failed")
	}
	if crt.Strcmp(hello, []byte("hello\x00zzz")) != 0 {
		t.Fatal("Strcmp failed")
	}
	if crt.Strncmp([]byte("abc"), []byte("abd"), 2) != 0 || crt.Strncmp([]byte("abc"), []byte("abd"), 3) >= 0 {
		t.Fatal("Strncmp failed")
	}
	dst := make([]byte, 16)
	crt.Strncpy(dst, []byte("hi\x00xx"), 6)
	crt.Strcat(dst, []byte("!"))
	if !bytes.HasPrefix(dst, []byte("hi!\x00")) {
		t.Fatalf("Strncpy/Strcat = %q", dst)
	}
	if got := crt.Strchr(hello, 'l'); !bytes.HasPrefix(got, []byte("llo")) {
		t.Fatalf("Strchr('l') = %q", got)
	}
	if got := crt.Strchr(hello, 0); len(got) == 0 || got[0] != 0 {
		t.Fatalf("Strchr(0) = %q", got)
	}
	if got := crt.Memchr(hello, 'w', len(hello)); !bytes.HasPrefix(got, []byte("world")) {
		t.Fatalf("Memchr = %q", got)
	}

	table := []int32{2, 4, 6, 8}
	key := int32(6)
	found := crt.Bsearch(&key, table, len(table), func(k, v *int32) int32 { return *k - *v })
	if len(found) != 2 || found[0] != 6 {
		t.Fatalf("Bsearch = %v", found)
	}
}

func TestHelpersAndCType(t *testing.T) {
	t.Parallel()
	if crt.Int(true) != 1 || crt.Int(false) != 0 {
		t.Fatal("Int failed")
	}
	if crt.If(true, "a", "b") != "a" || crt.If(false, "a", "b") != "b" {
		t.Fatal("If failed")
	}
	x := int32(5)
	if crt.Assign(&x, 10) != 10 || x != 10 {
		t.Fatal("Assign failed")
	}
	if crt.PostInc(&x) != 10 || x != 11 || crt.PreInc(&x) != 12 || x != 12 {
		t.Fatal("Inc failed")
	}
	if crt.PostDec(&x) != 12 || x != 11 || crt.PreDec(&x) != 10 || x != 10 {
		t.Fatal("Dec failed")
	}

	// Verify ctype functions handle ASCII, Unicode, and negative (-1) lookahead safely.
	for _, neg := range []int32{-1, -128} {
		if crt.IsSpace(neg) || crt.IsAlpha(neg) || crt.IsDigit(neg) || crt.IsAlnum(neg) ||
			crt.IsBlank(neg) || crt.IsCntrl(neg) || crt.IsXDigit(neg) || crt.IsLower(neg) ||
			crt.IsUpper(neg) || crt.IsPunct(neg) || crt.ASCII(crt.IsAlpha, neg) {
			t.Fatalf("ctype returned true for negative rune %d", neg)
		}
	}
	if !crt.IsSpace(' ') || !crt.IsSpace('\u3000') || crt.IsSpace('\u2007') {
		t.Fatal("IsSpace failed")
	}
	if !crt.IsAlpha('a') || !crt.IsAlpha('한') || crt.IsAlpha('0') {
		t.Fatal("IsAlpha failed")
	}
	if !crt.IsDigit('9') || !crt.IsXDigit('f') || !crt.IsXDigit('A') || crt.IsXDigit('g') {
		t.Fatal("IsDigit/IsXDigit failed")
	}
	if !crt.IsBlank('\t') || crt.IsBlank('\n') || !crt.IsCntrl(0x1f) || !crt.IsPunct('!') {
		t.Fatal("IsBlank/IsCntrl/IsPunct failed")
	}
	if crt.ToUpper('a') != 'A' || crt.ToLower('Z') != 'z' || !crt.IsLower('a') || !crt.IsUpper('A') {
		t.Fatal("case helpers failed")
	}
	if !crt.ASCII(crt.IsAlpha, 'z') || crt.ASCII(crt.IsAlpha, 'é') {
		t.Fatal("ASCII wrapper failed")
	}
}
