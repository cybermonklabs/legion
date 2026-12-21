package specform

import "regexp"

// A planted code-rule violation (parity control, not for merge).
var plantedPattern = regexp.MustCompile("planted")
