//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readsWorld is a processor that runs its reconcile and its reads over a stand-in for its read
// grants, which reach a fake GitHub, with Dispatch's covered list naming acme/widgets alone.
type readsWorld struct {
	rig    *proctest.Rig
	github *proctest.FakeGitHub
	ci     natsgo.KeyValue
}

// coveredHead is a head of the covered repository, and uncoveredHead one of a repository Dispatch's
// list does not name.
var (
	coveredHead   = contracts.CIHead{Owner: "acme", Repo: "widgets", Number: "7", SHA: "abcdef1234567890abcdef1234567890abcdef12"}
	uncoveredHead = contracts.CIHead{Owner: "acme", Repo: "gadgets", Number: "8", SHA: "0123456789abcdef0123456789abcdef01234567"}
)

func newReadsWorld(t *testing.T) *readsWorld {
	t.Helper()
	w := &readsWorld{rig: stateRig(t)}
	w.github = proctest.NewFakeGitHub(t, nil)
	run := map[string]any{"id": float64(1), "name": "ci-ok", "status": "completed", "conclusion": "success",
		"app": map[string]any{"id": float64(98765)}, "started_at": "2026-12-10T09:00:00Z", "completed_at": "2026-12-10T09:01:00Z"}
	w.github.SetCheckRuns(coveredHead.Owner, coveredHead.Repo, coveredHead.SHA, run)
	ci, err := w.rig.JS.KeyValue(bus.CIStateBucket)
	require.NoError(t, err)
	w.ci = ci
	w.rig.StartProcessor(t, proctest.ProcessorSetup{
		Fold: true, ReadGitHub: w.github.Transport(), GitHubAPI: w.github.URL,
		Installations: map[string]string{"acme": "1"},
		Covered:       func(context.Context) ([]string, error) { return []string{"acme/widgets"}, nil },
	})
	return w
}

// handOver writes the stopped marker a Dispatch replica under DISPATCH_CI_LOOPS=intake writes.
func (w *readsWorld) handOver(t *testing.T) {
	t.Helper()
	redelivery, err := w.rig.JS.KeyValue(bus.WebhookRedeliveryBucket)
	require.NoError(t, err)
	_, err = redelivery.Put(handover.MarkerKey, []byte(`{"replica":"dispatch-example","at":"`+time.Now().UTC().Format(time.RFC3339)+`"}`))
	require.NoError(t, err)
}

// request writes head's request of kind, verify or read, into envoy_ci_state as a listener writes
// it, and answers its key and its revision.
func (w *readsWorld) request(t *testing.T, kind string, head contracts.CIHead) (string, uint64) {
	t.Helper()
	value, err := json.Marshal(map[string]any{"kind": kind, "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA, "generation": 1})
	require.NoError(t, err)
	key := kind + "." + cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)
	revision, err := w.ci.Put(key, value)
	require.NoError(t, err)
	return key, revision
}

// pending reports whether the bucket still holds key.
func (w *readsWorld) pending(key string) bool {
	_, err := w.ci.Get(key)
	return err == nil
}

// requireUnansweredBeforeTheHandOver requires that the processor, before the stopped marker, leaves
// each key in envoy_ci_state and calls GitHub not at all.
func (w *readsWorld) requireUnansweredBeforeTheHandOver(t *testing.T, keys ...string) {
	t.Helper()
	testwait.Span(t, 2*time.Second, "the processor's wait for the hand-over writes nothing and no state of it shows it waits, so only a span of the wall clock proves it reads nothing before the marker")
	for _, key := range keys {
		require.True(t, w.pending(key), "the processor answered %s before the hand-over", key)
	}
	require.Empty(t, w.github.Received(), "the processor called GitHub before the hand-over")
}

// answered waits until the processor deletes key.
func (w *readsWorld) answered(t *testing.T, key string) {
	t.Helper()
	testwait.Until(t, "the processor's answer of "+key, func() (bool, bool) {
		return w.pending(key), !w.pending(key)
	})
}

// recordOf is head's record in envoy_ci_state.
func (w *readsWorld) recordOf(t *testing.T, head contracts.CIHead) cistore.State {
	t.Helper()
	entry, err := w.ci.Get(cistore.Key(head.Owner, head.Repo, head.Number, head.SHA))
	require.NoError(t, err, "the fold holds no record of the head")
	var state cistore.State
	require.NoError(t, json.Unmarshal(entry.Value(), &state))
	return state
}

// The processor answers a verify request of envoy_ci_state, the unchanged request bucket, once the
// hand-over lets it and it covers the head's repository (R10): before the stopped marker the request
// stays and GitHub is not called; after it, the processor reads the head whole, writes what it read
// through the fold, writes the request's revision as the record's verified revision, and deletes
// the request.
func TestTheProcessorAnswersAVerifyRequest(t *testing.T) {
	t.Parallel()
	w := newReadsWorld(t)
	key, revision := w.request(t, "verify", coveredHead)
	w.requireUnansweredBeforeTheHandOver(t, key)
	w.handOver(t)
	w.answered(t, key)
	state := w.recordOf(t, coveredHead)
	require.Contains(t, state.Checks, "ci-ok", "the answer did not write what GitHub holds")
	require.Equal(t, revision, state.VerifiedRev, "the answer did not write the request's revision as the verified revision")
	require.Equal(t, 1, w.github.Count("/repos/acme/widgets/commits/"+coveredHead.SHA+"/check-runs"))
}

// The processor answers a read request of envoy_ci_state, the unchanged request bucket, once the
// hand-over lets it (R10): before the stopped marker the request stays and GitHub is not called;
// after it, the processor reads the head whole, writes what it read through the fold, and deletes
// the request.
func TestTheProcessorAnswersAReadRequest(t *testing.T) {
	t.Parallel()
	w := newReadsWorld(t)
	key, _ := w.request(t, "read", coveredHead)
	w.requireUnansweredBeforeTheHandOver(t, key)
	w.handOver(t)
	w.answered(t, key)
	require.Contains(t, w.recordOf(t, coveredHead).Checks, "ci-ok", "the answer did not write what GitHub holds")
}

// The processor answers the requests of a head only where it covers the head's repository, and
// reconciles no repository Dispatch's list does not name (R10, R11): a covered repository's read
// request is answered, an uncovered one's stays, and GitHub is called for no head of the uncovered
// repository.
func TestTheProcessorAnswersOnlyTheHeadsOfRepositoriesItCovers(t *testing.T) {
	t.Parallel()
	w := newReadsWorld(t)
	covered, _ := w.request(t, "read", coveredHead)
	uncovered, _ := w.request(t, "read", uncoveredHead)
	w.handOver(t)
	w.answered(t, covered)
	require.True(t, w.pending(uncovered), "the processor answered a request of a repository it does not cover")
	for _, request := range w.github.Received() {
		require.False(t, strings.HasPrefix(request.Path, "/repos/acme/gadgets/"), "the processor called GitHub for the uncovered repository: %s", request.Path)
	}
	require.Positive(t, w.github.Count("/repos/acme/widgets/pulls"), "the processor did not reconcile the covered repository")
}
