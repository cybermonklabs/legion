package full

/*
#include <stdlib.h>

static int answer(void) { return 42; }
*/
import "C"

// CAnswer returns what C answers.
func CAnswer() int { return int(C.answer()) }
