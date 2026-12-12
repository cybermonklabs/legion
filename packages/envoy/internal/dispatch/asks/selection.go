package asks

import (
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SelectedOptions reports whether selected names distinct labels offered by options.
func SelectedOptions(options []model.AskOption, selected []string) bool {
	for index, label := range selected {
		if slices.Contains(selected[:index], label) {
			return false
		}
		found := false
		for _, option := range options {
			if option.Label == label {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// ValidateSelection enforces an ask's choice count and unique option labels.
func ValidateSelection(options []model.AskOption, multiple bool, selected []string) error {
	if !multiple && len(selected) > 1 {
		return errors.New("single-select asks accept at most one selected answer")
	}
	if !SelectedOptions(options, selected) {
		return errors.New("selected answers must be ask option labels")
	}
	return nil
}
