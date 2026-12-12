package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func copiedWriterHandler(t *testing.T, deps Deps, recorder *refusedStatements) (http.Handler, uint32) {
	t.Helper()
	deps.System = &store.Store{Pool: storetest.Traced(t, deps.System.Pool, recorder, nil)}
	return oneConnectionHandler(t, deps)
}

func testCopiedProjectRealVersionCycle(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "ACME", "A real version cycle", "# Kept\n\nOld text.\n")
	w := newRuleProjectFillWorld(t, database)
	block := w.text(`select block_id from document_blocks where artifact_id = $1::uuid and type = 'paragraph' order by block_id limit 1`, issue.PrimaryArtifactID)
	address := w.text(`select node_id from document_blocks where artifact_id = $1::uuid and block_id = $2`, issue.PrimaryArtifactID, block)
	w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', '00000000-0000-4000-8000-000000000083', 'block', $1)`, address)
	recorder := &refusedStatements{}
	handler, pid := copiedWriterHandler(t, deps, recorder)
	holder := copiedProjectTx(t, database)
	defer holder.Rollback(context.Background())
	copiedProjectExec(t, holder, `select 1 from refs where from_id = '00000000-0000-4000-8000-000000000083' for update`)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "delete", "block": block}},
		}, "alice")
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the version never waited for the link: %d %s", answer.Code, answer.Body.String())
	}
	hand := make(chan error, 1)
	go func() {
		defer holder.Rollback(context.Background())
		err := store.LockOwner(t.Context(), holder, store.IssueOwner(issue.Key))
		if err == nil {
			err = holder.Commit(t.Context())
		}
		hand <- err
	}()
	handErr := testwait.Receive(t, "the hand side of the real cycle", hand)
	answer := testwait.Receive(t, "the version request after the real cycle", answered)
	victims := strings.Count(recorder.since(0), "SQLSTATE 40P01")
	if state := copiedProjectSQLFailure(handErr); state == "40P01/" {
		victims++
	} else if state != "" {
		t.Fatalf("hand transaction: %v", handErr)
	}
	if victims != 1 || answer.Code != http.StatusOK {
		t.Fatalf("victims=%d request=%d %s; refused statements: %s", victims, answer.Code, answer.Body.String(), recorder.since(0))
	}
	if got := w.text(`select to_rule_project from refs where from_id = '00000000-0000-4000-8000-000000000083'`); got != "" {
		t.Fatalf("the deleted block's link still holds %q", got)
	}
}

