package followers

import (
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Missing is the slices from which answers holds no answer, a refusal being none.
func Missing(answers []native.FanoutAnswer) []int {
	var missing []int
	for slice := range native.FanoutSlices {
		if !slices.ContainsFunc(answers, func(a native.FanoutAnswer) bool { return a.Refusal == nil && a.Slice == uint64(slice) }) {
			missing = append(missing, slice)
		}
	}
	return missing
}

func refusal(code, format string, args ...any) native.FanoutAnswer {
	return native.FanoutAnswer{V: native.FanoutQuestionVersion, Refusal: &native.FanoutRefusal{Code: code, Reason: fmt.Sprintf(format, args...)}}
}
