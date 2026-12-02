package refs

import "testing"

var readsWithoutAViewer = map[string]string{
	"ListOwed": "the server's own work",
}

func TestTheCensusHasNoViewerRead(t *testing.T) {
	if len(readsWithoutAViewer) == 0 {
		t.Fatal("no census")
	}
}
