//go:build arm64

package shift16

import "unsafe"

//go:noescape
func shiftCopy(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32)
