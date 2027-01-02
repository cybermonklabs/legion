package editorengine

import (
	"errors"
	"testing"
)

func TestABuildMakesAnEngineOrSaysItHoldsNoEditorCode(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine, err := New(Config{Instances: 1})
	if engine != nil {
		engine.Close()
	} else if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("New answers %v", err)
	}
}
