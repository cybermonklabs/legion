package cg

// static void take(void *p) {}
import "C"

import "unsafe"

func Take() {
	ch := make(chan int)
	C.take(*(*unsafe.Pointer)(unsafe.Pointer(&ch)))
}

func Number() C.int { return 1 }

type structtagCgo struct {
	A int `json:planted`
}