func testCopiedProjectCrossingVersions(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"acting", "switched_after_begin", "failed_gate_try", "index_ticks"} {
		for _, rightFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/right_first_%t", mode, rightFirst), func(t *testing.T) {
				t.Parallel()
				if mode == "index_ticks" {
					testCopiedProjectCrossingTicks(t, rightFirst)
					return
				}
				handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
				left := createInteractionIssue(t, handler, "ACME", "Left citation", "# Left\n\nOld text.\n")
				right := createInteractionIssue(t, handler, "BETA", "Right citation", "# Right\n\nOld text.\n")
				w := newRuleProjectFillWorld(t, database)
				ids := []string{left.PrimaryArtifactID, right.PrimaryArtifactID}
				blocks, refsByID := make([]string, 2), make([]string, 2)
				for index, id := range ids {
					blocks[index] = w.text(`select block_id from document_blocks where artifact_id = $1::uuid and excerpt like '%Old text.%' order by block_id limit 1`, id)
					refsByID[index] = w.text(`select ref_key from artifacts where id = $1::uuid`, id)
				}
				for index, id := range ids {
					other := 1 - index
					answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", map[string]any{
						"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "A citation of " + refs.BlockRef("dispatch://"+refsByID[other], blocks[other]) + "."}},
					}, "alice")
					if answer.Code != http.StatusOK {
						t.Fatalf("seed crossing citation: %d %s", answer.Code, answer.Body.String())
					}
				}
				w.exec(`create function hold_crossing_version() returns trigger language plpgsql as $$
					begin
						if new.number > 2 then
							update refs set source_seq = source_seq where from_kind = 'artifact' and from_id = new.artifact_id::text;
							perform pg_advisory_xact_lock(7301, hashtext(new.artifact_id::text));
						end if;
						return new;
					end $$`)
				w.exec(`create trigger zz_hold_crossing_version before insert on artifact_versions for each row execute function hold_crossing_version()`)
				barrier := copiedProjectTx(t, database)
				defer barrier.Rollback(context.Background())
				for _, id := range ids {
					copiedProjectExec(t, barrier, `select pg_advisory_xact_lock(7301, hashtext($1))`, id)
				}
				var arrival pgx.Tx
				if mode == "switched_after_begin" {
					w.register("00000000-0000-4000-8000-000000000084", 0, 0)
				} else if mode == "failed_gate_try" {
					arrival = copiedProjectTx(t, database)
					defer arrival.Rollback(context.Background())
					copiedProjectExec(t, arrival, `insert into server_processes (instance, signing_keys, owner_lock_protocol) values ('00000000-0000-4000-8000-000000000085', '{}', 1)`)
				}
				recorders := []*refusedStatements{{}, {}}
				handlers, pids := make([]http.Handler, 2), make([]uint32, 2)
				for index := range handlers {
					handlers[index], pids[index] = copiedWriterHandler(t, deps, recorders[index])
				}
				answers := []chan *httptest.ResponseRecorder{make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)}
				order := []int{0, 1}
				if rightFirst {
					order = []int{1, 0}
				}
				for _, index := range order {
					go func(index int) {
						actor := "alice"
						if index == 1 {
							actor = "bob"
						}
						answers[index] <- dispatchRequest(t, handlers[index], http.MethodPost, "/api/v1/artifacts/"+ids[index]+"/edits", map[string]any{
							"ops": []map[string]string{{"op": "delete", "block": blocks[index]}},
						}, actor)
					}(index)
					if answer, early := storetest.WaitForQueuedBehind(t, barrier, pids[index], answers[index]); early {
						t.Fatalf("writer %d did not reach its held reference: %d %s", index, answer.Code, answer.Body.String())
					}
				}
				var filled chan error
				if mode == "switched_after_begin" {
					w.exec(`delete from server_processes where instance = '00000000-0000-4000-8000-000000000084'`)
					w.age()
					switched := make(chan struct{})
					fill := w.fill(7)
					fill.Step = func(_ context.Context, step store.RuleProjectFillStep, _ string) error {
						if step == store.RuleProjectFillSwitched {
							close(switched)
						}
						return nil
					}
					filled = make(chan error, 1)
					go func() { _, err := fill.Run(t.Context(), database); filled <- err }()
					testwait.Receive(t, "writing to turn on after both writers began", switched)
				}
				copiedProjectCommit(t, barrier)
				for index, channel := range answers {
					answer := testwait.Receive(t, "a crossing version request", channel)
					if answer.Code != http.StatusOK {
						t.Fatalf("writer %d: %d %s", index, answer.Code, answer.Body.String())
					}
				}
				if arrival != nil {
					if err := arrival.Rollback(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				victims := strings.Count(recorders[0].since(0), "SQLSTATE 40P01") + strings.Count(recorders[1].since(0), "SQLSTATE 40P01")
				if victims != 1 {
					t.Fatalf("crossing writers had %d victims, want one: %s / %s", victims, recorders[0].since(0), recorders[1].since(0))
				}
				if filled != nil {
					if err := testwait.Receive(t, "the full pass after its old writers end", filled); err != nil {
						t.Fatal(err)
					}
				}
				if count := w.number(`select count(*) from refs where to_kind = 'block' and to_id = any($1) and to_rule_project is not null`, []string{refsByID[0] + "#" + blocks[0], refsByID[1] + "#" + blocks[1]}); count != 0 {
					t.Fatalf("%d links retained the deleted blocks' projects", count)
				}
			})
		}
	}
}

