package upkeeptest

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// The file the harness writes is the one the server's fixed gauge decodes, and Passing admits a
// four-worker rebuild of a large scratch index under every guard of R8; the same file with an error
// is a failed reading, which refuses on the gauge guard.
func TestTheWrittenGaugeIsTheReadingTheFixedGaugeDecodes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gauge.json")
	if err := WriteGauge(path, Passing()); err != nil {
		t.Fatal(err)
	}
	reading, err := dbgauge.Fixed{Path: path}.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if reading.ProvisionedBytes != 1024*gib || reading.FreeBytes != 724*gib || reading.CurrentCores != 32 {
		t.Fatalf("decoded %+v", reading)
	}
	if busy := reading.BusyCores; busy < 1.59 || busy > 1.61 {
		t.Fatalf("busy cores %v, want 32 × 0.05", busy)
	}
	in := indexupkeep.GuardInput{Statement: indexupkeep.StatementRebuild, Reading: &reading, Now: time.Now(), CPUBar: 0.6,
		StatementCores: 5, IndexBytes: 300 * gib, DiskFactor: 2.0, FreezeThreshold: 1 << 40}
	if a := indexupkeep.Admit(in); !a.Admitted {
		t.Fatalf("Passing refused on %s: %v", a.Guard, a.Reading)
	}
	failing := Passing()
	failing.Error = "monitoring answered 503"
	if err := WriteGauge(path, failing); err != nil {
		t.Fatal(err)
	}
	_, err = dbgauge.Fixed{Path: path}.Read(context.Background())
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("a failing gauge read %v", err)
	}
	in.Reading, in.GaugeErr = nil, err
	if a := indexupkeep.Admit(in); a.Admitted || a.Guard != indexupkeep.GuardGauge {
		t.Fatalf("a failing gauge admitted or refused on %s", a.Guard)
	}
}

func TestALeftoverIsNamedForItsIndex(t *testing.T) {
	long := strings.Repeat("x", 60)
	for _, row := range []struct {
		index, name string
		want        bool
	}{
		{"embeddings_cosine", "embeddings_cosine_ccnew", true},
		{"embeddings_cosine", "embeddings_cosine_ccold", true},
		{"embeddings_cosine", "embeddings_cosine_ccnew2", true},
		{"embeddings_cosine", "embeddings_cosine_issue_ccnew", false},
		{"embeddings_cosine_issue", "embeddings_cosine_ccnew", false},
		{"embeddings_cosine", "embeddings_cosine", false},
		{"embeddings_cosine", "embeddings_cosine_ccnewer", false},
		// PostgreSQL cuts the index's name so the leftover's whole name fits in 63 bytes.
		{long + "abc", long[:57] + "_ccnew", true},
		{long + "abc", long[:56] + "_ccnew", false},
	} {
		if got := LeftoverOf(row.index, row.name); got != row.want {
			t.Errorf("LeftoverOf(%q, %q) = %v, want %v", row.index, row.name, got, row.want)
		}
	}
	indexes := []Index{{Name: "t_hnsw_ccnew", Valid: false}, {Name: "t_hnsw_ccold", Valid: true}, {Name: "t_other_ccnew", Valid: false}}
	if got := Leftovers(indexes, []string{"t_hnsw"}); len(got) != 1 || got[0].Name != "t_hnsw_ccnew" {
		t.Fatalf("Leftovers = %+v, want the invalid t_hnsw_ccnew alone", got)
	}
}

// Lines reads what slog's text handler writes, so a quoted value with spaces is one field, and it
// leaves out a line still being written.
func TestLinesReadsTheServersCompleteLinesOfOneMessage(t *testing.T) {
	var out strings.Builder
	log := slog.New(slog.NewTextHandler(&out, nil))
	log.Info(indexupkeep.LineRefused, "table", "public.t", "guard", "load", "reading", "busy_cores=9 bar=0.6")
	log.Info(indexupkeep.LineRefused, "table", "public.u", "guard", "disk")
	log.Info(indexupkeep.LineStarted, "table", "public.t")
	raw := out.String() + `time=2026-12-17T00:00:00Z level=INFO msg="dispatch: index upkeep refused" table=public.t`
	got := Lines(raw, indexupkeep.LineRefused, "public.t")
	if len(got) != 1 || got[0].Field("guard") != "load" || got[0].Field("reading") != "busy_cores=9 bar=0.6" {
		t.Fatalf("Lines = %q", got)
	}
	if !got[0].Has("guard") || got[0].Has("outcome") {
		t.Fatalf("Has misreads %q", got[0])
	}
	if all := Lines(raw, indexupkeep.LineRefused, ""); len(all) != 2 {
		t.Fatalf("Lines without a table = %q", all)
	}
}
