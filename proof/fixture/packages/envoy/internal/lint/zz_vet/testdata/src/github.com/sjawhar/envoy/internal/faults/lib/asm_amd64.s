#include "textflag.h"

TEXT ·Add(SB),NOSPLIT,$0-8
	MOVQ a+0(FP), AX
	RET
