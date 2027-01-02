//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	conversionKey    = "convert-the-pre-mortem"
	savedRiskWords   = "no user sees anything"
	typedRiskWords   = "no user sees anything useful"
	retypedRiskWords = "no user sees anything useful this quarter"
)

type settlingDocuments struct {
	docs.API
	settle func(ctx context.Context, documents docs.API, artifactID string) error
}

func (d settlingDocuments) SettleDocument(ctx context.Context, artifactID string) error {
	return d.settle(ctx, d.API, artifactID)
}

func registerSettling(settle func(ctx context.Context, documents docs.API, artifactID string) error) testserver.RegisterServer {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		deps.Docs = settlingDocuments{API: deps.Docs, settle: settle}
		return api.RegisterForTest(mux, lifetime, deps)
	}
}

type typedPremortem struct {
	testserver.PremortemRig
	service *docs.Service
	peer    *apitest.SyncedPeer
}

func newTypedPremortem(t *testing.T, register testserver.RegisterServer) *typedPremortem {
	t.Helper()
	rig := testserver.NewPremortemRigOn(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true, DocumentTestHooks: true, Register: register})
	service := rig.Deps.Docs.(*docs.Service)
	peer := apitest.ConnectBrowserPeer(t, service, rig.DocumentID)
	testcleanup.Add(t, peer.Close)
	return &typedPremortem{PremortemRig: rig, service: service, peer: peer}
}

