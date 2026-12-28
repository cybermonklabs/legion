//go:build measure && speed && !speedhead

package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// speedEmbedBound is how long main's search waits for its query embedding.
const speedEmbedBound = searchEmbedTimeout

// speedArmInput is input: main sends one embedding call and has no vector arms.
func speedArmInput(t *testing.T, arm string, input DepsInput, _ embed.Embedder) DepsInput {
	t.Helper()
	if arm != speedArmMain {
		t.Fatalf("main's build measures the arm %s alone; %s is %q", speedArmMain, speedArmEnv, arm)
	}
	return input
}
