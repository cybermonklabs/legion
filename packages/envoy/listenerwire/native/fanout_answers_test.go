package native_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMissingNamesEachSliceWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	if got := native.MissingFanoutSlices(nil); !slices.Equal(got, []int{0, 1, 2, 3, 4, 5, 6, 7}) {
		t.Errorf("without an answer the result lacks %v, want each slice", got)
	}
	answers := []native.FanoutAnswer{{Refusal: &native.FanoutRefusal{Code: native.FanoutRefusedAnswerTooLarge}}, {Slice: 3}, {Slice: 3}, {Slice: 7}}
	if got := native.MissingFanoutSlices(answers); !slices.Equal(got, []int{0, 1, 2, 4, 5, 6}) {
		t.Errorf("a refusal, slice 3 twice and slice 7: the result lacks %v, want [0 1 2 4 5 6]", got)
	}
}
