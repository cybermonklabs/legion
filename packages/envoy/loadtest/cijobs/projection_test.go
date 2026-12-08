package cijobs

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRebuiltPayloadsCoverEveryTemplate(t *testing.T) {
	t.Parallel()
	templates, err := payloadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	record := json.RawMessage(`{ "id":9007199254740993, "run_id":9007199254740995, "name":"<x> & y", "steps":[{"number":1}] }`)
	repository := json.RawMessage(`{"id":9007199254740997,"full_name":"owner-a/repo-0001"}`)
	for axis := range templates {
		t.Run(axis, func(t *testing.T) {
			for _, repo := range []json.RawMessage{nil, repository} {
				body, err := RebuildPayload(axis, record, repo)
				if err != nil {
					t.Fatal(err)
				}
				var members map[string]json.RawMessage
				if err = json.Unmarshal(body, &members); err != nil {
					t.Fatal(err)
				}
				kind, _, _ := strings.Cut(axis, ".")
				if !bytes.Contains(members[kind], []byte("9007199254740993")) {
					t.Fatal("integer id was rounded")
				}
				var scratch bytes.Buffer
				n, err := compactLen(members[kind], &scratch)
				if err != nil {
					t.Fatal(err)
				}
				r := 0
				if repo != nil {
					r, err = compactLen(repo, &scratch)
					if err != nil {
						t.Fatal(err)
					}
				}
				want, err := payloadSize(axis, n, r)
				if err != nil || len(body) != want {
					t.Fatalf("%s: rebuilt=%d length-only=%d: %v", axis, len(body), want, err)
				}
			}
		})
	}
}

func TestProjectionUsesCountWeightedSizes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		bins     []WeightedSizeBin
		mean     float64
		p50, max int
	}{
		{"unequal mass", []WeightedSizeBin{{10, 9}, {1000, 1}}, 109, 10, 1000},
		{"unit exact half", []WeightedSizeBin{{10, 1}, {1000, 1}}, 505, 10, 1000},
		{"fractional exact half", []WeightedSizeBin{{10, 0.25}, {1000, 0.25}}, 505, 10, 1000},
		{"fractional above half", []WeightedSizeBin{{10, 0.25}, {1000, 0.75}}, 752.5, 1000, 1000},
	} {
		t.Run(row.name, func(t *testing.T) {
			d, err := distributionFromBins(row.bins)
			if err != nil || d.Stats.Mean == nil || *d.Stats.Mean != row.mean || d.Stats.P50 == nil || *d.Stats.P50 != row.p50 || d.Stats.Max == nil || *d.Stats.Max != row.max {
				t.Fatalf("weighted statistics %+v: %v", d.Stats, err)
			}
		})
	}
	unit := []int{10, 20, 30, 40}
	d, err := distributionFromBins([]WeightedSizeBin{{10, 1}, {20, 1}, {30, 1}, {40, 1}})
	if err != nil || *d.Stats.P50 != NearestRank(unit, 50) {
		t.Fatal("unit weights differ from NearestRank")
	}
	empty, err := distributionFromBins(nil)
	if err != nil || empty.Messages != 0 || empty.Stats.Mean != nil || empty.Stats.P50 != nil || empty.Stats.Max != nil {
		t.Fatal("empty distribution became numeric")
	}
}
