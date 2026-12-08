package pgmigrate

import (
	"bytes"
	"os"
	"testing"
)

// TestExemptAndBoundedWritesHoldAtMostAThousandLines holds the census's exempt.go and
// bounded_writes.go guards to 1,000 lines each, failing with each file's name and count above it.
// It caps no other file of the package.
func TestExemptAndBoundedWritesHoldAtMostAThousandLines(t *testing.T) {
	t.Parallel()

	const maxLines = 1000
	for _, file := range []string{"exempt.go", "bounded_writes.go"} {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			lines := bytes.Count(data, []byte{'\n'})
			if len(data) > 0 && data[len(data)-1] != '\n' {
				lines++
			}
			if lines > maxLines {
				t.Errorf("%s holds %d lines, at most %d allowed", file, lines, maxLines)
			}
		})
	}
}
