//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const earlierRelease = "51.1.2@sha256:fe24d2f83ce5860c5def82bfcdbf78180618f62c45ff8e3bd2fa60166b696a27"

func TestOneMachineComposeMove(t *testing.T) {
	s := prepare(t)
	s.evidenceOf = "move-"
	t.Run("move-in-place", s.moveInPlace)
	t.Run("image-alone", s.imageAlone)
}

func (s *scenario) moveInPlace(t *testing.T) {
	earlier := s.earlierSetup(t, earlierRelease, "missing")
	earlier.start(t)
	p := s.startAs(t, sessionsUser)
	sender, survivor, survivorRole := "sender-"+word(t), "survivor-"+word(t), "survives-"+word(t)
	holdRole(t, p, earlier.listener, survivor, roleProject, survivorRole)
	kept := roleSend{Project: roleProject, Role: "waits-" + word(t), Key: word(t), Message: "message before the move " + word(t)}
	stored := publishRole(t, p, earlier.listener, sender, kept)
	require.Equal(t, http.StatusAccepted, stored.Status, "a role message with no holder on the earlier setup: %s", stored.Body)
	earlier.mustRun(t, "down", "--timeout", "30")

	s.installSetup(t)
	data := s.volumePath(t, "nats-data")
	owner := s.settings["ENVOY_UID"] + ":" + s.settings["ENVOY_GID"]
	others := func() string {
		return strings.TrimSpace(mustSudo(t, "find", data, "-mindepth", "1", "!", "-uid", s.settings["ENVOY_UID"], "-print", "-quit"))
	}
	require.NotEmpty(t, others(), "the earlier hub left no file of another user in %s, so this move proves nothing", data)
	mustSudo(t, "chown", owner, data)
	mustSudo(t, "chmod", "0700", data)
	stdout, stderr, err := command(nil, commandBound, "docker", "run", "--rm", "--user", owner,
		"--mount", "type=volume,src="+s.config.Volumes["nats-data"].Name+",dst=/data",
		"--entrypoint", "timeout", testnats.HubImage, "10", "nats-server", "--jetstream", "--store_dir=/data")
	require.Error(t, err)
	require.Contains(t, stdout+stderr, "storage directory is not writable", "control: the hub served the earlier files with their directory's owner changed alone")

	s.bringUp(t)
	require.Empty(t, others(), "init left a file of the earlier hub to another user")
	after := s.startSession(t)
	require.Len(t, s.storedCopies(t, kept.Message), 1, "the message that waited before the move")
	holder := "next-" + word(t)
	holdRole(t, after, s.listenerURL(t, ""), holder, roleProject, kept.Role)
	requireOne(t, receivedBy(t, after, s.listenerURL(t, ""), holder, kept.Message), holder, sender, kept.Role)

	var registered struct {
		Session string `json:"session"`
	}
	after.do(t, map[string]any{"op": "register", "session": survivor, "url": s.listenerURL(t, "")}, &registered)
	message := "message after the move " + word(t)
	sent := s.sendRole(t, after, "sender-"+word(t), roleSend{Project: roleProject, Role: survivorRole, Key: word(t), Message: message})
	require.Equal(t, native.RoleSendOutcomeDelivered, sent.Sent.Outcome, "a role send to the claim that a session made before the move: %s%s", sent.Answer, sent.Error)
	require.NotNil(t, sent.Sent.Holder)
	require.Equal(t, survivor, sent.Sent.Holder.Session, "the claim did not survive the move")
	require.Len(t, receivedBy(t, after, s.listenerURL(t, ""), survivor, message), 1)

	s.startDispatch(t)
	s.dispatchConnected(t, "after the move")
	s.routeAsDispatch(t, roleSend{Project: roleProject, Role: "comment-" + word(t), Key: word(t), Message: "comment after the move " + word(t)})

	meanwhile, _ := s.storedRole(t, after, sender, "message before the return")
	s.stopDispatch(t)
	if stdout, stderr, err := s.composeRun(upBound, "down", "--timeout", "30"); err != nil {
		t.Fatalf("docker compose down: %v\n%s%s", err, stdout, stderr)
	}
	earlier.start(t)
	returned := "returned-" + word(t)
	holdRole(t, p, earlier.listener, returned, roleProject, meanwhile.Role)
	requireOne(t, receivedBy(t, p, earlier.listener, returned, meanwhile.Message), returned, sender, meanwhile.Role)
	again := roleSend{Project: roleProject, Role: meanwhile.Role, Key: word(t), Message: "message after the return " + word(t)}
	published := publishRole(t, p, earlier.listener, sender, again)
	require.Equal(t, http.StatusOK, published.Status, "a role message after the return: %s", published.Body)
	require.Len(t, receivedBy(t, p, earlier.listener, returned, again.Message), 1)
}

