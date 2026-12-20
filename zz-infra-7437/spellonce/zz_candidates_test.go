package pmdoc

// Throwaway for INFRA-7437: the selection of the export's candidate versions, counted again. A
// version is a candidate where its stored text, read as a room holds it (ParseRendering), holds a
// node of the five writers that the speller searches (holdsCandidate). Never committed. It prints
// ids and counts, never a document's text.

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func TestZZCandidates(t *testing.T) {
	file, err := os.Open(os.Getenv("ZZ_EXPORT"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(os.Getenv("ZZ_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<20), 64<<20)
	versions, unread, candidates := 0, 0, 0
	for scanner.Scan() {
		var record struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		versions++
		tree, err := ParseRendering(record.MD)
		if err != nil {
			unread++
			fmt.Fprintf(out, "unread %s\n", record.ID)
			continue
		}
		if holdsCandidate(tree) {
			candidates++
			fmt.Fprintf(out, "candidate %s\n", record.ID)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("ZZCANDIDATES versions=%d unread=%d candidates=%d\n", versions, unread, candidates)
}
