//go:build testhooks

package asks_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type pendingPatchStore struct {
	*docs.PgVersioned
	armed       atomic.Bool
	refusedInTx atomic.Bool
	queued      chan string
	release     chan struct{}
	finished    chan struct{}
	refuse      bool
	appended    chan int
}

func (s *pendingPatchStore) AppendRoomFlush(ctx context.Context, room string, flush *docs.RoomFlush, through uint64, credit *docs.UpdateCredit) (persistence.Version, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.queued <- room
		defer close(s.finished)
		select {
		case <-s.release:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		if s.refuse {
			return 0, docs.ErrIssueClosed
		}
	}
	return s.PgVersioned.AppendRoomFlush(ctx, room, flush, through, credit)
}

func (s *pendingPatchStore) AppendRoomUpdatesTx(ctx context.Context, tx pgx.Tx, room string, flush *docs.RoomFlush, updates []docs.BrowserUpdate) (persistence.Version, []docs.BrowserUpdate, error) {
	if s.refuse && s.appended == nil && len(updates) > 0 {
		s.refusedInTx.Store(true)
		return 0, nil, docs.ErrIssueClosed
	}
	first, stored, err := s.PgVersioned.AppendRoomUpdatesTx(ctx, tx, room, flush, updates)
	if err == nil && s.appended != nil && len(updates) > 0 {
		s.refusedInTx.Store(true)
		s.appended <- len(stored)
		return first, stored, docs.ErrIssueClosed
	}
	return first, stored, err
}

const (
	pendingPatchOriginal = "Which transport?"
	pendingPatchAsked    = "Which transport should we ship next?"
)

type pendingPatch struct {
	name        string
	refuse      bool
	rollback    bool
	installs    int
	status      int
	urgencyOnly bool
	stored      string
}

