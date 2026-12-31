// Package crt is the C runtime for external scanners that ctogo translated
// to Go: the parts of the standard library, of tree-sitter's array.h and of
// the C operators that they use.
//
// A C pointer to an array is a slice from the element it points to up to the
// capacity of the array, so that its capacity tells the position. Where it
// also moves back it is a Ptr.
package crt

import (
	"bytes"
	"unsafe"
)

type integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

// Array is the Array(T) of array.h. Contents has Capacity elements.
type Array[T any] struct {
	Contents []T
	Size     uint32
	Capacity uint32
}

// Push is array_push.
func (a *Array[T]) Push(v T) {
	if a.Size >= a.Capacity {
		a.Reserve(max(8, a.Capacity*2, a.Size+1))
	}
	a.Contents[a.Size] = v
	a.Size++
}

// Reserve is array_reserve.
func (a *Array[T]) Reserve(n uint32) {
	if n <= a.Capacity {
		return
	}
	if int(n) <= cap(a.Contents) {
		a.Contents = a.Contents[:n]
	} else {
		a.Contents = Realloc(a.Contents, n)
	}
	a.Capacity = n
}

// Delete is array_delete. It keeps the memory for the next Push, because
// scanners delete and refill their arrays before every token.
func (a *Array[T]) Delete() { a.Contents, a.Size, a.Capacity = a.Contents[:0], 0, 0 }

// Renew makes a a copy of b in the memory of a.
func (a *Array[T]) Renew(b Array[T]) {
	a.Delete()
	a.Reserve(b.Size)
	a.Size = uint32(copy(a.Contents, b.Contents[:b.Size]))
}

// Init is array_init.
func (a *Array[T]) Init() { *a = Array[T]{} }

// Realloc is realloc for n elements.
func Realloc[T any, N integer](p []T, n N) []T {
	q := make([]T, n)
	copy(q, p)
	return q
}

// Ptr is a pointer into an array that may move back, even to before the
// array.
type Ptr[T any] struct {
	Array []T
	I     int
}

// At returns the element that p points to.
func (p Ptr[T]) At() *T { return &p.Array[p.I] }

// PostInc is p++.
func (p *Ptr[T]) PostInc() Ptr[T] {
	q := *p
	p.I++
	return q
}

// PostDec is p--.
func (p *Ptr[T]) PostDec() Ptr[T] {
	q := *p
	p.I--
	return q
}

// Ref returns the pointer p as an array of one element.
func Ref[T any](p *T) []T { return unsafe.Slice(p, 1) }

// At is the cast (T *)p. T must not contain pointers.
func At[T integer](p []byte) *T {
	return (*T)(unsafe.Pointer(unsafe.SliceData(p[:unsafe.Sizeof(T(0))])))
}

// view returns the first n bytes of p, whose type must not contain pointers.
func view[T any](p []T, n uint64) []byte {
	size := uint64(unsafe.Sizeof(*new(T)))
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(p[:(n+size-1)/size]))), n)
}

// Memcpy is memcpy and memmove.
func Memcpy[D, S any, N integer](dst []D, src []S, n N) {
	if n > 0 {
		copy(view(dst, uint64(n)), view(src, uint64(n)))
	}
}

// Memset is memset.
func Memset[T any, N integer](p []T, c int32, n N) {
	if n <= 0 {
		return
	}
	b := view(p, uint64(n))
	for i := range b {
		b[i] = byte(c)
	}
}

// Memcmp is memcmp.
func Memcmp[A, B any, N integer](a []A, b []B, n N) int32 {
	if n <= 0 {
		return 0
	}
	return int32(bytes.Compare(view(a, uint64(n)), view(b, uint64(n))))
}

// Strlen is strlen. The end of the array ends the string too.
func Strlen(s []byte) uint64 { return uint64(len(cstring(s))) }

func cstring(s []byte) []byte {
	if before, _, ok := bytes.Cut(s, []byte{0}); ok {
		return before
	}
	return s
}

// Strcmp is strcmp.
func Strcmp(a, b []byte) int32 { return int32(bytes.Compare(cstring(a), cstring(b))) }

// Strncpy is strncpy.
func Strncpy[N integer](dst, src []byte, n N) {
	dst = dst[:n]
	clear(dst[copy(dst, cstring(src)):])
}

// Same is the comparison a == b of pointers into one array.
func Same[T any](a, b []T) bool { return cap(a) == cap(b) }

// Int returns the value of a comparison.
func Int(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// If is c ? a : b for operands without side effects.
func If[T any](c bool, a, b T) T {
	if c {
		return a
	}
	return b
}

// Assign is the expression *p = v.
func Assign[T any](p *T, v T) T {
	*p = v
	return v
}

// PostInc is (*p)++.
func PostInc[T integer](p *T) T {
	v := *p
	*p++
	return v
}

// PostDec is (*p)--.
func PostDec[T integer](p *T) T {
	v := *p
	*p--
	return v
}

// PreInc is ++*p.
func PreInc[T integer](p *T) T {
	*p++
	return *p
}

// PreDec is --*p.
func PreDec[T integer](p *T) T {
	*p--
	return *p
}
