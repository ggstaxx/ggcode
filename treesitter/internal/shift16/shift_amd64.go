//go:build amd64

package shift16

import "unsafe"

var hasAVX2 = cpuidHasAVX2()

func shiftCopy(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32) {
	if hasAVX2 && n >= 2 {
		shiftCopyAVX2(dst, src, n, d0, d1, d2)
		return
	}
	shiftCopySSE2(dst, src, n, d0, d1, d2)
}

func cpuidHasAVX2() bool

//go:noescape
func shiftCopySSE2(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32)

//go:noescape
func shiftCopyAVX2(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32)
