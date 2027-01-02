//go:build testhooks

package issuestate_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A change of an issue and its old address store the same rows, hand the outbox the same envelopes and leave the same
// questions waiting for a web push. The order of a project's ranks is compared in the rows alone: the outbox announces it
// by itself, some time after the write that moved it.
func TestAChangeOfAnIssueStoresAndSendsWhatItsOldAddressDoes(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	outbox := &apitest.RecordingOutboxPublisher{}
	testserver.RunOutboxBeside(t, w.Deps, outbox)
	published := func(t *testing.T) int {
		t.Helper()
		testwait.UntilPolling(t, 10*time.Millisecond, "the outbox to publish each event", func() (int64, bool) {
			left := apitest.CountRows(t, w.Database, `select count(*) from event_delivery where published_at is null`)
			return left, left == 0
		})
		outbox.Mu.Lock()
		defer outbox.Mu.Unlock()
		return len(outbox.Items)
	}
	sends := func(t *testing.T, since int, key string) []string {
		t.Helper()
		until := published(t)
		outbox.Mu.Lock()
		defer outbox.Mu.Unlock()
		var sent []string
		for _, item := range outbox.Items[since:until] {
			if strings.Contains(item.Payload, `"`+key+`"`) && !strings.Contains(item.Topic, ".project.updated") {
				sent = append(sent, ofNoIssue(item.Topic+" "+item.Payload, key))
			}
		}
		slices.Sort(sent)
		return sent
	}
	waits := func(t *testing.T, key string) int {
		t.Helper()
		pairs, err := platform.WaitingPairs(t.Context(), w.Database.Pool, []string{apitest.BrokerTestPerson}, time.Now())
		if err != nil {
			t.Fatalf("read who waits for a web push: %v", err)
		}
		return len(slices.DeleteFunc(pairs, func(pair platform.WaitingPair) bool { return pair.IssueKey == nil || *pair.IssueKey != key }))
	}
	for _, write := range issuePatchCases() {
		t.Run(write.name, func(t *testing.T) {
			old, patched := w.issue(t, write), w.issue(t, write)
			before, since := ofNoIssue(w.stored(t, old), old), published(t)
			if waiting := [2]int{waits(t, old), waits(t, patched)}; write.asked != (waiting == [2]int{1, 1}) {
				t.Fatalf("premise: %v questions wait for a web push, want one on each issue: %t", waiting, write.asked)
			}
			oldBody, _ := write.body(apitest.ReadMarkedIssueState(t, w.Database, old).LastSeq)
			_, patchBody := write.body(apitest.ReadMarkedIssueState(t, w.Database, patched).LastSeq)

			apitest.WantStatus(t, "the write at the old address", w.sent(t, w.request(t, write.method, "/api/v2/issues/"+old+write.path, oldBody)), http.StatusOK)
			apitest.WantStatus(t, "the change", w.sent(t, w.request(t, http.MethodPatch, "/api/v2/issues/"+patched, patchBody)), http.StatusOK)

			want := ofNoIssue(w.stored(t, old), old)
			if want == before {
				t.Fatalf("the write at the old address stored nothing: %s", want)
			}
			if got := ofNoIssue(w.stored(t, patched), patched); got != want {
				t.Errorf("the change stored\n%s\nand the old address\n%s", got, want)
			}
			wantSent := sends(t, since, old)
			if len(wantSent) == 0 {
				t.Fatalf("the write at the old address sent nothing to Envoy")
			}
			if got := sends(t, since, patched); !slices.Equal(got, wantSent) {
				t.Errorf("the change sent\n%s\nand the old address\n%s", strings.Join(got, "\n"), strings.Join(wantSent, "\n"))
			}
			if got, want := waits(t, patched), waits(t, old); got != want || want != 0 {
				t.Errorf("after the change %d questions wait for a web push and after the old address %d, want none", got, want)
			}
		})
	}
}