func (s *scenario) imageAlone(t *testing.T) {
	earlier := s.earlierSetup(t, s.release, "never")
	earlier.start(t)
	client := http.Client{Timeout: 10 * time.Second}
	ready, err := client.Get(earlier.listener + "/readyz")
	require.NoError(t, err)
	require.NoError(t, ready.Body.Close())
	require.Equal(t, http.StatusOK, ready.StatusCode, "this release's listener on the earlier compose file is not ready")
	require.Contains(t, earlier.mustRun(t, "logs", "--no-color", "listener"),
		"role pass not subscribed: this listener connects to NATS with no service credential of its own", "the listener does not say that it takes no hand-over")

	p := s.startAs(t, sessionsUser)
	holder, sender, role, shared := "holder-"+word(t), "sender-"+word(t), "live-"+word(t), "message on the earlier setup "+word(t)
	holdRole(t, p, earlier.listener, holder, roleProject, role)
	conn, err := nats.Connect(earlier.hub, nats.NoReconnect(), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	defer conn.Close()
	reply := natsgrant.RoleServiceInbox + ".forged"
	answers, err := conn.SubscribeSync(reply)
	require.NoError(t, err)
	forged := dispatchComment(roleSend{Project: roleProject, Role: role, Key: word(t), Message: shared + " forged"})
	require.NoError(t, conn.PublishRequest(native.RolePassSubject, reply, handOver(t, forged)))
	_, err = answers.NextMsg(quietWindow)
	require.ErrorIs(t, err, nats.ErrNoResponders, "a hand-over that anyone can forge on a hub with no callout was taken")

	published := publishRole(t, p, earlier.listener, sender, roleSend{Project: roleProject, Role: role, Key: word(t), Message: shared + " real"})
	require.Equal(t, http.StatusOK, published.Status, "a role message with a live holder: %s", published.Body)
	messages := receivedBy(t, p, earlier.listener, holder, shared)
	requireOne(t, messages, holder, sender, role)
	require.Contains(t, messages[0], shared+" real")
}

type earlierSetup struct {
	listener string
	hub      string
	run      func(args ...string) (string, string, error)
}

func (e earlierSetup) mustRun(t *testing.T, args ...string) string {
	t.Helper()
	stdout, stderr, err := e.run(args...)
	if err != nil {
		t.Fatalf("docker compose %s of the earlier setup: %v\n%s%s", strings.Join(args, " "), err, stdout, stderr)
	}
	return stdout
}

func (e earlierSetup) start(t *testing.T) {
	t.Helper()
	if stdout, stderr, err := e.run("up", "-d", "--wait", "--wait-timeout", "300"); err != nil {
		listed, _, _ := e.run("ps", "-a")
		t.Fatalf("docker compose up of the earlier setup: %v\n%s%s\n%s", err, stdout, stderr, listed)
	}
}

func (s *scenario) earlierSetup(t *testing.T, release, pull string) earlierSetup {
	t.Helper()
	file, err := filepath.Abs(filepath.Join("testdata", "earlier.compose.yml"))
	require.NoError(t, err)
	port, hubPort := freePort(t), freePort(t)
	env := filepath.Join(t.TempDir(), "earlier.env")
	require.NoError(t, os.WriteFile(env, []byte(strings.Join([]string{
		"ENVOY_IMAGE_TAG=" + release, "ENVOY_MACHINE_ID=" + machineID,
		"ENVOY_LISTENER_PORT=" + port, "NATS_PORT=" + hubPort, "NATS_MONITOR_PORT=" + freePort(t), "",
	}, "\n")), 0o600))
	override := filepath.Join(t.TempDir(), "earlier.override.json")
	written, err := json.Marshal(map[string]any{"services": map[string]any{
		"nats":     map[string]any{"image": testnats.HubImage, "cpus": 1, "mem_limit": "1g"},
		"buckets":  map[string]any{"pull_policy": pull, "cpus": 1, "mem_limit": "1g"},
		"listener": map[string]any{"pull_policy": pull, "cpus": 1, "mem_limit": "1g"},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(override, written, 0o600))
	earlier := earlierSetup{
		listener: "http://127.0.0.1:" + port, hub: "nats://127.0.0.1:" + hubPort,
		run: func(args ...string) (string, string, error) {
			return command(nil, upBound, "docker", append([]string{"compose", "-p", s.project, "-f", file, "-f", override, "--env-file", env}, args...)...)
		},
	}
	t.Cleanup(func() {
		if t.Failed() {
			logs, stderr, err := earlier.run("logs", "--no-color", "--timestamps", "--tail", "400")
			t.Logf("the earlier setup's logs (error %v):\n%s%s", err, logs, stderr)
		}
		if stdout, stderr, err := earlier.run("down", "-v", "--timeout", "30"); err != nil {
			t.Logf("docker compose down of the earlier setup: %v\n%s%s", err, stdout, stderr)
		}
	})
	return earlier
}
