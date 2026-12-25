package linktest

import (
	_ "embed"
	"strconv"
	"strings"
)

//go:embed inputs.txt
var inputs string

// Inputs are the inputs, one decimal per line of inputs.txt, on which the leanlink tests also
// compare the Go copy with the linked Lean.
func Inputs() []uint32 {
	var parsed []uint32
	for line := range strings.Lines(inputs) {
		n, err := strconv.ParseUint(strings.TrimSpace(line), 10, 32)
		if err != nil {
			panic(err)
		}
		parsed = append(parsed, uint32(n))
	}
	return parsed
}
