//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	recordBlockBound  = 20
	recordRequirement = ":::requirement{#r1}\nEvery write is idempotent.\n:::\n"
	recordQuestion    = ":::ask{#r1 urgency=\"med\" multiple=\"false\"}\nIs every write idempotent?\n:::\n"
	recordRemark      = "The first remark."
	recordRemarks     = recordRemark + "\n\nThe second remark."
	recordPremortem   = "# Pre-mortem\n\n## Verdict\n\nShip it.\n\n## " + core.PremortemWorldClassHeading + "\n\nNo write waits.\n\n## " +
		core.PremortemFirstSliceHeading + "\n\nOne index.\n\n## The ten ways it goes wrong\n\n### 1. The migration locks the table\n\n" +
		"- **Early warning:** Writes queue.\n- **Prevention:** Build the index concurrently.\n"
)

func recordHold(t *testing.T, database *store.Store, owner store.Owner) (release func()) {
	t.Helper()
	_, release = recordHeld(t, database, owner)
	return release
}

func recordHeld(t *testing.T, database *store.Store, owner store.Owner) (held pgx.Tx, release func()) {
	t.Helper()
	held, err := database.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, owner)
	})
	if err != nil {
		t.Fatalf("hold %s %s: %v", owner.Kind, owner.Key, err)
	}
	release = sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	return held, release
}

type recordScene struct {
	change, write turnRequest
	stored        func(*testing.T)
}

type recordRig struct {
	process *turnProcess
	issue   string
}

func recordMade[T any](t *testing.T, r recordRig, request turnRequest) T {
	t.Helper()
	call := r.process.send(t, request)
	requireTurnsSucceed(t, call)
	return apitest.DecodeBody[T](t, call.response)
}

func (r recordRig) post(path string, body map[string]any) turnRequest {
	return turnRequest{name: "the write to " + path, method: http.MethodPost, target: "/api/v1/issues/" + r.issue + path, body: body}
}

func (r recordRig) block(document, id string) string {
	return refs.BlockRef("dispatch://"+r.issue+"/"+document, id)
}

func (r recordRig) upload(t *testing.T, name, content string) turnRequest {
	t.Helper()
	return r.post("/artifacts", map[string]any{
		"name": name, "content": content,
		"precondition": apitest.UploadBaseNamed(t, r.process.handler, "/api/v1/issues/"+r.issue+"/artifacts", name),
	})
}

func (r recordRig) lens(t *testing.T, kind string, triggeredBy *string) issues.LensInvokedForTest {
	t.Helper()
	return recordMade[issues.LensInvokedForTest](t, r, r.post("/lenses", map[string]any{
		"on": "dispatch://" + r.issue + "/spec", "kind": kind, "triggered_by": triggeredBy,
	}))
}

func (r recordRig) state(address, state string) turnRequest {
	return r.post(apitest.NodePath(address, "state"), map[string]any{"state": state})
}

func (r recordRig) pointer(address, kind, action, to string, from *string) turnRequest {
	body := map[string]any{"kind": kind, "action": action, "to": to}
	if from != nil {
		body["from"] = *from
	}
	return r.post(apitest.NodePath(address, "pointers"), body)
}

func (r recordRig) proposeDuringUpload(t *testing.T, spec, id string) recordScene {
	t.Helper()
	address := r.block("spec", id)
	return recordScene{
		change: r.upload(t, "spec.md", spec),
		write:  r.state(address, graphstore.StateProposed),
		stored: func(t *testing.T) {
			if state := testserver.StoredNodeOf(t, r.process.seen, address).State; state != graphstore.StateProposed {
				t.Errorf("the block %s is %s, want it proposed", address, state)
			}
		},
	}
}

func (r recordRig) proposeDuringCorrection(kind, id, block string, correction map[string]any) recordScene {
	return recordScene{
		change: turnRequest{name: "the edit of the " + kind, method: http.MethodPatch, target: "/api/v1/" + kind + "s/" + id, body: correction},
		write:  r.state(r.block(kind+"/"+id, block), graphstore.StateProposed),
	}
}

