// Package shift16 provides SIMD-accelerated fused copy-and-add relocation for
// slices of 16-byte records (such as lr.Node and treesitter.rawCapture) whose
// first three uint32 words are shifted by (d0, d1, d2) while bytes 12..15 are
// preserved unchanged.
package shift16

import "unsafe"

// Copy copies len(src) 16-byte records from src into dst, adding (d0, d1, d2)
// to the first three uint32 words of each record and keeping bytes 12..15
// unchanged. dst and src must not overlap, len(dst) must be >= len(src), and
// unsafe.Sizeof(T) must be 16.
func Copy[T any](dst, src []T, d0, d1, d2 uint32) {
	if unsafe.Sizeof(*new(T)) != 16 {
		panic("shift16: element size must be 16 bytes")
	}
	n := len(src)
	if n == 0 {
		return
	}
	if len(dst) < n {
		panic("shift16: destination shorter than source")
	}
	if d0 == 0 && d1 == 0 && d2 == 0 {
		copy(dst, src)
		return
	}
	shiftCopy(unsafe.Pointer(&dst[0]), unsafe.Pointer(&src[0]), n, d0, d1, d2)
}

type words4 [4]uint32

func shiftCopyScalar(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32) {
	d := unsafe.Slice((*words4)(dst), n)
	s := unsafe.Slice((*words4)(src), n)
	for i := range s {
		v := s[i]
		d[i] = words4{v[0] + d0, v[1] + d1, v[2] + d2, v[3]}
	}
}
