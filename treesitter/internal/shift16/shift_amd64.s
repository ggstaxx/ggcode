//go:build amd64

#include "textflag.h"

// func cpuidHasAVX2() bool
// Reports whether both the CPU and OS support AVX2 (Intel SDM §14.7.1):
// max leaf >= 7, leaf 1 ECX has OSXSAVE+AVX, XCR0 saves XMM+YMM, and leaf 7
// subleaf 0 EBX has AVX2.
TEXT ·cpuidHasAVX2(SB), NOSPLIT, $0-1
	XORL	AX, AX
	CPUID
	CMPL	AX, $7
	JL	noavx2

	MOVL	$1, AX
	CPUID
	ANDL	$0x18000000, CX
	CMPL	CX, $0x18000000
	JNE	noavx2

	XORL	CX, CX
	XGETBV
	ANDL	$0x6, AX
	CMPL	AX, $0x6
	JNE	noavx2

	MOVL	$7, AX
	XORL	CX, CX
	CPUID
	TESTL	$0x20, BX
	JZ	noavx2

	MOVB	$1, ret+0(FP)
	RET

noavx2:
	MOVB	$0, ret+0(FP)
	RET

// func shiftCopySSE2(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32)
TEXT ·shiftCopySSE2(SB), NOSPLIT, $0-36
	MOVQ	dst+0(FP), DI
	MOVQ	src+8(FP), SI
	MOVQ	n+16(FP), CX

	// X0 = [d0, d1, d2, 0]
	MOVL	d0+24(FP), AX
	MOVL	d1+28(FP), DX
	SHLQ	$32, DX
	ORQ	DX, AX
	MOVQ	AX, X0
	MOVL	d2+32(FP), AX
	MOVQ	AX, X1
	PUNPCKLQDQ	X1, X0

	CMPQ	CX, $4
	JL	tail

loop4:
	MOVOU	0(SI), X1
	MOVOU	16(SI), X2
	MOVOU	32(SI), X3
	MOVOU	48(SI), X4
	PADDD	X0, X1
	PADDD	X0, X2
	PADDD	X0, X3
	PADDD	X0, X4
	MOVOU	X1, 0(DI)
	MOVOU	X2, 16(DI)
	MOVOU	X3, 32(DI)
	MOVOU	X4, 48(DI)
	ADDQ	$64, SI
	ADDQ	$64, DI
	SUBQ	$4, CX
	CMPQ	CX, $4
	JGE	loop4

tail:
	TESTQ	CX, CX
	JZ	done

loop1:
	MOVOU	(SI), X1
	PADDD	X0, X1
	MOVOU	X1, (DI)
	ADDQ	$16, SI
	ADDQ	$16, DI
	DECQ	CX
	JNZ	loop1

done:
	RET

// func shiftCopyAVX2(dst, src unsafe.Pointer, n int, d0, d1, d2 uint32)
TEXT ·shiftCopyAVX2(SB), NOSPLIT, $0-36
	MOVQ	dst+0(FP), DI
	MOVQ	src+8(FP), SI
	MOVQ	n+16(FP), CX

	// X0 = [d0, d1, d2, 0]; Y0 = [X0, X0]
	MOVL	d0+24(FP), AX
	MOVL	d1+28(FP), DX
	SHLQ	$32, DX
	ORQ	DX, AX
	VMOVQ	AX, X0
	MOVL	d2+32(FP), AX
	VMOVQ	AX, X1
	VPUNPCKLQDQ	X1, X0, X0
	VINSERTI128	$1, X0, Y0, Y0

	CMPQ	CX, $8
	JL	check2

loop8:
	VMOVDQU	0(SI), Y1
	VMOVDQU	32(SI), Y2
	VMOVDQU	64(SI), Y3
	VMOVDQU	96(SI), Y4
	VPADDD	Y0, Y1, Y1
	VPADDD	Y0, Y2, Y2
	VPADDD	Y0, Y3, Y3
	VPADDD	Y0, Y4, Y4
	VMOVDQU	Y1, 0(DI)
	VMOVDQU	Y2, 32(DI)
	VMOVDQU	Y3, 64(DI)
	VMOVDQU	Y4, 96(DI)
	ADDQ	$128, SI
	ADDQ	$128, DI
	SUBQ	$8, CX
	CMPQ	CX, $8
	JGE	loop8

check2:
	CMPQ	CX, $2
	JL	tail1

loop2:
	VMOVDQU	(SI), Y1
	VPADDD	Y0, Y1, Y1
	VMOVDQU	Y1, (DI)
	ADDQ	$32, SI
	ADDQ	$32, DI
	SUBQ	$2, CX
	CMPQ	CX, $2
	JGE	loop2

tail1:
	TESTQ	CX, CX
	JZ	done
	VMOVDQU	(SI), X1
	VPADDD	X0, X1, X1
	VMOVDQU	X1, (DI)

done:
	VZEROUPPER
	RET
