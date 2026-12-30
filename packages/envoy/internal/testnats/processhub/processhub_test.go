package processhub_test

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestAMemberStartsAgainOnItsStoreWithAnotherFile(t *testing.T) {
	t.Parallel()
	adminSeed, adminKey := testnats.User(t)
	addedSeed, addedKey := testnats.User(t)
	file := func(keys ...string) string {
		users := make([]string, len(keys))
		for i, key := range keys {
			users[i] = fmt.Sprintf("{ nkey: %q }", key)
		}
		return fmt.Sprintf("lame_duck_duration: \"30s\"\nlame_duck_grace_period: \"100ms\"\nauthorization { users: [ %s ] }\n", strings.Join(users, ", "))
	}
	hub := processhub.Start(t, processhub.Config{
		Binaries:      processhub.FindBinaries(t, filepath.Join("..", "..", "..")),
		Name:          "restart",
		Authorization: file(adminKey),
		AdminSeed:     adminSeed,
	})
	admin, err := testnats.ConnectSeed(t, hub.URLs[1], adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: "KEPT", Subjects: []string{"kept"}, Storage: nats.FileStorage, Replicas: 3})
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.Publish("kept", []byte("before the restart"))
	require.NoError(t, err)
	_, err = testnats.ConnectSeed(t, hub.URLs[0], addedSeed)
	require.ErrorIs(t, err, nats.ErrAuthorization, "the first file does not name this user")

	hub.Restart(t, 0, file(adminKey, addedKey))

	added, err := testnats.ConnectSeed(t, hub.URLs[0], addedSeed)
	require.NoError(t, err, "the second file names this user")
	t.Cleanup(added.Close)
	testwait.Until(t, "the restarted member to hold the message stored before", func() (string, bool) {
		var info struct {
			Accounts []struct {
				Streams []struct {
					Name  string
					State struct{ Messages uint64 }
				} `json:"stream_detail"`
			} `json:"account_details"`
		}
		if err := hub.Monitor(0, "/jsz?acc=%24G&streams=true", &info); err != nil {
			return err.Error(), false
		}
		for _, account := range info.Accounts {
			for _, stream := range account.Streams {
				if stream.Name == "KEPT" {
					return fmt.Sprintf("%+v", stream), stream.State.Messages == 1
				}
			}
		}
		return "no stream KEPT", false
	})
}