func TestAPatchMatchingAPendingBrowserEditWaitsForStorage(t *testing.T) {
	t.Parallel()
	patchPendingBrowserEdits(t, []pendingPatch{
		{name: "store accepts the edit", status: http.StatusOK, stored: pendingPatchAsked},
		{name: "store refuses the edit", refuse: true, status: http.StatusConflict, stored: pendingPatchOriginal},
		{name: "rolls back the append on refusal", refuse: true, rollback: true, status: http.StatusConflict, stored: pendingPatchOriginal},
		{name: "unchanged urgency saves the browser edit", urgencyOnly: true, status: http.StatusOK, stored: pendingPatchAsked},
	})
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAPatchMatchingAPendingBrowserEditThatInstallsOvertakeStoresItOnce(t *testing.T) {
	patchPendingBrowserEdits(t, []pendingPatch{
		{name: "the wording, one install", installs: 1, status: http.StatusOK, stored: pendingPatchAsked},
		{name: "the wording, two installs", installs: 2, status: http.StatusOK, stored: pendingPatchAsked},
		{name: "the urgency, one install", installs: 1, urgencyOnly: true, status: http.StatusOK, stored: pendingPatchAsked},
		{name: "the urgency, two installs", installs: 2, urgencyOnly: true, status: http.StatusOK, stored: pendingPatchAsked},
	})
}

func patchPendingBrowserEdits(t *testing.T, rows []pendingPatch) {
	t.Helper()
	const original, asked = pendingPatchOriginal, pendingPatchAsked
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.installs > 0 {
				pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			}
			pending := &pendingPatchStore{queued: make(chan string, 1), release: make(chan struct{}), finished: make(chan struct{}), refuse: row.refuse}
			if row.rollback {
				pending.appended = make(chan int, 1)
			}
			defer apitest.CloseTestGate(pending.release)
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
				Settle: time.Hour,
				DocsTestOptions: apitest.DocsTestOptions{
					BrowserPeers: true,
					Persistence: func(db *store.Store) docs.VersionedStore {
						pending.PgVersioned = docs.NewPgVersioned(db)
						return pending
					},
				},
			})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edit of a pending question", "Context\n")
			artifact := issue.PrimaryArtifactID
			service := testserver.DocumentServiceIn(t, deps.Docs)
			seeded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
				"actor": apitest.SessionActor(),
				"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
			})
			if seeded.Code != http.StatusOK {
				t.Fatalf("insert the decision: status=%d body=%s", seeded.Code, seeded.Body.String())
			}
			apitest.SettleIssue(t, service, issue.Key)
			id := apitest.BlockAskID(t, handler, issue.Key, "decision")
			input := map[string]any{"actor": apitest.SessionActor(), "question": asked}
			if row.urgencyOnly {
				const urgency = "high"
				if current := testserver.ReadBlockAsk(t, handler, id); current.Urgency != urgency {
					t.Fatalf("the decision has urgency %q, want %q for the unchanged PATCH", current.Urgency, urgency)
				}
				input = map[string]any{"actor": apitest.SessionActor(), "urgency": urgency}
			}
			peer := apitest.ConnectBrowserPeer(t, service, artifact)
			testcleanup.Add(t, peer.Close)
			typed, err := pmdoc.Parse(asked)
			if err != nil {
				t.Fatal(err)
			}
			pending.armed.Store(true)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				for _, node := range tree.Children {
					if node.Type == "ask" && node.ID() == "decision" {
						node.Children[0].Children = typed.Children[0].Children
						return nil
					}
				}
				return errors.New("the seeded decision is missing")
			})
			if room := testwait.Receive(t, "the browser edit to reach the document store", pending.queued); room != artifact {
				t.Fatalf("browser edit reached %s, want %s", room, artifact)
			}
			apitest.WaitForLiveText(t, service, artifact, asked)
			stored := func() (string, int64) {
				t.Helper()
				loaded, err := pending.LoadDocument(t.Context(), artifact)
				if err != nil {
					t.Fatal(err)
				}
				wording, err := docs.AskBlockQuestionMarkdown(apitest.RenderDocument(t, loaded.Doc), "decision")
				if err != nil {
					t.Fatal(err)
				}
				return wording, loaded.Stamp.Version
			}
			initial, beforeVersion := stored()
			if initial != original {
				t.Fatalf("the stored document before PATCH has %q, want %q while the live room holds %q", initial, original, asked)
			}
			savedAsk := func() (question, editedAt string) {
				t.Helper()
				err := database.Pool.QueryRow(t.Context(), `
					select question, coalesce(edited_at::text, '') from asks where id = $1
				`, id).Scan(&question, &editedAt)
				if err != nil {
					t.Fatalf("read the stored ask: %v", err)
				}
				return question, editedAt
			}
			initialQuestion, initialEdit := savedAsk()
			if initialQuestion != original {
				t.Fatalf("the stored ask before PATCH has %q, want %q", initialQuestion, original)
			}
			priorUpdates := apitest.StoredUpdateCount(t, database, artifact)
			var checks *atomic.Int32
			if row.installs > 0 {
				checks = apitest.InstallAtDirectCommit(t, []pmdoc.BlockSchema{
					pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1),
				}[:row.installs]...)
			}
			response := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+id, input)
			if checks != nil && int(checks.Load()) != row.installs+1 {
				t.Errorf("the PATCH compared the schema %d times before its COMMIT, want one more than the %d installs", checks.Load(), row.installs)
			}
			beforeRelease, version := stored()
			updates := apitest.StoredUpdateCount(t, database, artifact)
			if response.Code != row.status {
				t.Errorf("PATCH status = %d, want %d, body=%s", response.Code, row.status, response.Body.String())
			} else if row.refuse {
				code, _ := testserver.RefusalOf(t, response)
				if code != "ISSUE_CLOSED" || !pending.refusedInTx.Load() {
					t.Errorf("PATCH refusal code = %q, transactional storage refusal reached = %t, want ISSUE_CLOSED from storage", code, pending.refusedInTx.Load())
				}
			}
			if beforeRelease != row.stored {
				t.Errorf("stored before release = %q, want %q", beforeRelease, row.stored)
			}
			wantUpdates := priorUpdates
			if !row.refuse {
				wantUpdates++
			}
			if updates != wantUpdates {
				t.Errorf("stored updates after PATCH = %d, want %d", updates, wantUpdates)
			}
			wantVersion := beforeVersion
			if !row.refuse {
				wantVersion++
			}
			if version != wantVersion {
				t.Errorf("durable version after PATCH = %d, want %d", version, wantVersion)
			}
			savedQuestion, savedEdit := savedAsk()
			if savedQuestion != row.stored {
				t.Errorf("stored ask before release = %q, want %q", savedQuestion, row.stored)
			}
			if row.refuse && savedEdit != initialEdit {
				t.Errorf("a refused PATCH changed the ask's edited_at from %q to %q", initialEdit, savedEdit)
			}
			if !row.refuse && (savedEdit == "" || savedEdit == initialEdit) {
				t.Errorf("a successful PATCH left the ask's edited_at at %q", savedEdit)
			}
			if row.rollback {
				select {
				case count := <-pending.appended:
					if count != 1 {
						t.Errorf("the transaction appended %d updates before refusing, want one", count)
					}
				default:
					t.Error("storage did not reach the transaction's append before refusal")
				}
			}
			apitest.CloseTestGate(pending.release)
			testwait.Receive(t, "the held browser append to end", pending.finished)
			if row.refuse {
				peer.AwaitLetGo(t)
			}
			if after, afterVersion := stored(); after != row.stored || afterVersion != version {
				t.Errorf("stored after release = %q at %d, want %q at %d", after, afterVersion, row.stored, version)
			}
			if after := apitest.StoredUpdateCount(t, database, artifact); after != updates {
				t.Errorf("release advanced the stored updates from %d to %d", updates, after)
			}
			if after, afterEdit := savedAsk(); after != row.stored || afterEdit != savedEdit {
				t.Errorf("stored ask after release = %q at %q, want %q at %q", after, afterEdit, row.stored, savedEdit)
			}
			if !row.refuse {
				repeated := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+id, input)
				if repeated.Code != http.StatusOK {
					t.Fatalf("an edit of the already saved wording: %d %s", repeated.Code, repeated.Body.String())
				}
				if after, afterVersion := stored(); after != row.stored || afterVersion != version {
					t.Errorf("repeating the saved edit left %q at %d, want %q at %d", after, afterVersion, row.stored, version)
				}
			}
		})
	}
}
