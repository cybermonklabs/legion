//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *scenario) namedPrivateDatabase(t *testing.T) {
	t.Helper()
	image := os.Getenv("ONEMACHINE_POSTGRES_IMAGE")
	require.True(t, strings.HasPrefix(image, ciRepository+"@sha256:"))
	password := word(t) + word(t) + word(t) + word(t)
	stage := filepath.Join(t.TempDir(), "named-database.env")
	require.NoError(t, os.WriteFile(stage, []byte("POSTGRES_PASSWORD="+password+"\nPOSTGRES_DB=dispatch_scenario\n"), 0o600))
	id := strings.TrimSpace(mustDocker(t, "run", "-d", "--label", "legion-e2e-run="+s.project, "--network", s.network(), "--cpus", "2", "--memory", "2g", "--shm-size", "1g", "--env-file", stage, image, "postgres", "-c", "shared_preload_libraries=pg_textsearch", "-c", "pg_textsearch.compress_segments=off"))
	t.Cleanup(func() { _, _, _ = command(nil, commandBound, "docker", "rm", "-f", "-v", id) })
	require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
		_, _, err := command(nil, 10*time.Second, "docker", "exec", id, "pg_isready", "-h", "127.0.0.1", "-U", "postgres", "-d", "dispatch_scenario")
		return err == nil
	}))
	address := strings.TrimSpace(mustDocker(t, "inspect", "-f", "{{(index .NetworkSettings.Networks \""+s.network()+"\").IPAddress}}", id))
	database := s.protectedFile(t, "named-migration.env", []byte("DATABASE_URL=postgres://postgres:"+password+"@"+address+":5432/dispatch_scenario?sslmode=disable\n"), "0644")
	mustDocker(t, "run", "--rm", "--label", "legion-e2e-run="+s.project, "--network", s.network(), "--cpus", "1", "--memory", "1g", "--env-file", database, "--entrypoint", "/usr/local/bin/envoy-dispatch", s.envoyImage, "migrate")
	mustDocker(t, "exec", id, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "dispatch_scenario", "-c", "INSERT INTO people(email,member_kind) VALUES ('setup-owner@example.com','full'); INSERT INTO projects(key,name,default_assignee,visibility) VALUES ('SETUP','Named private proof','setup-owner@example.com','private')")
	raw := mustDocker(t, "exec", id, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "dispatch_scenario", "-tAc", "SELECT json_build_object('key',key,'visibility',visibility) FROM projects WHERE key='SETUP'")
	var project map[string]string
	require.NoError(t, json.Unmarshal([]byte(raw), &project))
	require.Equal(t, map[string]string{"key": "SETUP", "visibility": "private"}, project)
	s.evidence(t, "named-private-authority.json", map[string]any{"database_project": project, "dispatch_running": false, "configured_authority": false})
}
