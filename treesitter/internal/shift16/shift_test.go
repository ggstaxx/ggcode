package shift16

import (
	"slices"
	"testing"
	"unsafe"
)

type rec16 struct {
	a, b, c uint32
	meta    uint32
}

func TestCopyMatchesScalar(t *testing.T) {
	t.Parallel()
	deltas := [][3]uint32{
		{0, 0, 0},
		{1, 1, 2},
		{0xffffffff, 0xffffffff, 0xfffffffe}, // negative offsets (-1, -1, -2) via uint32 wrap
		{123456, 789012, 345678},
	}
	for _, d := range deltas {
		for n := 0; n <= 65; n++ {
			src := make([]rec16, n)
			for i := range src {
				src[i] = rec16{
					a:    uint32(i*7 + 1),
					b:    uint32(i*13 + 0xfffffff0),
					c:    uint32(i*17 + 3),
					meta: uint32(0xdead0000 | i),
				}
			}
			got := make([]rec16, n)
			want := make([]rec16, n)
			Copy(got, src, d[0], d[1], d[2])
			if n > 0 {
				shiftCopyScalar(unsafe.Pointer(&want[0]), unsafe.Pointer(&src[0]), n, d[0], d[1], d[2])
			}
			if !slices.Equal(got, want) {
				t.Fatalf("n=%d deltas=%v:\ngot  %v\nwant %v", n, d, got, want)
			}
		}
	}
}

func BenchmarkShiftCopy(b *testing.B) {
	const n = 4096
	src := make([]rec16, n)
	dst := make([]rec16, n)
	for i := range src {
		src[i] = rec16{uint32(i), uint32(i + 5), uint32(i + 1), 0x12345678}
	}
	b.Run("simd", func(b *testing.B) {
		b.SetBytes(int64(n * 16))
		for range b.N {
			Copy(dst, src, 10, 10, 3)
		}
	})
	b.Run("scalar", func(b *testing.B) {
		b.SetBytes(int64(n * 16))
		for range b.N {
			shiftCopyScalar(unsafe.Pointer(&dst[0]), unsafe.Pointer(&src[0]), n, 10, 10, 3)
		}
	})
}
