package testwait

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const probeFloor = 250 * time.Millisecond

// ProbeSince prints one PROBE line to stderr for a span of at least probeFloor. It is the
// INFRA-9347 twobuild profile probe and is never merged.
func ProbeSince(t testing.TB, kind, what string, began time.Time) {
	d := time.Since(began)
	if d < probeFloor {
		return
	}
	name := "?"
	if t != nil {
		name = t.Name()
	}
	what = strings.ReplaceAll(what, "\n", " ")
	if len(what) > 160 {
		what = what[:160]
	}
	_, _ = fmt.Fprintf(os.Stderr, "PROBE %s %s %.3f %s | %s\n", time.Now().UTC().Format("15:04:05.000"), kind, d.Seconds(), name, what)
}
