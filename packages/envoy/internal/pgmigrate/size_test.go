package pgmigrate

import (
	"bytes"
	"os"
	"testing"
)

// TestExemptAndBoundedWritesHoldAtMostAThousandLines holds exempt.go and bounded_writes.go, the
// census's two largest guards, to the 1,000 lines that dispatch://INFRA-7374's requirement states,
// failing with each file's name and count above it. It names no other file of the package: scanl.go
// is the exception, since it transcribes PostgreSQL's scan.l in its own order and stays whole
// (dispatch://INFRA-6722's answer to F-dispatch-server-231).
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
