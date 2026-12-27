package processhub_test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// TestAHubRunsOneCalloutAtATime: every calloutd queue-subscribes to $SYS.REQ.USER.AUTH in one
// group, so two at once would each answer some connects, each into its own account. The hub
// refuses a second calloutd while its first still runs, and starts one again once that one is
// stopped. It fails where StartCallout starts a second calloutd beside the first.
func TestAHubRunsOneCalloutAtATime(t *testing.T) {
	t.Parallel()
	bin := processhub.FindBinaries(t, filepath.Join("..", "..", ".."))
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	hub := processhub.Start(t, processhub.Config{
		Binaries: bin,
		Name:     "processhub",
		Keys:     keys,
		Authorization: testnats.CalloutAuthorization(keys,
			testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}}),
		AdminSeed: adminSeed,
	})
	tokens := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tokens, "system:serviceaccount:processhub:topology"), []byte(rand.Text()+"\n"), 0o600))
	args := []string{"-services", "topology/-/*=system:serviceaccount:processhub:topology", "-service-tokens", tokens}

	require.NoError(t, hub.StartCallout(t, args...))
	running := hub.Callout()
	require.ErrorIs(t, hub.StartCallout(t, args...), processhub.ErrCalloutRuns)
	require.Same(t, running, hub.Callout(), "the refused start replaced the running calloutd")
	hub.StopCallout(t)
	select {
	case <-running.Exited:
	default:
		t.Fatal("StopCallout returned while its calloutd still runs")
	}
	require.NoError(t, hub.StartCallout(t, args...), "a calloutd started once the first had stopped")
}
