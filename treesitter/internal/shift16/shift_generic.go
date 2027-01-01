//go:build !arm64 && !amd64

package shift16

import "unsafe"

func shiftCopy(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32) {
	shiftCopyScalar(dst, src, n, d0, d1, d2)
}
