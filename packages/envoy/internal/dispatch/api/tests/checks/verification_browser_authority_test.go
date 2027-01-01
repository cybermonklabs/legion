//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type verificationAppendHold struct {
	docs.VersionedStore
	active  atomic.Bool
	arrived chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func (h *verificationAppendHold) AppendRoomFlush(ctx context.Context, room string, flush *docs.RoomFlush, through uint64, credit *docs.UpdateCredit) (persistence.Version, error) {
	if h.active.Load() {
		h.once.Do(func() { close(h.arrived) })
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-h.resume:
		}
	}
	return h.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

func TestBrowserVerificationDisplayAndMergeAuthorityBeforePersistence(t *testing.T) {
	const repo, checkID = "acme/widgets", "receipt"
	const original, revised = "The original check passes.", "The revised check requires a receipt."
	for _, approved := range []bool{true, false} {
		name := "ungated-root"
		if approved {
			name = "approved-version"
		}
		t.Run(name, func(t *testing.T) {
			hold := &verificationAppendHold{arrived: make(chan struct{}), resume: make(chan struct{})}
			options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main", func(string, string) (int, string) {
				return http.StatusOK, "diverged"
			})
			options.DocumentSocket, options.Settle = true, time.Hour
			options.Persistence = func(database *store.Store) docs.VersionedStore {
				hold.VersionedStore = docs.NewPgVersioned(database)
				return hold
			}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			unhold := sync.OnceFunc(func() { close(hold.resume) })
			t.Cleanup(unhold)
			issue := testserver.IssueInRepository(t, handler, "VBRW", repo, "Check the browser authority boundary")
			steps := []string{}
			if approved {
				steps = []string{model.GatedStepSpec}
			}
			apitest.PublishGatedSteps(t, handler, issue.Project, steps)
			document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CheckStatesBlock(checkID, apitest.CiCheckOrdinary, original)).Artifact.ID
			service, ok := testserver.DocumentServiceOf(api.ServerDepsForTest(served).Docs)
			if !ok {
				t.Fatalf("expected a real document service, got %T", api.ServerDepsForTest(served).Docs)
			}
			service.SettleNow(document)
			testserver.AwaitSettled(t, database, document)
			apitest.ApproveVersion(t, handler, document, "alice", 1)
			apitest.WriteHead(t, database, repo, 7, apitest.HeadCommit, "open", issue.Key)
			apitest.WantStatus(t, "record the original check pass", testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody(checkID, "pass", apitest.HeadCommit, nil)), http.StatusCreated)
			peer := apitest.ConnectBrowserPeer(t, service, document)
			defer peer.Close()
			var beforeVersion, beforeUpdates int64
			if err := database.Pool.QueryRow(t.Context(), `select
				(select max(number) from artifact_versions where artifact_id = $1),
				(select count(*) from doc_updates where artifact_id = $1)`, document).Scan(&beforeVersion, &beforeUpdates); err != nil {
				t.Fatal(err)
			}
			hold.active.Store(true)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				if !apitest.ReplaceInTextRun(tree, original, revised) {
					return fmt.Errorf("original check was not found")
				}
				return nil
			})
			testwait.Receive(t, "the ordinary browser persistence call", hold.arrived)
			text, err := service.Text(t.Context(), document)
			if err != nil || !strings.Contains(text, revised) {
				t.Fatalf("browser display is not revised: %v", err)
			}
			var afterVersion, afterUpdates int64
			if err := database.Pool.QueryRow(t.Context(), `select
				(select max(number) from artifact_versions where artifact_id = $1),
				(select count(*) from doc_updates where artifact_id = $1)`, document).Scan(&afterVersion, &afterUpdates); err != nil {
				t.Fatal(err)
			}
			if beforeVersion != afterVersion || beforeUpdates != afterUpdates {
				t.Fatalf("edit persisted during the probe: versions %d/%d, update rows %d/%d", beforeVersion, afterVersion, beforeUpdates, afterUpdates)
			}
			selected, required, err := checkkit.ReadVerificationApprovalForTest(t.Context(), database.Pool, document)
			if err != nil || required != approved || approved && selected != 1 || !approved && selected != 0 {
				t.Fatalf("approval selector = %d, required=%t, err=%v", selected, required, err)
			}
			read := apitest.ReadResults(t, handler, issue.Key)
			check := apitest.CheckOf(t, read, checkID)
			gate := api.NewGateReaderForTest(api.GateReaderFieldsForTest{S: served})
			result, err := gate.ResultsAt(t.Context(), issue.Key, apitest.HeadCommit, repo, apitest.HeadCommit, 7)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("before persistence: approved=%t selected=%d displayed revised=true result words=%q result pass=%s merge-gate failing=%v read=%t", approved, selected, check.Text, check.PassStands.Answer, result.Failing, result.Read)
			if approved && (check.Text != original || check.PassStands.Answer != model.PassStandsYes || len(result.Failing) != 0) {
				t.Fatal("an unapproved browser draft changed the standing approved check")
			}
			unhold()
		})
	}
}
