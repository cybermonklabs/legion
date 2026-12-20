package api

import "errors"

type conflict struct{}

// parentStatusConflictOf is R24's check of a write's plan.
func parentStatusConflictOf(writer, plan string) (*conflict, error) {
	if writer == "" {
		return nil, errors.New("refused")
	}
	return nil, nil
}
