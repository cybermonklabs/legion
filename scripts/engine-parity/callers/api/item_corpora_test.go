//go:build engineparity

package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// The base's own generators supply the rewritten corpus test's inputs; a port would need its
// own proof that it reproduces Go's PCG sequence.
func TestEngineParityItemCorpora(t *testing.T) {
	path := os.Getenv("ENGINE_PARITY_OUT")
	if path == "" {
		t.Skip("the parity driver supplies an output path")
	}
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	writer := bufio.NewWriter(out)
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	for _, corpus := range []struct {
		name  string
		texts []string
	}{
		{"openers", openerLineFenceTexts()},
		{"tabs", tabAndContainerTexts},
		{"random", randomItemTexts(7000)},
	} {
		for index, md := range corpus.texts {
			if err := encoder.Encode(parityCutInput{
				ID:     fmt.Sprintf("item-corpus:%s:%d", corpus.name, index),
				Source: "item-corpus:" + corpus.name,
				MD:     &md,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
