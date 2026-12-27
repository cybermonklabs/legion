//go:build onemachine

package singlenodetest

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *scenario) exampleCommand(t *testing.T, arguments ...string) *exec.Cmd {
	t.Helper()
	args := []string{"-n", "-u", sessionsUser, "--", "env", "-i", "PATH=/usr/bin:/bin", "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0", "DO_NOT_TRACK=1"}
	args = append(args, s.sessionEnv(t)...)
	args = append(args, "ENVOY_NATS_URL=nats://127.0.0.1:"+s.published(t, "nats", "4222/tcp"), "ENVOY_URL="+s.listenerURL(t, ""), s.binDir+"/bun", s.binDir+"/single-node-role.js")
	return exec.Command("sudo", append(args, arguments...)...)
}

func (s *scenario) operatorExample(t *testing.T) {
	require.False(t, s.named)
	asset := strings.TrimSpace(mustDocker(t, "create", "--label", "legion-e2e-run="+s.project, s.envoyImage))
	defer mustDocker(t, "rm", asset)
	staged := filepath.Join(t.TempDir(), "single-node-role.js")
	mustDocker(t, "cp", asset+":/usr/local/share/legion/single-node-role.js", staged)
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", staged, s.binDir+"/single-node-role.js")
	gate := s.roleExecutionProxy(t)
	sender, holder := "operator-sender-"+word(t), "operator-holder-"+word(t)
	publication, role := "operator-"+word(t), "operator-"+word(t)
	envelope := map[string]any{"event_id": publication, "source": "agent", "source_event_id": publication, "source_session": sender, "sender": map[string]string{"session_id": sender}, "topic": "notifications.role." + proofProject + "." + role, "dedupe_key": publication, "issued_at": time.Now().UnixMilli(), "payload_summary": "Released operator example", "trace_id": publication}
	raw, err := json.Marshal(envelope)
	require.NoError(t, err)
	file := s.binDir + "/operator-envelope.json"
	stage := filepath.Join(t.TempDir(), "envelope.json")
	require.NoError(t, os.WriteFile(stage, raw, 0o600))
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", stage, file)
	receiver := s.exampleCommand(t, "receive", "--session", holder, "--project", proofProject, "--role", role, "--publication", publication, "--sender", sender)
	stderr, err := receiver.StderrPipe()
	require.NoError(t, err)
	var receiptBytes, receiverErrors syncBuffer
	receiver.Stdout = &receiptBytes
	require.NoError(t, receiver.Start())
	t.Cleanup(func() {
		if receiver.Process != nil {
			_ = receiver.Process.Kill()
		}
	})
	ready := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			_, _ = receiverErrors.Write(append(scanner.Bytes(), '\n'))
			var status struct {
				Ready bool `json:"ready"`
			}
			if json.Unmarshal(scanner.Bytes(), &status) == nil && status.Ready {
				select {
				case ready <- true:
				default:
				}
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(30 * time.Second):
		t.Fatalf("shipped holder did not register and claim: %s", receiverErrors.String())
	}
	runSend := func(arguments ...string) (string, error) {
		command := s.exampleCommand(t, arguments...)
		var stdout, stderr syncBuffer
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		require.Empty(t, stderr.String(), "operator sender failed: %s", stderr.String())
		return stdout.String(), err
	}
	arguments := []string{"send", "--session", sender, "--project", proofProject, "--role", role, "--publication", publication, "--envelope", file}
	stdout, err := runSend(arguments...)
	require.NoError(t, err)
	var answer struct {
		Session, Publication, Subject, Reply, Context string
		Answer                                        json.RawMessage `json:"answer"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &answer))
	decoded, err := native.DecodeRoleSendAnswer(answer.Answer)
	require.NoError(t, err)
	require.Equal(t, "delivered", decoded.Outcome)
	require.Equal(t, sender, answer.Session)
	record, found := s.admission(t, sender, publication)
	require.True(t, found)
	require.NotNil(t, record.Record.Action)
	require.NotNil(t, record.Record.Copy)
	require.Equal(t, holder, record.Record.Action.Holder.Session)
	require.Positive(t, gate.executionsFor(publication))
	require.Equal(t, []uint64{record.Record.Copy.Sequence}, s.actionCopies(t, record.Record))
	ended := make(chan error, 1)
	go func() { ended <- receiver.Wait() }()
	select {
	case err := <-ended:
		require.NoError(t, err, "%s", receiverErrors.String())
	case <-time.After(time.Minute):
		t.Fatal("released holder did not finish its receipt")
	}
	var receipt struct {
		Session, Publication, Stream, Subject string
		Sequence                              uint64
		Event                                 map[string]any
	}
	require.NoError(t, json.Unmarshal([]byte(receiptBytes.String()), &receipt))
	require.Equal(t, publication, receipt.Publication)
	require.Equal(t, holder, receipt.Session)
	require.Equal(t, record.Record.Copy.Sequence, receipt.Sequence)
	require.Equal(t, record.Record.Copy.StreamID, receipt.Stream)
	require.Equal(t, record.Record.Action.Target, receipt.Subject)
	require.Equal(t, sender, receipt.Event["source_session"])
	commandArgs := []string{"exec", s.ids["role-service"], "envoy-infra", "roles", "admission", "show",
		"--session", sender, "--publication", publication, "--servers", "nats://nats:4222", "--token-file", "/run/envoy/token/nats"}
	decodedRecord := mustDocker(t, commandArgs...)
	var shown struct {
		Publication string                                   `json:"publication_id"`
		Generation  uint64                                   `json:"generation"`
		Origin      string                                   `json:"origin_subject"`
		Caller      struct{ Kind, Identity, Session string } `json:"caller"`
		Answer      struct{ Outcome string }                 `json:"answer"`
		Action      struct {
			Kind   string                   `json:"kind"`
			Target string                   `json:"target"`
			Holder struct{ Session string } `json:"holder"`
		} `json:"action"`
		Copy struct {
			Stream   string `json:"stream"`
			StreamID string `json:"stream_id"`
			Sequence uint64 `json:"sequence"`
			Subject  string `json:"subject"`
			Present  bool   `json:"present"`
		} `json:"copy"`
	}
	require.NoError(t, json.Unmarshal([]byte(decodedRecord), &shown))
	require.Equal(t, publication, shown.Publication)
	require.Equal(t, record.Generation, shown.Generation)
	require.Equal(t, answer.Subject, shown.Origin)
	require.Equal(t, "session", shown.Caller.Kind)
	require.Equal(t, sender, shown.Caller.Identity)
	require.Equal(t, sender, shown.Caller.Session)
	require.Equal(t, "delivered", shown.Answer.Outcome)
	require.Equal(t, string(record.Record.Action.Kind), shown.Action.Kind)
	require.Equal(t, holder, shown.Action.Holder.Session)
	require.Equal(t, receipt.Subject, shown.Action.Target)
	require.Equal(t, receipt.Stream, shown.Copy.StreamID)
	require.Equal(t, receipt.Sequence, shown.Copy.Sequence)
	require.Equal(t, receipt.Subject, shown.Copy.Subject)
	require.True(t, shown.Copy.Present)
	missingArgs := append([]string{}, commandArgs...)
	for index, argument := range missingArgs {
		if argument == "--publication" {
			missingArgs[index+1] = "missing-" + word(t)
		}
	}
	missingOut, _, missingErr := command(nil, commandBound, "docker", missingArgs...)
	require.Error(t, missingErr, "image-bound admission decoder invented a missing publication")
	require.Empty(t, missingOut)
	retry, err := runSend(arguments...)
	require.NoError(t, err)
	var retried map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(retry), &retried))
	retriedAnswer, err := native.DecodeRoleSendAnswer(retried["answer"])
	require.NoError(t, err)
	require.Equal(t, decoded, retriedAnswer)
	require.Equal(t, []uint64{record.Record.Copy.Sequence}, s.actionCopies(t, record.Record))
	wrong := s.exampleCommand(t, "send", "--session", "not-"+sender, "--project", proofProject, "--role", role, "--publication", publication, "--envelope", file)
	var rejected syncBuffer
	wrong.Stderr = &rejected
	require.Error(t, wrong.Run(), "released sender accepted another session's envelope")
	require.Contains(t, rejected.String(), "ENVELOPE_IDENTITY_MISMATCH")
	require.False(t, record.Record.AnsweredAt.IsZero())
	s.evidence(t, "operator-example.json", map[string]any{"sender": answer, "holder_receipt": receipt, "admission": record, "image_bound_admission_show": json.RawMessage(decodedRecord), "missing_admission_refused": true, "same_id_retry": retriedAnswer, "wrong_identity_refused": true, "dispatch_image": s.dispatchContainer(t).Image})
}
