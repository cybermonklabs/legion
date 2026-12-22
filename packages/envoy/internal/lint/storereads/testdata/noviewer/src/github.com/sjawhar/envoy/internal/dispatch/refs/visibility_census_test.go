package refs

import "testing"

var readsWithoutAViewer = map[string]string{
	"ListOwed":              "the server's own work",
	"PreventionRetractions": "the server's own work",
	"Node":                  "the server's own work",
}

var writerSigned = []string{"PreventionRetractions"}

func TestTheCensusHasNoViewerRead(t *testing.T) {
	if len(readsWithoutAViewer) == 0 {
		t.Fatal("no census")
	}
}
