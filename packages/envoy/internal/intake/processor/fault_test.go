//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// faultProcess uses the existing receiver/fold rig with an exit observer in place of os.Exit.
// The observer returns: the processor must still refuse to return a successful publication to
// the summary loop, since that would mark the settlement a real process would have died before.
func faultProcess(t *testing.T, repositories []string, exit func(int)) (*windowRig, *processor.Processor) {
	t.Helper()
	w := newWindowRig(t)
	client, err := bus.Connect([]string{w.rig.URL}, bus.WithStreamMessageReads())
	require.NoError(t, err)
	t.Cleanup(client.Close)
	logger := logging.NewWithWriter(t.Name(), w.rig.Logs)
	p, err := processor.New(processor.Config{
		Bus: client, Publisher: ghrename.Publishing(client, ghrename.Renames{}, logger),
		Hooks: proctest.HookList(), Clock: w.fake, Logger: logger,
		FaultRepositories: repositories, FaultExit: exit,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() { cancel(); require.NoError(t, testwait.Receive(t, "the fault processor stopped", done)) })
	testwait.Receive(t, "the fault processor started", p.Started())
	return w, p
}

func armFault(t *testing.T, p *processor.Processor, repository, sha string) int {
	t.Helper()
	body, err := json.Marshal(map[string]string{"repository": repository, "sha": sha})
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/admin/fault", strings.NewReader(string(body)))
	answer := httptest.NewRecorder()
	admin.NewServer("127.0.0.1:0", p).Handler().ServeHTTP(answer, request)
	return answer.Code
}

func observeFaultHead(t *testing.T, w *windowRig, h head, id string) {
	t.Helper()
	run := windowCheck("fault-check", 81001, "success", w.fake.Now().Format("2006-01-02T15:04:05Z07:00"), "")
	run.Owner, run.Repo, run.Number, run.SHA = h.owner, h.repo, h.number, h.sha
	requireStored(t, send(t, w.receiver, githubDelivery{event: "check_run", id: id, body: checkRunBody(t, run)}), "the fault test's run")
	testwait.Until(t, "the head recorded before advancing the clock", func() (bool, bool) {
		state, _ := record(t, w.rig, h)
		return state != nil, state != nil && w.rig.Stored(t) == 0
	})
}

func TestAnArmedFaultPointExitsAfterOnePublishBeforeItsMark(t *testing.T) {
	t.Parallel()
	exited := make(chan int, 2)
	w, p := faultProcess(t, []string{"example-org/example-repo"}, func(code int) { exited <- code })
	require.Equal(t, http.StatusNoContent, armFault(t, p, "example-org/example-repo", windowHeadOf.sha))
	observeFaultHead(t, w, windowHeadOf, "fault-matching")
	w.until(t, "the armed fault exit", func() bool { return len(exited) > 0 })
	require.Equal(t, processor.FaultExitCode, <-exited)
	require.Len(t, settlementsOf(t, w.rig, windowHeadOf), 1, "exit happened before the settlement publish")
	state, _ := record(t, w.rig, windowHeadOf)
	require.False(t, state.SettledEmitted, "exit happened after the settlement mark")
	// A returned test exit must not re-arm itself when the same head is tried again.
	w.until(t, "the next settlement attempt marked", func() bool {
		state, _ := record(t, w.rig, windowHeadOf)
		return state.SettledEmitted
	})
	require.Empty(t, exited, "the fault fired twice")
}

func TestAnUnrelatedSettlementDoesNotFireTheFaultPoint(t *testing.T) {
	t.Parallel()
	var exits atomic.Int32
	w, p := faultProcess(t, []string{"example-org/example-repo"}, func(int) { exits.Add(1) })
	require.Equal(t, http.StatusNoContent, armFault(t, p, "example-org/example-repo", windowHeadOf.sha))
	for i, h := range []head{
		{owner: "example-org", repo: "other", number: "42", sha: windowHeadOf.sha},
		{owner: windowHeadOf.owner, repo: windowHeadOf.repo, number: "42", sha: strings.Repeat("b", 40)},
	} {
		observeFaultHead(t, w, h, []string{"fault-other-repository", "fault-other-sha"}[i])
		w.until(t, "the unrelated head marked", func() bool { state, _ := record(t, w.rig, h); return state.SettledEmitted })
		require.Zero(t, exits.Load(), "an unrelated settlement fired the fault")
	}
	observeFaultHead(t, w, windowHeadOf, "fault-still-armed")
	w.until(t, "the original fault still armed", func() bool { return exits.Load() == 1 })
}

func TestTheFaultPointRefusesARepositoryItIsNotAllowed(t *testing.T) {
	t.Parallel()
	w, p := faultProcess(t, []string{"example-org/example-repo"}, func(int) { t.Error("a refused target fired") })
	require.Equal(t, http.StatusForbidden, armFault(t, p, "example-org/unlisted", windowHeadOf.sha))
	kv, err := w.rig.JS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket})
	require.NoError(t, err)
	for _, body := range []string{`["EXAMPLE-ORG/EXAMPLE-REPO"]`, `{"repositories":["EXAMPLE-ORG/EXAMPLE-REPO"]}`} {
		_, err := kv.Put("example-project", []byte(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusForbidden, armFault(t, p, "example-org/example-repo", windowHeadOf.sha), body)
	}
	require.NoError(t, kv.Purge("example-project"))
	require.Equal(t, http.StatusNoContent, armFault(t, p, "example-org/example-repo", windowHeadOf.sha))
}

func TestTheFaultPointIsNeverArmedAtStart(t *testing.T) {
	t.Parallel()
	var exits atomic.Int32
	w, _ := faultProcess(t, []string{"example-org/example-repo"}, func(int) { exits.Add(1) })
	observeFaultHead(t, w, windowHeadOf, "fault-not-armed-at-start")
	w.until(t, "the unarmed head marked", func() bool { state, _ := record(t, w.rig, windowHeadOf); return state.SettledEmitted })
	require.Zero(t, exits.Load(), "the allow-list armed the fault at startup")
}
