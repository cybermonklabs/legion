//go:build unix

package processor_test

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
)

var updateGoldens = flag.Bool("update", false, "update golden files")

// settlementGolden is the settled checks envelope the processor published for the check run of
// ciFixture, which each reader of the settlement decodes in its own package: Dispatch's
// decodeWindowSettlement (internal/dispatch/delivery) and the daemon's decodeChecks
// (packages/daemon/internal/intake).
const settlementGolden = "testdata/settlement.golden.json"

// The settlement the processor publishes from the fold it hosts is the one each reader decodes
// (R9): the processor records a check run and publishes the head's settled checks envelope, and
// the test writes that envelope, its identities made fixed, as settlementGolden, byte for byte:
// under -update it rewrites the file, and otherwise it fails with the difference. Each reader's
// own test reads the same file with that reader's production decode
// (TestTheProcessorsSettlementDecodesInTheWindow in internal/dispatch/delivery,
// TestTheProcessorsSettlementDecodesAsAChecksFact in the daemon's internal/intake).
func TestEveryReaderOfTheSettlementDecodesTheFieldsItReads(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	d := githubDelivery{event: ciEvent, id: "a1d2c3e4-0000-4000-8000-000000001301", body: intaketest.GitHubFixture(t, ciFixture)}
	h := ciHead(t, d)
	requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the check run")
	rig.StartProcessor(t, proctest.ProcessorSetup{Fold: true})
	settled := awaitSettlements(t, rig, h, 1)[0]
	require.NoError(t, settled.Validate(), "the processor's settlement is no valid envelope")
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(settled.Payload), &payload), "the settlement's payload is no JSON object")
	for _, field := range []string{"kind", "repo", "number", "sha", "check_runs", "generation", "snapshot", "failed", "cancelled", "skipped"} {
		require.Contains(t, payload, field, "the settlement's payload has no %s", field)
	}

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
