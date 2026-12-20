package api

import (
	"context"
	"testing"
)

func TestASearch(t *testing.T) {
	if err := (&server{}).searchAnswer(context.Background()); err != nil {
		t.Fatal(err)
	}
}
