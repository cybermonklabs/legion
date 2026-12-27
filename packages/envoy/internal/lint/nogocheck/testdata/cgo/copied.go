package copied

/*
void nogocheck_take(void *p);
*/
import "C"

import "unsafe"

func Take(p *int32) {
	C.nogocheck_take(unsafe.Pointer(p))
}
