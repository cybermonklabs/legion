//go:build unix

package processor_test

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cistore"
)

var updateGoldens = flag.Bool("update", false, "update golden files")

// settlementGolden is the settled checks envelope the processor published for the synthetic
// windowCheck observations (merge_window_test.go), which each reader of the settlement decodes in
// its own package: Dispatch's decodeWindowSettlement (internal/dispatch/delivery) and the daemon's
// decodeChecks (packages/daemon/internal/intake).
const settlementGolden = "testdata/settlement.golden.json"

// The settlement the processor publishes from the fold it hosts is the one each reader decodes
// (R9): the processor records the synthetic windowCheck observations and publishes the head's
// settled checks envelope, and the test writes that envelope, its identities made fixed, as
// settlementGolden, byte for byte: under -update it rewrites the file, and otherwise it fails with
// the difference. Each reader's own test reads the same file with that reader's production decode
// (TestTheProcessorsSettlementDecodesInTheWindow in internal/dispatch/delivery,
// TestTheProcessorsSettlementDecodesAsAChecksFact in the daemon's internal/intake).
func TestEveryReaderOfTheSettlementDecodesTheFieldsItReads(t *testing.T) {
	t.Parallel()
	w := newWindowRig(t)
	w.start(t, "settlement-golden", "", false)

	// Keep one check running while recording distinct failed and cancelled checks so the hosted
	// fold advances Generation naturally through cistore.sealRecord without settling early.
	w.observe(t, windowCheck("build", 1000001, "", "2026-12-10T12:00:00Z", ""))
	w.observe(t, windowCheck("lint", 1000002, "failure", "2026-12-10T12:00:01Z", ""))
	w.observe(t, windowCheck("smoke", 1000003, "cancelled", "2026-12-10T12:00:02Z", ""))
	require.Empty(t, settlementsOf(t, w.rig, windowHeadOf), "the head settled while build was still running")
	w.observe(t, windowCheck("build", 1000001, "success", "2026-12-10T12:00:03Z", ""))

	w.until(t, "the head to settle with all three runs", func() bool {
		return len(settlementsOf(t, w.rig, windowHeadOf)) == 1
	})
	settled := settlementsOf(t, w.rig, windowHeadOf)[0]
	require.NoError(t, settled.Validate(), "the processor's settlement is no valid envelope")
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(settled.Payload), &payload), "the settlement's payload is no JSON object")
	for _, field := range []string{"kind", "repo", "number", "sha", "check_runs", "generation", "snapshot", "failed", "cancelled", "skipped"} {
		require.Contains(t, payload, field, "the settlement's payload has no %s", field)
	}
	var summary cistore.Summary
	require.NoError(t, json.Unmarshal([]byte(settled.Payload), &summary))
	require.Equal(t, []cistore.CheckRunRef{
		{Name: "build", ID: 1000001, Conclusion: "success"},
		{Name: "lint", ID: 1000002, Conclusion: "failure"},
		{Name: "smoke", ID: 1000003, Conclusion: "cancelled"},
	}, summary.CheckRuns)
	require.Equal(t, uint64(3), summary.Generation)
	require.NotEmpty(t, summary.Snapshot)
	require.Equal(t, 1, summary.Failed.Count)
	require.Equal(t, []string{"lint"}, summary.Failed.Checks)
	require.Equal(t, 1, summary.Cancelled.Count)
	require.Equal(t, []string{"smoke"}, summary.Cancelled.Checks)

	// The identities each publish mints afresh, made fixed so the golden holds every other byte.
	settled.EventID, settled.SourceEventID, settled.TraceID = "event-id", "source-event-id", "trace-id"
	settled.IssuedAt = 1
	written, err := json.MarshalIndent(settled, "", "  ")
	require.NoError(t, err)
	written = append(written, '\n')
	if *updateGoldens {
		require.NoError(t, os.MkdirAll(filepath.Dir(settlementGolden), 0o755))
		require.NoError(t, os.WriteFile(settlementGolden, written, 0o644))
	}
	golden, err := os.ReadFile(settlementGolden)
	require.NoError(t, err, "read %s; run the test with -update to write it", settlementGolden)
	require.Equal(t, string(golden), string(written), "the processor's settlement differs from %s; run the test with -update where the change is intended", settlementGolden)
}
