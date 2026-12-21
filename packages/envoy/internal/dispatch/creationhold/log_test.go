package creationhold

import (
	"bytes"
	"flag"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// updateFixture is this package's -update flag: it rewrites the fixture from the writers rather
// than comparing them.
var updateFixture = flag.Bool("update", false, "rewrite packages/dispatch/e2e/acceptance/fixtures/creation-hold-lines.jsonl from the line writers")

// fixturePath is the lines c-daemons-first's tools parse (packages/dispatch/e2e/acceptance), as
// Dispatch's stderr JSON logger writes them.
const fixturePath = "../../../../dispatch/e2e/acceptance/fixtures/creation-hold-lines.jsonl"

// fixtureLines writes one line of each kind c-daemons-first reads from Dispatch's stderr, each
// through its real writer: this package's declaration and landing lines and the store's
// storage-guard refusal (store.WriteGuardRefusedLine), to a JSON logger as the native cost
// receipts' stderr stream is (githubrate.ReceiptStream).
func fixtureLines() []byte {
	var written bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&written, nil))
	at := time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC)
	writeDeclaration(log, "fixture-revision", "D1", nil, new(GateBlocksFromDispatch), at)
	WriteLanding(log, "fixture-revision", "edits", at.Add(time.Minute), Hold{
		At:   at.Add(time.Minute),
		Rows: []DaemonRow{{Project: "D1", Contract: new(GateBlocksFromDispatch)}, {Project: "D2", Contract: new(GateBlocksFromDispatch + 1)}},
		Declared: []Declaration{
			{Project: "D1", Contract: new(GateBlocksFromDispatch)},
			{Project: "D2", Contract: new(GateBlocksFromDispatch + 1)},
			{Project: "UNNAMED"},
		},
	})
	store.WriteGuardRefusedLine(log, "fixture-revision", "doc_updates", at.Add(2*time.Minute))
	return written.Bytes()
}

func TestTheLogLineFixtureIsWhatTheWritersWrite(t *testing.T) {
	t.Parallel()
	written := fixtureLines()
	if *updateFixture {
		if err := os.WriteFile(fixturePath, written, 0o644); err != nil {
			t.Fatalf("write %s: %v", fixturePath, err)
		}
		return
	}
	committed, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", fixturePath, err)
	}
	if !bytes.Equal(committed, written) {
		t.Fatalf("%s holds\n%s\nand the writers write\n%s\nrun this test with -update to write it again", fixturePath, committed, written)
	}
}