func testCopiedProjectCrossingTicks(t *testing.T, rightFirst bool) {
	upsert := copiedBlockUpsert(t)
	_, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	w := seedCopiedBlockWriter(t, database, upsert)
	second := "00000000-0000-4000-8000-000000000086"
	w.issue("ACME-2", "ACME", 2)
	w.exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values ($1::uuid, 'ACME-2', 'ACME', 'notes', 'Notes', 'doc', '{}')`, second)
	w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ('block', 'ACME-2/notes#b', 'block', 'project', 'live', '{}', '2026-01-01', '{}', 0, 'ACME')`)
	args := copiedBlockArguments()
	args[0] = second
	w.exec(upsert, args...)
	ids := []string{copiedWriterDocument, second}
	for index, id := range ids {
		w.exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, 1, '', '[]')`, id)
		w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'block', $2)`, id, fmt.Sprintf("ACME-%d/notes#b", 2-index))
	}
	w.exec(`create function hold_crossing_tick() returns trigger language plpgsql as $$ begin
		if new.version is not null then
			update refs set source_seq = source_seq where from_kind = 'artifact' and from_id = new.artifact_id::text;
			perform pg_advisory_xact_lock(7302, hashtext(new.artifact_id::text));
		end if; return new; end $$`)
	w.exec(`create trigger zz_hold_crossing_tick before update on document_block_versions for each row execute function hold_crossing_tick()`)
	barrier := copiedProjectTx(t, database)
	defer barrier.Rollback(context.Background())
	for _, id := range ids {
		copiedProjectExec(t, barrier, `select pg_advisory_xact_lock(7302, hashtext($1))`, id)
	}
	sort.Strings(ids)
	answers := []chan error{make(chan error, 1), make(chan error, 1)}
	recorders := []*refusedStatements{{}, {}}
	services, pids := make([]*docs.Service, 2), make([]uint32, 2)
	for index := range services {
		traced := &store.Store{Pool: storetest.Traced(t, database.Pool, recorders[index], nil)}
		callDeps := deps
		callDeps.System = traced
		one, pid := oneConnectionStore(t, callDeps)
		pids[index] = pid
		services[index] = docs.New(docs.Deps{Store: one, Events: deps.Events, Origins: testOrigins, Settle: pastTheRun})
		service := services[index]
		testcleanup.Add(t, func() {
			if err := service.Shutdown(context.Background()); err != nil {
				t.Errorf("shutdown tick service: %v", err)
			}
		})
	}
	order := []int{0, 1}
	if rightFirst {
		order = []int{1, 0}
	}
	for _, index := range order {
		go func(index int) {
			cursor := docs.BlockIndexCursors{}
			if index == 1 {
				cursor.Documents = ids[0]
			}
			_, err := services[index].ReconcileBlockIndex(t.Context(), cursor, nil)
			answers[index] <- err
		}(index)
		if err, early := storetest.WaitForQueuedBehind(t, barrier, pids[index], answers[index]); early {
			t.Fatalf("tick %d never reached its document's barrier: %v", index, err)
		}
	}
	copiedProjectCommit(t, barrier)
	for _, answer := range answers {
		if err := testwait.Receive(t, "a crossing index tick", answer); err != nil {
			t.Fatal(err)
		}
	}
	victims := strings.Count(recorders[0].since(0), "SQLSTATE 40P01") + strings.Count(recorders[1].since(0), "SQLSTATE 40P01")
	if victims != 1 {
		t.Fatalf("crossing ticks had %d victims: %s / %s", victims, recorders[0].since(0), recorders[1].since(0))
	}
	if count := w.number(`select count(*) from document_blocks where artifact_id = any($1::uuid[])`, ids); count != 0 {
		t.Fatalf("%d old blocks survived the empty versions", count)
	}
}
