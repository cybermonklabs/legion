package docs

// Scratch for INFRA-7437: the two real documents' room write after the seeding fix, timed with no
// stop, where the stored version is this build's spelling and where it is main's bytes. Never
// merged. It prints ids and counts, never a document's text.

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestZZSeedTiming(t *testing.T) {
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
	defer os.Unsetenv("ZZ_NO_BOUND")
	for scanner.Scan() {
		var record struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"this-build", "main-bytes"} {
			service, artifactID := newTestServiceTo(t, slog.New(slog.DiscardHandler))
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, record.MD)
			if mode == "main-bytes" {
				if _, err := service.store.Pool.Exec(context.Background(), `
					update artifact_versions set markdown = $1
					where artifact_id = $2 and number = (select max(number) from artifact_versions where artifact_id = $2)
				`, record.MD, artifactID); err != nil {
					t.Fatal(err)
				}
			}
			before := versionNumber(t, service, artifactID)
			edited := false
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				for _, block := range tree.Children {
					if block.Type == "paragraph" && len(block.Children) > 0 && block.Children[0].Type == "text" && len(block.Children[0].Marks) == 0 {
						block.Children[0].Text += " edited"
						edited = true
						break
					}
				}
				return tree
			})
			if !edited {
				t.Fatalf("%s: no plain paragraph to edit", record.ID)
			}
			waitForLandedAppends(t, service, artifactID)
			room := liveTree(t, service, artifactID)
			first, err := pmdoc.ZZFirstChoice(room)
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.ZZBoundStart(len(first))
			started := time.Now()
			settleBrowserWrite(t, service, artifactID)
			took := time.Since(started)
			report := pmdoc.ZZBoundEnd()
			fmt.Printf("ZZSEEDTIMING %s %s first=%d unit=%d (%.2fx) time=%v readings=%d calls=%d versions %d -> %d\n", record.ID, mode, len(first),
				report.Unit, float64(report.Unit)/float64(len(first)), took.Round(time.Millisecond), report.Readings, report.Calls, before, versionNumber(t, service, artifactID))
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}
