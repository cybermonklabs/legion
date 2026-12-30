#!/usr/bin/env bash
# people-rolestores-cli.sh: the guide's own shell block for the nine deletes, run with the nats program against three servers and the auth service, and what a delete of an absent and of a tenth store answers
set -uo pipefail
printf 'ROLES_CLI_HEAD %s\n' "$(git rev-parse HEAD)"
bin=$(mktemp -d); (cd "$bin" && GOBIN="$bin" GOFLAGS=-mod=mod go install github.com/nats-io/natscli/nats@v0.2.2) 2>&1 | tail -n 5; ls -l "$bin"
export ROLES_NATS_BIN=$bin ROLES_GUIDE=$PWD/packages/envoy/infra/docs/nats-hub.md
cat > packages/envoy/internal/cipher/natscallout/zz_roles_cli_test.go <<'GO'
//go:build unix

package natscallout

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestZZTheGuidesDeletes(t *testing.T) {
	r := newOperatorRig(t, nil)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	admin, js := r.admin(t)
	for _, store := range append([]string{"ENVOY_ROLE_MAILBOXES_4"}, roleServiceStores[1:]...) {
		testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: store, Subjects: []string{"role.stores." + store}, Storage: nats.MemoryStorage})
	}
	guide, err := os.ReadFile(os.Getenv("ROLES_GUIDE"))
	require.NoError(t, err)
	_, after, found := strings.Cut(string(guide), "## Deleting the role service's nine stores")
	require.True(t, found)
	_, block, found := strings.Cut(after, "```sh\n")
	require.True(t, found)
	block, _, _ = strings.Cut(block, "```")
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte(unsignedServiceToken(operatorAccount, time.Hour)+"\n"), 0o600))
	run := func(script string) {
		script = strings.NewReplacer("<file>", token, "nats://<hub>:4222", r.url).Replace(script)
		command := exec.Command("bash", "-c", script)
		command.Env = append(os.Environ(), "PATH="+os.Getenv("ROLES_NATS_BIN")+":"+os.Getenv("PATH"), "HOME="+t.TempDir())
		out, err := command.CombinedOutput()
		t.Logf("exit %v\n%s", err, out)
	}
	run(block)
	for _, store := range roleServiceStores {
		_, err := js.StreamInfo(store)
		require.ErrorIs(t, err, nats.ErrStreamNotFound, store)
	}
	run(strings.ReplaceAll(block, "KV_envoy_role_groups KV_envoy_role_groups_copy", "ENVOY_ROLE_MAILBOXES_4"))
	_, err = js.StreamInfo("ENVOY_ROLE_MAILBOXES_4")
	require.NoError(t, err)
}
GO
go -C packages/envoy test -tags testhooks -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -count=1 -timeout 5m ./internal/cipher/natscallout/ -run '^TestZZTheGuidesDeletes$' -v 2>&1 | grep -v '^\[' | cut -c1-400 | head -n 80; rc=${PIPESTATUS[0]}
rm -rf "$bin" packages/envoy/internal/cipher/natscallout/zz_roles_cli_test.go
printf 'ROLES_CLI_EXIT %d\n' "$rc"; exit "$rc"