func (r recordRig) requirePrevented(t *testing.T, risk string) {
	t.Helper()
	if checks := apitest.FarEnds(t, r.process.seen, graphstore.KindRisk, risk, graphstore.TuplePreventedBy); len(checks) != 1 {
		t.Errorf("the risk is prevented by %v, want the check of the document created during the wait", checks)
	}
}

func (r recordRig) requireOnlyRiskPrevented(t *testing.T) {
	t.Helper()
	var risk string
	if err := r.process.seen.Pool.QueryRow(testwait.ReadingContext(t), `select id from graph_nodes where kind = $1`, graphstore.KindRisk).Scan(&risk); err != nil {
		t.Fatalf("read the only risk: %v", err)
	}
	r.requirePrevented(t, risk)
}

// If this test fails because it is brittle, delete it.
func TestARecordWriteThatWaitedIsJudgedByWhatItFindsThen(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		scene   func(*testing.T, recordRig) recordScene
		status  int
		refused string
	}{
		{
			name: "a trigger moved from a lens that went away", status: http.StatusNotFound, refused: "NOT_FOUND",
			scene: func(t *testing.T, r recordRig) recordScene {
				from, to := r.lens(t, "trade-off", nil), r.lens(t, "trade-off", nil)
				return recordScene{
					change: r.state(from.Address, graphstore.StateGone),
					write: r.pointer(r.lens(t, "botec", &from.Address).Address, graphstore.TupleTriggeredBy,
						core.PointerRetargetForTest, to.Address, &from.Address),
				}
			},
		},
		{
			name: "a constraint moved from one that went away", status: http.StatusNotFound, refused: "NOT_FOUND",
			scene: func(t *testing.T, r recordRig) recordScene {
				constraint := func(standard string) string {
					return recordMade[issues.ConstraintReadForTest](t, r, r.post("/constraints", map[string]any{"standard": standard, "reference": "its first section"})).Address
				}
				from, to, requirement := constraint("The old standard"), constraint("The new standard"), r.block("spec", "r1")
				requireTurnsSucceed(t, r.process.send(t, r.pointer(requirement, graphstore.TupleConstrainedBy, core.PointerAppendForTest, from, nil)))
				return recordScene{
					change: r.state(from, graphstore.StateGone),
					write:  r.pointer(requirement, graphstore.TupleConstrainedBy, core.PointerRetargetForTest, to, &from),
				}
			},
		},
		{
			name: "a state on a block of a document that now owes its index", status: http.StatusConflict, refused: "BLOCK_INDEX_OWED",
			scene: func(t *testing.T, r recordRig) recordScene {
				return r.proposeDuringUpload(t, recordRequirement+"\n"+turnParagraphs(recordBlockBound+1), "r1")
			},
		},
		{
			name: "a state on a block that became an ask", status: http.StatusConflict, refused: "ASK_HOLDS_STATE",
			scene: func(t *testing.T, r recordRig) recordScene { return r.proposeDuringUpload(t, recordQuestion, "r1") },
		},
		{
			name: "a state on a block that a comment lost", status: http.StatusNotFound, refused: "NOT_FOUND",
			scene: func(t *testing.T, r recordRig) recordScene {
				comment := recordMade[model.Comment](t, r, turnComment(r.issue, recordRemarks))
				return r.proposeDuringCorrection("comment", comment.ID, "b2", map[string]any{"body": recordRemark})
			},
		},
		{
			name: "a state on a block that a message lost", status: http.StatusNotFound, refused: "NOT_FOUND",
			scene: func(t *testing.T, r recordRig) recordScene {
				message := recordMade[model.Message](t, r, turnMessage(r.issue, recordRemarks))
				return r.proposeDuringCorrection("message", message.ID, "b2", map[string]any{"body": recordRemark})
			},
		},
		{
			name: "a state on an option that an ask lost", status: http.StatusNotFound, refused: "NOT_FOUND",
			scene: func(t *testing.T, r recordRig) recordScene {
				options := []map[string]string{{"label": "Monday", "description": "Early."}, {"label": "Tuesday", "description": "Late."}}
				ask := recordMade[model.Ask](t, r, r.post("/asks", map[string]any{"question": "Which day do we ship?", "options": options}))
				return r.proposeDuringCorrection("ask", ask.ID, "b3", map[string]any{"options": options[:1]})
			},
		},
		{
			name: "a state on a block that a document gained", status: http.StatusOK,
			scene: func(t *testing.T, r recordRig) recordScene {
				return r.proposeDuringUpload(t, recordRequirement+"\n:::requirement{#r2}\nEvery read is current.\n:::\n", "r2")
			},
		},
		{
			name: "a state on a block that a document got back", status: http.StatusOK,
			scene: func(t *testing.T, r recordRig) recordScene {
				requireTurnsSucceed(t, r.process.send(t, r.upload(t, "spec.md", "No requirement yet.\n")))
				return r.proposeDuringUpload(t, recordRequirement, "r1")
			},
		},
		{
			name: "a state on a block of a document that owes its index no more", status: http.StatusOK,
			scene: func(t *testing.T, r recordRig) recordScene {
				requireTurnsSucceed(t, r.process.send(t, r.upload(t, "spec.md", recordRequirement+"\n"+turnParagraphs(recordBlockBound+1))))
				return r.proposeDuringUpload(t, recordRequirement, "r1")
			},
		},
		{
			name: "a state on a block that is an ask no more", status: http.StatusOK,
			scene: func(t *testing.T, r recordRig) recordScene {
				requireTurnsSucceed(t, r.process.send(t, r.upload(t, "spec.md", recordQuestion)))
				return r.proposeDuringUpload(t, recordRequirement, "r1")
			},
		},
		{
			name: "a prevention by a check whose document was created", status: http.StatusOK,
			scene: func(t *testing.T, r recordRig) recordScene {
				risk := recordMade[issues.RiskWrittenForTest](t, r, r.post("/risks", map[string]any{
					"lens": r.lens(t, graphstore.LensKindPreMortem, nil).Address, "heading": "The migration locks the table.",
					"early_warning": "Writes queue.", "prevention": "Build the index concurrently.",
				}))
				return recordScene{
					change: r.upload(t, "verification.md", apitest.CheckServing("k1", r.block("spec", "r1"))),
					write:  r.pointer(risk.Address, graphstore.TuplePreventedBy, core.PointerAppendForTest, r.block("artifact/verification-md", "k1"), nil),
					stored: func(t *testing.T) { r.requirePrevented(t, risk.ID) },
				}
			},
		},
		{
			name: "a risk that a check prevents whose document was created", status: http.StatusCreated,
			scene: func(t *testing.T, r recordRig) recordScene {
				return recordScene{
					change: r.upload(t, "verification.md", apitest.CheckServing("k1", r.block("spec", "r1"))),
					write: r.post("/risks", map[string]any{
						"lens": r.lens(t, graphstore.LensKindPreMortem, nil).Address, "heading": "The migration locks the table.",
						"early_warning": "Writes queue.", "prevention": "Build the index concurrently.",
						"prevented_by": r.block("artifact/verification-md", "k1"),
					}),
					stored: r.requireOnlyRiskPrevented,
				}
			},
		},
		{
			name: "the conversion of a pre-mortem that names a check whose document was created", status: http.StatusOK,
			scene: func(t *testing.T, r recordRig) recordScene {
				requireTurnsSucceed(t, r.process.send(t, r.upload(t, "pre-mortem.md", recordPremortem)))
				return recordScene{
					change: r.upload(t, "verification.md", apitest.CheckServing("k1", r.block("spec", "r1"))),
					write: r.post("/artifacts/pre-mortem-md/premortem-convert", map[string]any{"prevented_by": []map[string]any{
						{"risk": 1, "checks": []string{r.block("artifact/verification-md", "k1")}, "reason": "The check finds the lock."},
					}}),
					stored: r.requireOnlyRiskPrevented,
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcessOf(t, storetest.Open(t), "turn-one", turnPoolSize, testserver.TestServerOptions{DeferBlockIndexBlocks: recordBlockBound})
			turnProject(t, process.handler, "TEST")
			scene := test.scene(t, recordRig{process: process, issue: turnIssue(t, process.handler, "TEST", "The issue", recordRequirement).Key})
			change := process.sendHeld(t, scene.change)
			write := process.send(t, scene.write)
			if place := process.awaitPlaces(t, "the write to answer or to wait", write); place.InMemory != 1 {
				t.Fatalf("the write is not in memory while its issue is busy: %s", place)
			}
			change.holds.release()
			requireTurnsSucceed(t, change)
			testwait.Receive(t, "the write to answer", write.done)
			if test.refused != "" {
				apitest.RequireRefused(t, write.response, test.status, test.refused)
				return
			}
			apitest.RequireTaken(t, "the write", write.response, test.status)
			scene.stored(t)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestASnoozeWhoseTimePassedWhileItWaitedIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		write func(ask, issue, until string) turnRequest
	}{
		{"alone", func(ask, _, until string) turnRequest {
			return turnRequest{
				name: "the snooze", method: http.MethodPut, target: "/api/v1/me/asks/" + ask + "/snooze",
				body: map[string]any{"snoozed_until": until},
			}
		}},
		{"in a batch of marks", func(ask, issue, until string) turnRequest {
			return turnRequest{
				name: "the marks", method: http.MethodPatch, target: "/api/v2/me/marks",
				body: map[string]any{"items": []map[string]any{
					{"kind": "issue", "id": issue, "pinned": true}, {"kind": "ask", "id": ask, "snoozed_until": until},
				}},
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			issue := turnIssue(t, process.handler, "TEST", "The issue", "").Key
			ask := recordMade[model.Ask](t, recordRig{process: process, issue: issue}, turnAsk(issue, "Which day do we ship?")).ID
			release := recordHold(t, process.store, store.ProjectOwner("TEST"))
			var until time.Time
			var snooze *turnCall
			for ahead := time.Second; ; ahead *= 2 {
				until = apitest.DatabaseClock(t, process.seen).Add(ahead)
				snooze = process.send(t, test.write(ask, issue, until.Format(time.RFC3339Nano)))
				place := process.awaitPlaces(t, "the snooze to answer or to wait", snooze)
				if place.Answered == 1 && ahead < time.Minute {
					continue
				}
				if place.InMemory != 1 {
					t.Fatalf("the snooze is not in memory while its project is busy: %s", place)
				}
				break
			}
			apitest.AwaitDatabasePast(t, process.seen, until)
			release()
			testwait.Receive(t, "the snooze to answer", snooze.done)
			apitest.RequireRefused(t, snooze.response, http.StatusBadRequest, "SNOOZE_INPUT")
			if stored := apitest.CountRows(t, process.seen, `
				select (select count(*) from user_ask_snooze) + (select count(*) from user_issue_state where pinned)
			`); stored != 0 {
				t.Errorf("%d marks are stored, want none", stored)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARemovalThatWaitedRemovesTheSourceAddedMeanwhile(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, path, table, add string }{
		{
			"an architecture source", apitest.SourcePath("TEST", "acme/app"), "architecture_sources",
			`insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ('TEST', 'acme/app', 'main', 1, '{"kind":"user","id":"alice"}')`,
		},
		{
			"a spec source", "/api/v1/projects/TEST/spec-sources/acme/app", "spec_sources",
			`insert into spec_sources (project_key, repo, branch, created_by) values ('TEST', 'acme/app', 'main', '{"kind":"user","id":"alice"}')`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			release := recordHold(t, process.store, store.ProjectOwner("TEST"))
			removal := process.send(t, turnRequest{name: "the removal", method: http.MethodDelete, target: test.path})
			if place := process.awaitPlaces(t, "the removal to answer or to wait", removal); place.InMemory != 1 {
				t.Fatalf("the removal is not in memory while its project is busy: %s", place)
			}
			apitest.SeedExec(t, process.seen, "add "+test.name, test.add)
			release()
			testwait.Receive(t, "the removal to answer", removal.done)
			apitest.RequireTaken(t, "the removal", removal.response, http.StatusNoContent)
			if left := apitest.CountRows(t, process.seen, `select count(*) from `+test.table); left != 0 {
				t.Errorf("%d rows of %s are left, want none", left, test.table)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARetractionThatWaitedIsRefusedWhereItsCheckBecamePrivate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Holds the check", map[string]any{"spec": "# Spec"})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", apitest.TwoChecks)
	child := rig.Issue(t, apitest.BrokerTestProject, "Records the result", map[string]any{"parent": parent})
	recorded := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/issues/"+child+"/results", apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil))
	apitest.RequireTaken(t, "the result", recorded, http.StatusCreated)
	result := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
	release := recordHold(t, rig.Database, store.IssueOwner(parent))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/results/"+result+"/retract", map[string]any{"reason": "The run was against the wrong commit."})
	}()
	if response, early := storetest.AwaitWriterInMemory(t, rig.Database, "the retraction", answered); early {
		t.Fatalf("the retraction answered while the issue of its check was busy: %d %s", response.Code, response.Body)
	}
	rig.MakePrivate(t)
	release()
	apitest.RequireRefused(t, testwait.Receive(t, "the retraction to answer", answered), http.StatusForbidden, "PROJECT_SCOPE")
	if stored := apitest.CountRows(t, rig.Database, `select count(*) from check_result_retractions`); stored != 0 {
		t.Errorf("%d retractions are stored, want none", stored)
	}
}

// If this test fails because it is brittle, delete it.
func TestAStatusWriteIsJudgedByTheProvenSessionsSettingWhoseChangeStillWaits(t *testing.T) {
	t.Parallel()
	setting := "/api/v1/projects/" + apitest.BrokerTestProject + "/proven-sessions"
	for _, test := range []struct {
		name string
		on   bool
	}{{"turned on", true}, {"turned off", false}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			serving := testserver.UnlistedProject.Serving
			serving.Settle = time.Hour
			rig := testserver.NewLegionStatusRigOn(t, serving)
			tree := rig.ManagedTree(t, apitest.WorkingChild)
			elsewhere, pid := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
			unproven := testserver.UnprovenArchitect(&testserver.LegionStatusRig{BrokerTokenRig: &testserver.BrokerTokenRig{Handler: elsewhere}}).As
			change := func() *httptest.ResponseRecorder { return rig.AsPerson(t, http.MethodPut, setting, map[string]any{}) }
			if !test.on {
				apitest.RequireTaken(t, "turn proven sessions on", change(), http.StatusOK)
				change = func() *httptest.ResponseRecorder { return rig.AsPerson(t, http.MethodDelete, setting, nil) }
			}
			held, release := recordHeld(t, rig.Database, store.ProjectOwner(apitest.BrokerTestProject))
			changed, cleared := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
			go func() { changed <- change() }()
			if response, early := storetest.AwaitWriterInMemory(t, rig.Database, "the change of proven sessions", changed); early {
				t.Fatalf("the change of proven sessions answered while its project was busy: %d %s", response.Code, response.Body)
			}
			go func() {
				cleared <- unproven.Send(t, http.MethodPatch, "/api/v2/issues/"+tree.Child, map[string]any{"parent": nil})
			}()
			response, answered := storetest.WaitForQueuedBehind(t, held, pid, cleared)
			release()
			if !answered {
				response = testwait.Receive(t, "the clear of the child's parent", cleared)
			}
			apitest.RequireTaken(t, "the change of proven sessions", testwait.Receive(t, "the change of proven sessions", changed), http.StatusOK)
			parent := ""
			if test.on {
				apitest.RequireTaken(t, "the clear without proof", response, http.StatusOK)
			} else {
				apitest.RequireRefused(t, response, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
				parent = tree.Root
			}
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, tree.Child, apitest.WorkingChild.Child, parent)
			if stored := apitest.CountRows(t, rig.Database, `select count(*) from projects where key = $1 and proven_sessions = $2`, apitest.BrokerTestProject, test.on); stored != 1 {
				t.Errorf("the project does not hold proven sessions %s", test.name)
			}
		})
	}
}
