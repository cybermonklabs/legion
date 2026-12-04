package api

import (
	"errors"
	"testing"
)

func TestFixture(t *testing.T) {
	t.Parallel()
	writeError(nil, nil, code, errors.New("fixture error").Error()) // allowed: test file
}
