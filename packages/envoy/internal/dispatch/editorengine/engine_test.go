package editorengine

import (
	"errors"
	"testing"
)

func TestABuildStartsV8OrSaysItHoldsNoEditorCode(t *testing.T) {
	t.Parallel()
	if got, err := Started(); got == "" && !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Started answers %q, %v", got, err)
	}
}
