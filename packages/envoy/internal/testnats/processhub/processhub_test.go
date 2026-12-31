package processhub_test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats/processhub"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestAHubRunsOneCalloutAtATime(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	hub := processhub.Start(t, processhub.Config{
		Binaries: processhub.FindBinaries(t, filepath.Join("..", "..", "..")),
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
	require.ErrorIs(t, hub.StartCallout(t, args...), processhub.ErrCalloutRuns)
	hub.StopCallout(t)
	require.NoError(t, hub.StartCallout(t, args...), "a calloutd started once the first had stopped")
}
