//go:build onemachine

package singlenodetest

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
)

func (s *scenario) privateProjection(t *testing.T) {
	client := s.startSession(t)
	session := "projection-" + word(t)
	project := "PROJECTION"
	s.dispatchQuery(t, "INSERT INTO projects(key,name,default_assignee) VALUES ('PROJECTION','Projection control','setup-owner@example.com')")
	t.Cleanup(func() { s.dispatchQuery(t, "DELETE FROM projects WHERE key='PROJECTION'") })
	gate := s.roleExecutionProxy(t)
	s.delivery(t, client, session, project, "before-"+word(t), "projection-before")
	token := strings.TrimSpace(mustSudo(t, "cat", s.dispatchDir+"/token"))
	connection, err := nats.Connect("nats://127.0.0.1:"+s.published(t, "nats", "4222/tcp"), nats.UserInfo(natscred.ServiceUser, token), nats.NoReconnect(), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	defer connection.Close()
	js, err := connection.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, err)
	listing, err := js.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	mustDocker(t, "stop", "--time", "30", s.dispatchID)
	defer func() { mustDocker(t, "start", s.dispatchID); s.waitDispatch(t) }()
	_, err = listing.Put("PRIVATEPROOF", []byte("private"))
	require.NoError(t, err)
	_, err = listing.Put("synced", []byte(time.Now().UTC().Format(time.RFC3339Nano)))
	require.NoError(t, err)
	observations := map[string]any{"synced_authority_stopped": s.unavailablePublicRole(t, client, session, project, "stale-synced-list", gate)}
	require.NoError(t, listing.Delete("synced"))
	observations["unsynced_authority_stopped"] = s.unavailablePublicRole(t, client, session, project, "missing-synced-marker", gate)
	require.NoError(t, listing.Delete("PRIVATEPROOF"))
	_, err = listing.Put("synced", []byte(time.Now().UTC().Format(time.RFC3339Nano)))
	require.NoError(t, err)
	mustDocker(t, "start", s.dispatchID)
	s.waitDispatch(t)
	s.dispatchQuery(t, "UPDATE projects SET visibility='private' WHERE key='PROJECTION'")
	_, err = listing.Put("synced", []byte(time.Now().UTC().Format(time.RFC3339Nano)))
	require.NoError(t, err)
	_ = listing.Delete(project)
	observations["private_missing_from_synced_projection"] = s.refusedPublicRole(t, client, session, project, "private-projection-missing", gate)
	s.dispatchQuery(t, "UPDATE projects SET visibility='public' WHERE key='PROJECTION'")
	observations["resumed"] = s.delivery(t, client, session, project, "resumed-"+word(t), "projection-resumed")
	s.evidence(t, "role-project-scope.json", observations)
}