func (p *typedPremortem) newestUpdate(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, p.Database, `select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, p.DocumentID)
}

func (p *typedPremortem) awaitUpdateAfter(t *testing.T, before int64) {
	t.Helper()
	testwait.UntilPolling(t, 10*time.Millisecond, fmt.Sprintf("an update of the document after %d to be stored (the newest)", before), func() (int64, bool) {
		newest := p.newestUpdate(t)
		return newest, newest > before
	})
}

func (p *typedPremortem) send(t *testing.T, find, with string) (before int64) {
	t.Helper()
	before = p.newestUpdate(t)
	p.peer.Edit(t, func(tree *pmdoc.Node) error {
		if !apitest.ReplaceInTextRun(tree, find, with) {
			return fmt.Errorf("the document holds no text %q", find)
		}
		return nil
	})
	return before
}

func (p *typedPremortem) typeStored(t *testing.T, find, with string) {
	t.Helper()
	p.awaitUpdateAfter(t, p.send(t, find, with))
}

func (p *typedPremortem) conversion(t *testing.T, login string) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+p.Issue+"/artifacts/"+p.Slug+"/premortem-convert",
		map[string]any{"prevented_by": p.PremortemMap(), "dry_run": false}, login)
	request.Header.Set("Idempotency-Key", conversionKey)
	return request
}

func (p *typedPremortem) convertAs(t *testing.T, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	p.Handler.ServeHTTP(response, p.conversion(t, login))
	return response
}

func (p *typedPremortem) headingWith(words string) string {
	return strings.Replace(p.Capture.Risks[0].Title, savedRiskWords, words, 1)
}

func (p *typedPremortem) requireConverted(t *testing.T, report documents.PremortemReport, version int, words string) {
	t.Helper()
	if report.AlreadyConverted || report.Document.Version != version || len(report.Risks) != 11 {
		t.Fatalf("the conversion answers already_converted=%t, version %d and %d risks, want a first conversion of version %d with eleven",
			report.AlreadyConverted, report.Document.Version, len(report.Risks), version)
	}
	if got, want := report.Risks[0].Heading, p.headingWith(words); got != want {
		t.Errorf("risk 0's heading reads %q, want %q", got, want)
	}
}

func (p *typedPremortem) requireStanding(t *testing.T) {
	t.Helper()
	if retired := apitest.CountRows(t, p.Database, `select count(*) from artifact_retirements where artifact_id = $1`, p.DocumentID); retired != 0 {
		t.Errorf("the refused conversion retired the document")
	}
	if !slices.Contains(testserver.IssueDocumentIDs(t, p.Handler, p.Issue), p.DocumentID) {
		t.Errorf("the issue no longer lists the document after the refused conversion")
	}
	if lenses, moves := p.Counts(graphstore.KindLens, graphstore.TupleMovedTo); lenses != 0 || moves != 0 {
		t.Errorf("the refused conversion left %d lenses and %d moved addresses, want none", lenses, moves)
	}
}

func (p *typedPremortem) requireTypingRefused(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	refusal := apitest.RequireRefused(t, response, http.StatusConflict, "STATE_STALE")
	for _, words := range []string{
		p.Slug, "typing that no version holds", "send the conversion again", "no room for another version", "upload its text again",
	} {
		if !strings.Contains(strings.ToLower(refusal.Error), strings.ToLower(words)) {
			t.Errorf("the refusal %q does not say %q", refusal.Error, words)
		}
	}
}

func TestConvertPremortemTakesTheTypingThatNoVersionHolds(t *testing.T) {
	t.Parallel()
	var rig *typedPremortem
	rig = newTypedPremortem(t, registerSettling(func(ctx context.Context, documents docs.API, artifactID string) error {
		return errors.Join(rig.service.ReleaseRoomPersistenceHold(artifactID), documents.SettleDocument(ctx, artifactID))
	}))
	if err := rig.service.HoldRoomPersistence(rig.DocumentID, time.Hour); err != nil {
		t.Fatalf("hold the store of the document's edits: %v", err)
	}
	testcleanup.Add(t, func() { _ = rig.service.ReleaseRoomPersistenceHold(rig.DocumentID) })
	before := rig.send(t, savedRiskWords, typedRiskWords)
	testwait.Until(t, "the server to hold the typing", func() (string, bool) {
		text, err := rig.service.Text(t.Context(), rig.DocumentID)
		return fmt.Sprint(err), err == nil && strings.Contains(text, typedRiskWords)
	})

	dry := rig.Convert(rig.PremortemMap(), true)
	rig.requireConverted(t, dry, 1, savedRiskWords)
	if newest := apitest.LatestVersion(t, rig.Database, rig.DocumentID); newest.Number != 1 {
		t.Fatalf("the document's newest version is %d after a dry run, want 1", newest.Number)
	}

	if newest := rig.newestUpdate(t); newest != before {
		t.Fatalf("update %d was stored before the conversion, so this test shows nothing of an edit that is not stored", newest)
	}
	response := apitest.WantStatus(t, "convert the typed pre-mortem", rig.convertAs(t, "bob"), http.StatusOK)
	rig.requireConverted(t, apitest.DecodeBody[documents.PremortemReport](t, response), 2, typedRiskWords)
	if again := apitest.WantStatus(t, "send the conversion again", rig.convertAs(t, "bob"), http.StatusOK); again.Body.String() != response.Body.String() {
		t.Errorf("the repeated conversion answers %s, want its first answer %s", again.Body, response.Body)
	}
	if text := apitest.LatestVersionText(t, rig.Database, rig.DocumentID); !strings.Contains(text, rig.headingWith(typedRiskWords)) {
		t.Errorf("the retired document's newest version lacks the heading %q", rig.headingWith(typedRiskWords))
	}
	var number int
	var authors []model.Actor
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select number, authors from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, rig.DocumentID).Scan(&number, &authors); err != nil {
		t.Fatalf("read the newest version's authors: %v", err)
	}
	if number != 2 || len(authors) != 1 || authors[0].Kind != "user" || authors[0].ID != "alice" {
		t.Errorf("the newest version is %d by %+v, want version 2 by alice, who typed, and not by bob, who converted", number, authors)
	}
}

func TestConvertPremortemTakesADocumentWhoseTypingWasTakenBack(t *testing.T) {
	t.Parallel()
	rig := newTypedPremortem(t, nil)
	rig.typeStored(t, savedRiskWords, typedRiskWords)
	rig.typeStored(t, typedRiskWords, savedRiskWords)
	if newer := apitest.CountRows(t, rig.Database, `
		select count(*) from doc_updates u where u.artifact_id = $1 and u.content_changed
			and u.version > (select max(v.doc_update_version) from artifact_versions v where v.artifact_id = $1)
	`, rig.DocumentID); newer == 0 {
		t.Fatal("the document holds no changed edit that is newer than its version")
	}

	rig.requireConverted(t, rig.Convert(rig.PremortemMap(), false), 1, savedRiskWords)
}

func TestConvertPremortemRefusesTypingThatGetsNoVersion(t *testing.T) {
	t.Parallel()
	for _, settlement := range []struct {
		name string
		err  error
	}{
		{"the settlement writes nothing", nil},
		{"the settlement answers an error", errors.New("the settlement did not run")},
	} {
		t.Run(settlement.name, func(t *testing.T) {
			rig := newTypedPremortem(t, registerSettling(func(context.Context, docs.API, string) error { return settlement.err }))
			rig.typeStored(t, savedRiskWords, typedRiskWords)
			before := rig.StoreCounts()

			rig.requireTypingRefused(t, rig.convertAs(t, "alice"))
			if after := rig.StoreCounts(); after != before {
				t.Errorf("the refused conversion left %v nodes and tuples, want the %v it found", after, before)
			}
			rig.requireStanding(t)
		})
	}
}

func TestConvertPremortemRefusesAnEditThatArrivesAfterItsVersion(t *testing.T) {
	t.Parallel()
	var rig *typedPremortem
	typed := false
	rig = newTypedPremortem(t, registerSettling(func(ctx context.Context, documents docs.API, artifactID string) error {
		err := documents.SettleDocument(ctx, artifactID)
		if !typed {
			typed = true
			rig.typeStored(t, typedRiskWords, retypedRiskWords)
		}
		return err
	}))
	rig.typeStored(t, savedRiskWords, typedRiskWords)

	rig.requireTypingRefused(t, rig.convertAs(t, "alice"))
	rig.requireStanding(t)

	rig.requireConverted(t, rig.Convert(rig.PremortemMap(), false), 3, retypedRiskWords)
}

func TestConvertPremortemNamesAnElementOfANewerBuild(t *testing.T) {
	t.Parallel()
	rig := newTypedPremortem(t, nil)
	before := rig.newestUpdate(t)
	if err := rig.service.InjectUnknownElementForTest(t.Context(), rig.DocumentID); err != nil {
		t.Fatalf("write an element that this build does not know: %v", err)
	}
	rig.awaitUpdateAfter(t, before)
	_, err := rig.service.TextWithSchemaVersion(t.Context(), rig.DocumentID)
	cause := core.UnreadableDocumentWords(err)
	if !strings.Contains(cause, docs.UnknownElementForTest) {
		t.Fatalf("a read of the document answers %v, want a refusal that names %q", err, docs.UnknownElementForTest)
	}

	refusal := apitest.RequireRefused(t, rig.convertAs(t, "alice"), http.StatusConflict, "STATE_STALE")
	for _, words := range []string{rig.Slug, cause} {
		if !strings.Contains(refusal.Error, words) {
			t.Errorf("the refusal %q does not say %q", refusal.Error, words)
		}
	}
	if strings.Contains(strings.ToLower(refusal.Error), "upload") {
		t.Errorf("the refusal %q advises an upload, which would lose the element", refusal.Error)
	}
	rig.requireStanding(t)
}

func TestConvertPremortemNamesWhyItsDocumentCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		spoil func(ctx context.Context, database *store.Store, document string) error
	}{
		{"a stored edit is broken", func(ctx context.Context, database *store.Store, document string) error {
			_, err := database.Pool.Exec(ctx, `insert into doc_updates (artifact_id, version, update, content_changed)
				select $1, max(version) + 1, '\xff'::bytea, true from doc_updates where artifact_id = $1`, document)
			return err
		}},
		{"its content is outside the schema", docs.OutsideSchemaCorruptionsForTest[0].Corrupt},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newTypedPremortem(t, nil)
			rig.peer.CloseAndWait(t)
			if err := rig.service.Evict(t.Context(), rig.DocumentID); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			if err := test.spoil(t.Context(), rig.Database, rig.DocumentID); err != nil {
				t.Fatalf("spoil the stored document: %v", err)
			}
			apitest.SeedExec(t, rig.Database, "the settlement that the edit owes",
				`insert into doc_settlements_pending (artifact_id) values ($1) on conflict do nothing`, rig.DocumentID)
			_, err := rig.service.TextWithSchemaVersion(t.Context(), rig.DocumentID)
			cause := core.UnreadableDocumentWords(err)
			if cause == "" {
				t.Fatalf("a read of the document answers %v, want a refusal that Dispatch has words for", err)
			}

			refusal := apitest.RequireRefused(t, rig.convertAs(t, "alice"), http.StatusConflict, "STATE_STALE")
			if !strings.Contains(refusal.Error, cause) || strings.Contains(refusal.Error, "upload its text again") {
				t.Errorf("the refusal reads %q, want the cause %q and no advice to upload the text", refusal.Error, cause)
			}
			rig.requireStanding(t)
		})
	}
}

func TestConvertPremortemKeepsTypingOutUntilItCommits(t *testing.T) {
	t.Parallel()
	const retirement = `insert into artifact_retirements (artifact_id, retired_at, last_retired_at) values ($1::uuid, now(), now())`

	t.Run("the typing is stored after the conversion", func(t *testing.T) {
		rig := newTypedPremortem(t, nil)
		release := apitest.HoldLock(t, rig.Database, retirement, rig.DocumentID)
		answered := apitest.StartResultRequest(rig.Handler, rig.conversion(t, "alice"))
		apitest.AwaitLockWaiters(t, rig.Database, 1)

		before := rig.send(t, savedRiskWords, typedRiskWords)
		newest := testwait.UntilPolling(t, 5*time.Millisecond, "the typing to wait for a lock or to be stored (the newest stored update)", func() (int64, bool) {
			newest := rig.newestUpdate(t)
			return newest, newest > before || apitest.LockWaiters(t, rig.Database) >= 2
		})
		if newest > before {
			t.Errorf("update %d was stored while the conversion waited, want none after %d before the conversion ends", newest, before)
		}

		release()
		response := apitest.WantStatus(t, "convert after the wait", apitest.AwaitAnswer(t, answered, "the conversion"), http.StatusOK)
		rig.requireConverted(t, apitest.DecodeBody[documents.PremortemReport](t, response), 1, savedRiskWords)
		rig.awaitUpdateAfter(t, before)
	})

	t.Run("a conversion past its bound lets go", func(t *testing.T) {
		rig := newTypedPremortem(t, nil)
		release := apitest.HoldLock(t, rig.Database, retirement, rig.DocumentID)
		answered := apitest.StartResultRequest(rig.Handler, rig.conversion(t, "alice"))
		response, ended := testwait.Within(answered, 2*core.ServerTransactionBoundForTest)
		release()
		if !ended {
			apitest.AwaitAnswer(t, answered, "the conversion")
			t.Fatalf("the conversion still waited after twice its transaction's bound of %s", core.ServerTransactionBoundForTest)
		}
		apitest.RequireRefused(t, response, http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT")
		rig.requireStanding(t)
	})
}

func TestConvertPremortemTakesAQuestionEditedThroughTheAPI(t *testing.T) {
	t.Parallel()
	const verdictHeading, question = "## Verdict (confidence: high)\n\n", "Which transport ships first?"
	rig := testserver.NewPremortemRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	if !strings.Contains(rig.Capture.Document.Markdown, verdictHeading) {
		t.Fatalf("the captured pre-mortem holds no heading %q", verdictHeading)
	}
	uploaded := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "premortem-with-a-decision.md",
		strings.Replace(rig.Capture.Document.Markdown, verdictHeading, verdictHeading+apitest.TransportAsk+"\n", 1)).Artifact
	rig.Slug, rig.RefKey, rig.DocumentID = uploaded.Slug, uploaded.RefKey, uploaded.ID
	rig.Address = "dispatch://" + rig.Issue + "/artifact/" + uploaded.Slug
	apitest.SettleIssue(t, rig.Deps.Docs.(*docs.Service), rig.Issue)
	askID := apitest.BlockAskID(t, rig.Handler, rig.Issue, "decision")
	before := apitest.LatestVersion(t, rig.Database, rig.DocumentID).Number

	apitest.WantStatus(t, "reword the question", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/asks/"+askID,
		map[string]any{"question": question}, "alice"), http.StatusOK)
	if after := apitest.LatestVersion(t, rig.Database, rig.DocumentID).Number; after != before ||
		strings.Contains(apitest.LatestVersionText(t, rig.Database, rig.DocumentID), question) {
		t.Fatalf("the document's newest version is %d after the reword, want version %d without the new question", after, before)
	}

	report := rig.Convert(rig.PremortemMap(), false)
	if report.Document.Version != before+1 {
		t.Errorf("the conversion answers version %d, want %d, which holds the new question", report.Document.Version, before+1)
	}
	if report.Lens.Verdict == nil || report.Lens.Address == nil {
		t.Fatalf("the conversion answers the lens %+v, want its address and verdict", report.Lens)
	}
	stored := apitest.StoredText(t, rig.Database, "the lens's verdict", `
		select attributes->>'`+graphstore.AttributeVerdict+`' from graph_nodes where kind = $1 and id = $2
	`, graphstore.KindLens, strings.TrimPrefix(*report.Lens.Address, "dispatch://"+graphstore.KindLens+"/"))
	for _, verdict := range []struct{ name, text string }{{"answered", *report.Lens.Verdict}, {"stored", stored}} {
		if !strings.Contains(verdict.text, question) {
			t.Errorf("the %s verdict does not hold the question %q: %q", verdict.name, question, verdict.text)
		}
	}
}

func TestConvertPremortemOfAConvertedDocumentWithTypingAnswersItsLens(t *testing.T) {
	t.Parallel()
	rig := newTypedPremortem(t, nil)
	converted := rig.Convert(rig.PremortemMap(), false)
	rig.requireConverted(t, converted, 1, savedRiskWords)
	if converted.Lens.Address == nil {
		t.Fatal("the conversion answers no lens address")
	}
	before := rig.newestUpdate(t)
	apitest.SeedExec(t, rig.Database, "a changed edit of the retired document", `
		insert into doc_updates (artifact_id, version, update, content_changed)
		select artifact_id, version + 1, update, true from doc_updates where artifact_id = $1 order by version desc limit 1
	`, rig.DocumentID)
	apitest.SeedExec(t, rig.Database, "the settlement that the edit owes",
		`insert into doc_settlements_pending (artifact_id) values ($1) on conflict do nothing`, rig.DocumentID)
	if newest := rig.newestUpdate(t); newest <= before {
		t.Fatalf("the document's newest update is %d, want one after %d", newest, before)
	}
	counts := rig.StoreCounts()

	again := rig.Convert(rig.PremortemMap(), false)
	if !again.AlreadyConverted || again.Lens.Address == nil || *again.Lens.Address != *converted.Lens.Address {
		t.Errorf("the second conversion answers already_converted=%t and the lens %+v, want true and %s",
			again.AlreadyConverted, again.Lens, *converted.Lens.Address)
	}
	if after := rig.StoreCounts(); after != counts {
		t.Errorf("the second conversion left %v nodes and tuples, want the %v it found", after, counts)
	}
	if retirements := rig.Retirements(rig.DocumentID); len(retirements) != 1 {
		t.Errorf("the document has the retirements %q, want one", retirements)
	}
}
