#include "textflag.h"

// func raw(path *byte) int64
TEXT ·raw(SB), NOSPLIT, $0-16
	MOVQ $-100, DI
	MOVQ path+0(FP), SI
	MOVQ $0, DX
	MOVQ $0, R10
	MOVQ $257, AX
	SYSCALL
	NOP
	MOVQ AX, ret+8(FP)
	RET
