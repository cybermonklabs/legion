//go:build cut_corpus_snapshot

package api

import (
	"flag"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestBuildCutCorpusSnapshot(t *testing.T) {
	if buildCutCorpusOnly != "1" || flag.NArg() != 1 {
		t.Fatal("the snapshot builder needs the private PostgreSQL socket directory")
	}
	socketDir := flag.Arg(0)
	from, err := storetest.BuildBazelTemplate(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	filled := cutScenarioCorpus(t)
	filled.Snapshot = cutCorpusSnapshotName
	if err := storetest.BuildBazelFilled(socketDir, from, filled); err != nil {
		t.Fatal(err)
	}
	t.Logf("sealed %s from %s", filled.Snapshot, from)
}
