//go:build arm64

#include "textflag.h"

// func shiftCopy(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32)
TEXT ·shiftCopy(SB), NOSPLIT, $0-36
	MOVD	dst+0(FP), R0
	MOVD	src+8(FP), R1
	MOVD	n+16(FP), R2
	MOVWU	d0+24(FP), R3
	MOVWU	d1+28(FP), R4
	MOVWU	d2+32(FP), R5

	// V0 = [d0, d1, d2, 0] (four 32-bit lanes)
	VEOR	V0.B16, V0.B16, V0.B16
	VMOV	R3, V0.S[0]
	VMOV	R4, V0.S[1]
	VMOV	R5, V0.S[2]

	CMP	$4, R2
	BLT	tail

loop4:
	VLD1.P	64(R1), [V1.S4, V2.S4, V3.S4, V4.S4]
	VADD	V0.S4, V1.S4, V1.S4
	VADD	V0.S4, V2.S4, V2.S4
	VADD	V0.S4, V3.S4, V3.S4
	VADD	V0.S4, V4.S4, V4.S4
	VST1.P	[V1.S4, V2.S4, V3.S4, V4.S4], 64(R0)
	SUB	$4, R2, R2
	CMP	$4, R2
	BGE	loop4

tail:
	CBZ	R2, done

loop1:
	VLD1.P	16(R1), [V1.S4]
	VADD	V0.S4, V1.S4, V1.S4
	VST1.P	[V1.S4], 16(R0)
	SUBS	$1, R2, R2
	BNE	loop1

done:
	RET
