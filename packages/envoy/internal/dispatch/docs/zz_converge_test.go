package docs

// Scratch for INFRA-7437: does a room write of a real document's tree settle, or defer and repair
// again with no edit? Never merged. It prints ids, counts, writers and shapes, never a document's
// text.

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestZZRealConvergence(t *testing.T) {
	path := os.Getenv("ZZ_REAL")
	if path == "" {
		t.Skip("ZZ_REAL names no documents")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<20), 64<<20)
	os.Setenv("ZZ_NO_BOUND", "1")
	os.Setenv("ZZ_STACKS", "0")
	os.Setenv("ZZ_SETTLE_TRACE", "1")
	defer os.Unsetenv("ZZ_NO_BOUND")
	defer os.Unsetenv("ZZ_SETTLE_TRACE")
	for scanner.Scan() {
		var record struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		tree, err := pmdoc.ParseRendering(record.MD)
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.EnsureBlockIDs(tree)
		service, artifactID := newTestServiceTo(t, slog.New(slog.DiscardHandler))
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "Start.\n")
		settleBrowserWrite(t, service, artifactID)
		editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
		waitForLandedAppends(t, service, artifactID)
		for round := 1; round <= 3; round++ {
			before := versionNumber(t, service, artifactID)
			fmt.Printf("ZZCONV %s settlement %d (%s)\n", record.ID, round, map[bool]string{true: "after the room write", false: "no edit"}[round == 1])
			settleBrowserWrite(t, service, artifactID)
			fmt.Printf("ZZCONV %s settlement %d: versions %d -> %d\n", record.ID, round, before, versionNumber(t, service, artifactID))
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}
