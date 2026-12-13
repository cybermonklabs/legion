//go:build !cgo

package mdengine

import (
	"context"
	"errors"
	"testing"
)

func TestABuildWithoutCGOAnswersErrUnavailable(t *testing.T) {
	if Available() {
		t.Fatal("Available is true in a build without cgo")
	}
	engine, err := New(Config{})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("New answered %v", err)
	}
	if err := engine.Install(nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Install answered %v", err)
	}
	if _, err := engine.Read(context.Background(), "text", ReadPolicy{}, false); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Read answered %v", err)
	}
	if _, err := engine.Write(context.Background(), nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Write answered %v", err)
	}
	if _, err := engine.WriteWithin(context.Background(), nil, WriteLimits{Ceiling: 1}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("WriteWithin answered %v", err)
	}
	if _, err := engine.WriteAttributes(context.Background(), "ask", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("WriteAttributes answered %v", err)
	}
	engine.Close()
}
