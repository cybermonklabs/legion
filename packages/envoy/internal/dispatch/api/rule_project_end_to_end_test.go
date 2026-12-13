//go:build !race

package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type ruleProjectReader struct {
	name   string
	caller tourCaller
}

func ruleProjectReaders(t *testing.T, world *driveWorld) []ruleProjectReader {
	t.Helper()
	readers := []ruleProjectReader{
		{"owner", tourPerson(rlsOwner)}, {"full_member_on_no_list", tourPerson(rlsMember)},
		{"limited_member_by_group", tourPerson(rlsGrouped)}, {"limited_member_listed", tourPerson(rlsListed)},
		{"limited_member_unlisted", tourPerson(rlsUnlisted)},
		{"personal_token", tourBearer(world.personalWriter)}, {"shared_token_without_a_party", tourBearer("agent-token")},
	}
	for _, token := range []struct {
		name     string
		projects []string
	}{{"broker_listing_private_project", []string{driveProject}}, {"broker_listing_no_project", nil}} {
		answer := personScopedTokenAnswer(world.caller.jkt)
		answer.Person, answer.Projects = rlsMember, token.projects
		world.rig.broker.Says(token.name, answer)
		readers = append(readers, ruleProjectReader{token.name, tourCaller{Token: token.name, Broker: world.caller}})
	}
	return readers
}

func ruleProjectGet(t *testing.T, world *driveWorld, reader ruleProjectReader, target string) *httptest.ResponseRecorder {
	t.Helper()
	tour := &routeTour{handler: world.rig.handler}
	request := tour.request(t, apiRoute{Method: http.MethodGet, Pattern: target}, tourRequest{As: reader.caller}, "")
	request.Header.Set(displayTreesHeader, "1")
	answer := tour.serve(request)
	if err := world.waitReadWork(t.Context()); err != nil {
		t.Fatal(err)
	}
	return answer
}

func testRuleProjectEndToEndAnswers(t *testing.T) {
	t.Run("conditional_source_lifetime", testCopiedSourceLifetime)
	t.Run("conditional_source_policy_controls", testCopiedSourceControls)
	t.Run("conditional_source_empty_and_malformed", testCopiedSourceFallbacks)
	baseline := sync.OnceValue(func() *ruleProjectBaseline { return readRuleProjectBaseline(t) })
	routeCorpus := sync.OnceValue(func() *ruleProjectCorpus { return newRuleProjectCorpus(t) })
	for _, visibility := range []string{"every_project_public", "one_project_private"} {
		t.Run(visibility, func(t *testing.T) {
			readOrigin := sync.OnceValue(func() *ruleProjectSnapshot {
				corpus := routeCorpus()
				database := corpus.database(t)
				func() {
					drain := testcleanup.Scope(t)
					defer drain()
					lifetime, cancel := context.WithCancel(t.Context())
					defer cancel()
					corpus.configure(t, corpus.seed)
					world := corpus.world(t, database, lifetime)
					if visibility == "one_project_private" {
						makeRLSPrivate(t, database, world.rig.deps.Events, driveProject)
					}
					if err := world.waitReadWork(t.Context()); err != nil {
						t.Fatal(err)
					}
				}()
				return ruleProjectCapture(t, database, database, t.TempDir())
			})
			for _, name := range []string{"owner", "full_member_on_no_list", "limited_member_by_group", "limited_member_listed", "limited_member_unlisted", "personal_token", "shared_token_without_a_party", "broker_listing_private_project", "broker_listing_no_project"} {
				t.Run(name, func(t *testing.T) {
					base, corpus := baseline(), routeCorpus()
					worlds := map[string]*driveWorld{}
					readers := map[string]ruleProjectReader{}
					openPhase := func(t *testing.T, phase string) {
						origin := readOrigin()
						database := corpus.database(t)
						if err := origin.restore(t.Context(), database); err != nil {
							t.Fatal(err)
						}
						world := corpus.world(t, database, t.Context())
						ruleProjectPreparePhase(t, base, world.raw, phase)
						for _, reader := range ruleProjectReaders(t, world) {
							if reader.name == name {
								readers[phase] = reader
							}
						}
						worlds[phase] = world
					}
					for _, phase := range []string{"base", "half_filled", "filled", "reading_off"} {
						openPhase(t, phase)
					}
					var schemaTuples int
					if err := worlds["filled"].raw.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples
						where from_kind in ('supertag','attribute') or to_kind in ('supertag','attribute')`).Scan(&schemaTuples); err != nil {
						t.Fatal(err)
					}
					if schemaTuples == 0 {
						t.Fatal("the route corpus contains no settings-only schema tuple")
					}
					drives := maps.Clone(readRowDrives)
					maps.Copy(drives, getWriteDrives)
					var routes []string
					for _, route := range worlds["filled"].rig.served.routes() {
						if route.Method != http.MethodGet {
							continue
						}
						key := route.Method + " " + route.Pattern
						if _, exists := drives[key]; !exists {
							t.Fatalf("%s has no production route drive", key)
						}
						routes = append(routes, key)
					}
					t.Run("every_get_route_answers_byte_for_byte", func(t *testing.T) {
						for _, route := range sendOrder(t, routes, drives) {
							drive := drives[route]
							target := worlds["base"].fill(t, drive.target)
							want := ruleProjectGet(t, worlds["base"], readers["base"], target)
							if want.Code >= 500 && want.Code != drive.status {
								t.Fatalf("%s's base failed: %d %s", route, want.Code, want.Body.String())
							}
							for _, phase := range []string{"half_filled", "filled"} {
								got := ruleProjectGet(t, worlds[phase], readers[phase], target)
								if difference := allPublicDifference(got, want, append(slices.Clone(drive.volatile), allPublicVolatile[route]...)); difference != "" {
									t.Errorf("%s, %s: %s", route, phase, difference)
								}
								if leaked := ruleProjectAnswerCopy(got.Body.Bytes(), base.copies(t, worlds[phase].raw)); leaked != "" {
									t.Errorf("%s, %s exposes %s", route, phase, leaked)
								}
							}
						}
					})
					t.Run("reading_off_uses_the_changed_sources", func(t *testing.T) {
						// GETs can persist read-through state; both changed-source worlds need
						// the same request history, not the base already driven above.
						openPhase(t, "base")
						ruleProjectStaleSources(t, worlds["base"].raw)
						ruleProjectStaleSources(t, worlds["reading_off"].raw)
						for _, route := range sendOrder(t, routes, drives) {
							drive := drives[route]
							target := worlds["base"].fill(t, drive.target)
							want := ruleProjectGet(t, worlds["base"], readers["base"], target)
							got := ruleProjectGet(t, worlds["reading_off"], readers["reading_off"], target)
							if difference := allPublicDifference(got, want, append(slices.Clone(drive.volatile), allPublicVolatile[route]...)); difference != "" {
								t.Errorf("%s: %s", route, difference)
							}
						}
					})
				})
			}
		})
	}
	t.Run("no_answer_carries_a_copy", func(t *testing.T) {
		base, corpus := baseline(), routeCorpus()
		world := corpus.open(t)
		copies := base.copies(t, world.raw)
		for name, drive := range readRowDrives {
			answer := ruleProjectGet(t, world, ruleProjectReader{"owner", tourPerson(rlsOwner)}, world.fill(t, drive.target))
			if leaked := ruleProjectAnswerCopy(answer.Body.Bytes(), copies); leaked != "" {
				t.Errorf("%s exposes %s", name, leaked)
			}
		}
		if leaked := ruleProjectAnswerCopy([]byte(`{"nested":[{"from_source_rule_project":"PRIVATE"}]}`), map[string][]string{"refs": {"from_source_rule_project"}}); leaked == "" {
			t.Fatal("the response check accepted a nested copied column")
		}
	})
	t.Run("each_write_answers_alike", func(t *testing.T) { ruleProjectCompareWrites(t, baseline()) })
	t.Run("controls_catch_broken_policy_resolver_and_queue_guards", func(t *testing.T) {
		ruleProjectEndToEndControls(t, baseline(), routeCorpus())
	})
}

func ruleProjectAnswerCopy(body []byte, copies map[string][]string) string {
	var answer any
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	names := map[string]bool{}
	for _, columns := range copies {
		for _, column := range columns {
			names[column] = true
		}
	}
	var walk func(any, string) string
	walk = func(value any, path string) string {
		switch value := value.(type) {
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(value)) {
				if names[key] {
					return path + "." + key
				}
				if found := walk(value[key], path+"."+key); found != "" {
					return found
				}
			}
		case []any:
			for index, child := range value {
				if found := walk(child, fmt.Sprintf("%s[%d]", path, index)); found != "" {
					return found
				}
			}
		}
		return ""
	}
	return walk(answer, "answer")
}

func ruleProjectCompareWrites(t *testing.T, base *ruleProjectBaseline) {
	writes := sessionActorWrites()
	maps.Copy(writes, callerOnlyWrites())
	for _, private := range []bool{false, true} {
		for _, readerName := range []string{"owner", "full_member_on_no_list", "limited_member_by_group", "limited_member_listed", "limited_member_unlisted", "personal_token", "shared_token_without_a_party", "broker_listing_private_project", "broker_listing_no_project"} {
			t.Run(fmt.Sprintf("private=%t/%s", private, readerName), func(owner *testing.T) {
				fixture := newRuleProjectWriteFixture(owner, private)
				caller := fixture.reader(owner, readerName)
				owner.Run("the_four_clones", func(run *testing.T) {
					phases := []string{"base", "half_filled", "filled", "reading_off"}
					history, err := store.Open(run.Context(), fixture.database.Pool.Config().ConnString())
					if err != nil {
						run.Fatal(err)
					}
					testcleanup.Add(run, history.Pool.Close)
					databases := []*store.Store{storetest.Open(run), storetest.Open(run), history, storetest.Open(run)}
					var keys int32
					for number, name := range slices.Sorted(maps.Keys(writes)) {
						run.Run(name, func(t *testing.T) {
							write := writes[name]
							stand := fmt.Sprintf("ses_copied_project_%d", number)
							who := stand
							var request actorRequest
							var sent tourRequest
							func() {
								drain := testcleanup.Scope(t)
								defer drain()
								lifetime, cancel := context.WithCancel(t.Context())
								defer cancel()
								tour := fixture.open(t, history, lifetime)
								tour.keys.Store(keys)
								sweep := &actorSweep{routeTour: tour, refused: &refusedStatements{}, project: "COMPARE", owner: rlsGrouped,
									caller: writeCaller{name: "owner", login: rlsOwner}, stand: who}
								if write.setupForCaller != nil {
									request = write.setupForCaller(t, sweep, who, caller, readerName != "limited_member_unlisted")
								} else {
									request = write.setup(t, sweep, who)
								}
								keys = tour.keys.Load()
								if request.session != "" {
									who = request.session
								}
								route, exists := sweep.routes[name]
								if !exists {
									t.Fatalf("write drive names unmounted route %s", name)
								}
								sent = tourRequest{Path: request.path, Query: request.query, Header: request.header, Body: request.withoutActor(t), As: caller}
								if caller.Login == "" && slices.ContainsFunc(routeRequestTypes(route), takesSessionActor) {
									sent.Body = request.sent(t, who)
								}
								awaitQuietDatabase(t, history, false)
							}()
							// Keep prior compared writes, but share setup's durable stamps and supplied times.
							origin := ruleProjectCapture(t, history, history, t.TempDir())
							seed := base.rows(t, history.Pool)
							listener := fixture.tour.listener
							listener.mu.Lock()
							interests := make(map[string][]string, len(listener.interests))
							for session, topics := range listener.interests {
								interests[session] = slices.Clone(topics)
							}
							listener.mu.Unlock()
							var wireRequest *http.Request
							var wireBody []byte
							var wireHeaders []byte
							orders := []string{""}
							if name == ruleProjectApprovalWriterRoute {
								orders = []string{"event", "route"}
							}
							for _, writerOrder := range orders {
								var want *httptest.ResponseRecorder
								var wantRows map[string][]json.RawMessage
								var wantSnapshotRows map[string][]json.RawMessage
								for index, database := range databases {
									if err := origin.restore(t.Context(), database); err != nil {
										t.Fatal(err)
									}
									ruleProjectPreparePhase(t, base, database, phases[index])
									ruleProjectStaleSources(t, database)
								}
								for index, database := range databases {
									func() {
										// Restored rows must not meet caches from a different request history.
										drain := testcleanup.Scope(t)
										defer drain()
										lifetime, cancel := context.WithCancel(t.Context())
										defer cancel()
										// Database restoration does not restore an earlier phase's unsubscribe.
										listener.mu.Lock()
										listener.interests = make(map[string][]string, len(interests))
										for session, topics := range interests {
											listener.interests[session] = slices.Clone(topics)
										}
										listener.mu.Unlock()
										worldFixture := *fixture
										var treeWriters *ruleProjectTreeWriters
										if writerOrder != "" {
											treeWriters = newRuleProjectTreeWriters(writerOrder)
											worldFixture.options.tracer = treeWriters
											defer treeWriters.stop.Do(func() { close(treeWriters.abort) })
										}
										tour := worldFixture.open(t, database, lifetime)
										sweep := &actorSweep{routeTour: tour, refused: &refusedStatements{}, project: "COMPARE", owner: rlsGrouped,
											caller: writeCaller{login: caller.Login}, stand: stand}
										route, exists := sweep.routes[name]
										if !exists {
											t.Fatalf("write drive names unmounted route %s", name)
										}
										if wireRequest == nil {
											wireRequest = tour.request(t, route, sent, "")
											var err error
											wireBody, err = io.ReadAll(wireRequest.Body)
											wireRequest.Body.Close()
											if err != nil {
												t.Fatal(err)
											}
											wireHeaders, err = json.Marshal(wireRequest.Header)
											if err != nil {
												t.Fatal(err)
											}
										}
										sending := wireRequest.Clone(t.Context())
										sending.Body = io.NopCloser(bytes.NewReader(wireBody))
										var before map[string][]json.RawMessage
										if phases[index] == "filled" {
											before = base.rows(t, database.Pool)
										}
										if treeWriters != nil {
											if err := treeWriters.arm(seed, wireBody, sending); err != nil {
												t.Fatalf("%s native tree schedule: %v", phases[index], err)
											}
										}
										var snapshotBefore *ruleProjectSnapshotCapture
										// The stopped server and absent stored hook close this request's queue
										// lifecycle to its own singleflight refresh, not a periodic refresh loop.
										if name == ruleProjectSnapshotRoute && write.stored == nil {
											var err error
											snapshotBefore, err = captureRuleProjectSnapshots(t.Context(), database, origin, name, sending)
											if err != nil {
												t.Fatalf("%s search-term snapshot capture: %v", phases[index], err)
											}
										}
										response := sweep.serve(sending)
										if treeWriters != nil {
											treeWriters.finish(t, response)
										}
										awaitQuietDatabase(t, database, false)
										if response.Code >= 500 {
											t.Fatalf("%s route failed before comparison: %d %s", phases[index], response.Code, response.Body.String())
										}
										if response.Code >= 200 && response.Code < 300 && write.stored != nil {
											write.stored(t, sweep, sweepSent{request: request, session: who, response: response})
											awaitQuietDatabase(t, database, false)
										}
										generated := &ruleProjectGenerated{}
										generated.prime(seed)
										generated.prime(map[string][]json.RawMessage{"request": {wireBody, wireHeaders, json.RawMessage(wireRequest.URL.RequestURI())}})
										after := base.rows(t, database.Pool)
										if treeWriters != nil {
											treeWriters.checkRows(t, after)
										}
										if err := generated.prepareWrites(t.Context(), database, seed, after, response.Body.Bytes()); err != nil {
											t.Fatalf("%s generated write proof: %v", phases[index], err)
										}
										if snapshotBefore != nil {
											sequence, err := snapshotBefore.sequenceAfter(t.Context(), database)
											if err != nil {
												t.Fatalf("%s search-term queue sequence: %v", phases[index], err)
											}
											if err := generated.snapshotWrites(t.Context(), database, seed, after, snapshotBefore, sequence); err != nil {
												t.Fatalf("%s generated snapshot proof: %v", phases[index], err)
											}
											t.Logf("search-term snapshot proof phase=%s restored_counter=%+v final_counter=%+v substituted_rows=%d",
												phases[index], snapshotBefore.RestoredSequence, sequence, len(generated.writes["search_term_totals"]))
										}
										canonicalResponse, err := generated.writeResponse(response.Body.Bytes())
										if err != nil {
											t.Fatalf("%s generated response proof: %v", phases[index], err)
										}
										response.Body = bytes.NewBuffer(canonicalResponse)
										rows := base.normalizeRowsWith(generated, seed, after)
										var snapshotRows map[string][]json.RawMessage
										if snapshotBefore != nil {
											snapshotRows = base.normalizeRowsWith(generated, seed, snapshotBefore.rows())
										}
										if phases[index] == "filled" {
											var changed []string
											for table, values := range after {
												if !reflect.DeepEqual(before[table], values) {
													changed = append(changed, table)
												}
											}
											ruleProjectAssertCopiedWrites(t, database, changed)
										}
										if index == 0 {
											want, wantRows, wantSnapshotRows = response, rows, snapshotRows
											return
										}
										if difference := allPublicDifference(response, want, nil); difference != "" {
											t.Errorf("%s %s_writer_first: %s", phases[index], writerOrder, difference)
										}
										ruleProjectSameBaseRows(t, phases[index]+" "+name, wantRows, rows)
										if snapshotBefore != nil {
											ruleProjectSameBaseRows(t, phases[index]+" "+name+" search-term pre-state", wantSnapshotRows, snapshotRows)
										}
									}()
								}
							}
						})
					}
				})
			})
		}
	}
}

func init() {
	for name := range readRowDrives {
		copiedProjectWriteDrives[name] = func(t *testing.T) { testRuleProjectEndToEndAnswers(t) }
	}
	for name := range getWriteDrives {
		copiedProjectWriteDrives[name] = func(t *testing.T) { testRuleProjectEndToEndAnswers(t) }
	}
	writes := sessionActorWrites()
	maps.Copy(writes, callerOnlyWrites())
	for name := range writes {
		copiedProjectWriteDrives[name] = func(t *testing.T) { ruleProjectCompareWrites(t, readRuleProjectBaseline(t)) }
	}
	for _, route := range (&server{}).routes() {
		if strings.Contains(route.Pattern, "/_test/") {
			copiedProjectNoWriteReasons[route.Method+" "+route.Pattern] = "test hook: no deployment mounts this route"
		}
	}
}

func ruleProjectEndToEndControls(t *testing.T, base *ruleProjectBaseline, corpus *ruleProjectCorpus) {
	t.Run("dispatch_ref_to_visible_arm_changed", func(t *testing.T) {
		wantWorld, gotWorld := corpus.open(t), corpus.open(t)
		makeRLSPrivate(t, wantWorld.raw, wantWorld.rig.deps.Events, driveProject)
		makeRLSPrivate(t, gotWorld.raw, gotWorld.rig.deps.Events, driveProject)
		ruleProjectPreparePhase(t, base, wantWorld.raw, "base")
		ruleProjectPreparePhase(t, base, gotWorld.raw, "filled")
		var definition string
		if err := gotWorld.raw.Pool.QueryRow(t.Context(), `select pg_get_functiondef(p.oid) from pg_proc p where p.pronamespace='public'::regnamespace and p.proname='dispatch_ref_to_visible'`).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		broken := strings.Replace(definition, "when 'block' then", "when 'block' then false and", 1)
		if broken == definition {
			t.Fatal("dispatch_ref_to_visible holds no block arm for control")
		}
		ruleProjectComparisonExec(t, gotWorld.raw.Pool, broken)
		base.empty(t, gotWorld.raw)
		reader := ruleProjectReader{"owner", tourPerson(rlsOwner)}
		caught := false
		for _, route := range []string{"GET /api/v1/artifacts/{id}/references", "GET /api/v1/issues/{key}/references"} {
			drive := readRowDrives[route]
			target := wantWorld.fill(t, drive.target)
			want := ruleProjectGet(t, wantWorld, reader, target)
			got := ruleProjectGet(t, gotWorld, reader, target)
			if allPublicDifference(got, want, drive.volatile) != "" {
				caught = true
			}
		}
		if !caught {
			t.Fatal("breaking dispatch_ref_to_visible's block arm did not change the compared references answers")
		}
	})
	t.Run("project_scope_resolver_copy_only_fails_when_unfilled", func(t *testing.T) {
		world := corpus.open(t)
		base.empty(t, world.raw)
		ruleProjectComparisonArrival(t, world.raw)
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/comments/"+world.values["comment"], nil)
		req.SetPathValue("id", world.values["comment"])
		project, _, err := world.rig.served.projectOfComment(t.Context(), world.raw.Pool, req)
		if err != nil || project != driveProject {
			t.Fatalf("real projectOfComment on unfilled comment = %q (%v), want %q", project, err, driveProject)
		}
		var copyOnly *string
		if err := world.raw.Pool.QueryRow(t.Context(), `select rule_project from comments where id=$1::uuid`, world.values["comment"]).Scan(&copyOnly); err != nil {
			t.Fatal(err)
		}
		if copyOnly != nil && *copyOnly != "" {
			t.Fatalf("control expected empty copy on unfilled comment, got %q", *copyOnly)
		}
	})
	t.Run("document_search_items_queue_skips_base_write", func(t *testing.T) {
		wantWorld, gotWorld := corpus.open(t), corpus.open(t)
		ruleProjectPreparePhase(t, base, wantWorld.raw, "base")
		ruleProjectPreparePhase(t, base, gotWorld.raw, "filled")
		ruleProjectComparisonExec(t, gotWorld.raw.Pool, `create or replace function public.document_search_items_queue() returns trigger language plpgsql as $$begin return null;end$$`)
		const write = `update document_search set number=number+1 where artifact_id=(select artifact_id from document_search order by artifact_id limit 1)`
		ruleProjectComparisonExec(t, wantWorld.raw.Pool, write)
		ruleProjectComparisonExec(t, gotWorld.raw.Pool, write)
		if reflect.DeepEqual(base.rows(t, wantWorld.raw.Pool)["search_items_queue"], base.rows(t, gotWorld.raw.Pool)["search_items_queue"]) {
			t.Fatal("suppressing document_search_items_queue on a base write did not fail the queue comparison")
		}
	})
}

const ruleProjectApprovalWriterRoute = "POST /api/v1/artifacts/{id}/approval-requests"

const ruleProjectTreeInsert = `insert into text_trees (sum, mode, version, tree)
 select stored.sum, stored.mode, $1, stored.tree
 from unnest($2::bytea[], $3::smallint[], $4::bytea[]) as stored (sum, mode, tree)
 order by stored.sum, stored.mode on conflict do nothing`

type ruleProjectTreeKey struct {
	sum           [32]byte
	mode, version int
}

type ruleProjectTreeBatch struct {
	writer           string
	inserts, commits int
	rows             int64
}

type ruleProjectTreeBatchContext struct{}

type ruleProjectTreeWriters struct {
	mu                     sync.Mutex
	armed                  bool
	winner, question       string
	texts                  map[ruleProjectTreeKey]string
	questionKey            ruleProjectTreeKey
	seedKeys               map[ruleProjectTreeKey]bool
	seedRows               int
	early                  []*pgx.QueuedQuery
	started                map[string]int
	completed              map[string]ruleProjectTreeBatch
	errors                 []string
	loserReady, winnerDone chan struct{}
	done, abort            chan struct{}
	stop                   sync.Once
}

func newRuleProjectTreeWriters(winner string) *ruleProjectTreeWriters {
	return &ruleProjectTreeWriters{winner: winner, started: map[string]int{}, completed: map[string]ruleProjectTreeBatch{},
		loserReady: make(chan struct{}), winnerDone: make(chan struct{}), done: make(chan struct{}, 2), abort: make(chan struct{})}
}

func (writers *ruleProjectTreeWriters) fail(message string) {
	writers.errors = append(writers.errors, message)
	writers.stop.Do(func() { close(writers.abort) })
}

func (writers *ruleProjectTreeWriters) arm(seed map[string][]json.RawMessage, body []byte, sending *http.Request) error {
	writers.mu.Lock()
	defer writers.mu.Unlock()
	var input struct {
		Summary             string `json:"summary"`
		IncludeVerification bool   `json:"include_verification"`
	}
	if len(body) != 0 {
		if err := json.Unmarshal(body, &input); err != nil {
			return err
		}
	}
	id := strings.TrimSuffix(strings.TrimPrefix(sending.URL.Path, "/api/v1/artifacts/"), "/approval-requests")
	var artifact struct {
		ID, Name string
		IssueKey *string `json:"issue_key"`
	}
	for _, raw := range seed["artifacts"] {
		var candidate struct {
			ID, Name string
			IssueKey *string `json:"issue_key"`
		}
		if err := json.Unmarshal(raw, &candidate); err != nil {
			return err
		}
		if candidate.ID == id {
			artifact = candidate
		}
	}
	if artifact.ID == "" {
		return fmt.Errorf("approval writer schedule has no retained target document")
	}
	document := func(id, name string) model.AskApprovalDocument {
		latest := 0
		for _, raw := range seed["artifact_versions"] {
			var version struct {
				Artifact string `json:"artifact_id"`
				Number   int
			}
			if err := json.Unmarshal(raw, &version); err != nil {
				panic(err)
			}
			if version.Artifact == id {
				latest = max(latest, version.Number)
			}
		}
		return model.AskApprovalDocument{ArtifactID: id, Name: name, Version: latest, RequestedVersion: latest}
	}
	documents := []model.AskApprovalDocument{document(artifact.ID, artifact.Name)}
	if input.IncludeVerification {
		for _, raw := range seed["artifacts"] {
			var candidate struct {
				ID, Name string
				IssueKey *string `json:"issue_key"`
				Role     *string
			}
			if err := json.Unmarshal(raw, &candidate); err != nil {
				return err
			}
			if reflect.DeepEqual(candidate.IssueKey, artifact.IssueKey) && candidate.Role != nil && *candidate.Role == "verification" {
				documents = append(documents, document(candidate.ID, candidate.Name))
			}
		}
		if len(documents) != 2 {
			return fmt.Errorf("approval writer schedule has no unique verification document")
		}
	}
	writers.question = docs.ApprovalQuestion(documents, input.Summary)
	writers.texts = map[ruleProjectTreeKey]string{}
	for _, text := range texttrees.AskWrittenTexts(nil, writers.question, approvalAskOptions) {
		key := ruleProjectTreeKey{sum: pmdoc.TextSum(text), mode: int(pmdoc.DisplayLatest), version: pmdoc.DisplayTreeVersionNow()}
		writers.texts[key] = text
	}
	writers.questionKey = ruleProjectTreeKey{sum: pmdoc.TextSum(writers.question), mode: int(pmdoc.DisplayLatest), version: pmdoc.DisplayTreeVersionNow()}
	writers.seedRows = len(seed["text_trees"])
	writers.seedKeys = map[ruleProjectTreeKey]bool{}
	for _, raw := range seed["text_trees"] {
		key, err := ruleProjectStoredTreeKey(raw)
		if err != nil {
			return err
		}
		writers.seedKeys[key] = true
	}
	for _, query := range writers.early {
		if writer, err := writers.identify(query); err != nil || writer != "" {
			return fmt.Errorf("an overlapping tree writer preceded the request boundary: %s, %v", writer, err)
		}
	}
	writers.early = nil
	writers.armed = true
	return nil
}

func ruleProjectStoredTreeKey(raw json.RawMessage) (ruleProjectTreeKey, error) {
	var key ruleProjectTreeKey
	var row struct{ Mode, Version int }
	if err := json.Unmarshal(raw, &row); err != nil {
		return key, err
	}
	sum, err := ruleProjectBytea(ruleProjectFields(raw)["sum"])
	if err != nil || len(sum) != len(key.sum) {
		return key, fmt.Errorf("stored tree has an invalid sum: %v", err)
	}
	copy(key.sum[:], sum)
	key.mode, key.version = row.Mode, row.Version
	return key, nil
}

func (writers *ruleProjectTreeWriters) identify(query *pgx.QueuedQuery) (string, error) {
	if !strings.Contains(strings.ToLower(query.SQL), "insert into text_trees") {
		return "", nil
	}
	if strings.Join(strings.Fields(query.SQL), " ") != strings.Join(strings.Fields(ruleProjectTreeInsert), " ") || len(query.Arguments) != 4 {
		return "", fmt.Errorf("tree insert does not have the native complete argument contract")
	}
	version, versionOK := query.Arguments[0].(int)
	sums, sumsOK := query.Arguments[1].([][]byte)
	modes, modesOK := query.Arguments[2].([]int16)
	trees, treesOK := query.Arguments[3].([][]byte)
	if !versionOK || !sumsOK || !modesOK || !treesOK || len(sums) != len(modes) || len(sums) != len(trees) {
		return "", fmt.Errorf("tree insert has incomplete or incorrectly typed arguments")
	}
	overlap := false
	for _, sum := range sums {
		for key := range writers.texts {
			if bytes.Equal(sum, key.sum[:]) {
				overlap = true
			}
		}
	}
	if !overlap {
		return "", nil
	}
	seen := map[ruleProjectTreeKey]bool{}
	for index, sum := range sums {
		var hash [32]byte
		if len(sum) != len(hash) {
			return "", fmt.Errorf("overlapping tree writer has an invalid sum")
		}
		copy(hash[:], sum)
		key := ruleProjectTreeKey{sum: hash, mode: int(modes[index]), version: version}
		text, expected := writers.texts[key]
		if !expected || seen[key] {
			return "", fmt.Errorf("overlapping tree writer has an extra, repeated or wrong-mode/version key")
		}
		if _, err := ruleProjectCacheTree(sum, trees[index], text, key.mode, key.version); err != nil {
			return "", err
		}
		seen[key] = true
	}
	switch {
	case len(seen) == 1 && seen[writers.questionKey]:
		return "route", nil
	case len(seen) == len(writers.texts) && seen[writers.questionKey]:
		return "event", nil
	default:
		return "", fmt.Errorf("overlapping tree writer is neither the complete event nor the route writer")
	}
}

func (writers *ruleProjectTreeWriters) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	writers.mu.Lock()
	defer writers.mu.Unlock()
	query := &pgx.QueuedQuery{SQL: data.SQL, Arguments: data.Args}
	if !writers.armed {
		if strings.Contains(strings.ToLower(data.SQL), "insert into text_trees") {
			writers.early = append(writers.early, query)
		}
	} else if writer, err := writers.identify(query); err != nil || writer != "" {
		writers.fail(fmt.Sprintf("tree writer bypassed the request pipeline: %s, %v", writer, err))
	}
	return ctx
}

func (*ruleProjectTreeWriters) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (writers *ruleProjectTreeWriters) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	queued, pipelined := store.RequestPipeline(data.Batch)
	writers.mu.Lock()
	writer := ""
	for _, query := range queued {
		if !writers.armed {
			if strings.Contains(strings.ToLower(query.SQL), "insert into text_trees") {
				writers.early = append(writers.early, query)
			}
			continue
		}
		found, err := writers.identify(query)
		if err != nil {
			writers.fail(err.Error())
		}
		if found != "" {
			if writer != "" || !pipelined || len(queued) != 1 {
				writers.fail("an overlapping tree writer is not one native request-pipeline insert")
			}
			writer = found
		}
	}
	if writer == "" {
		writers.mu.Unlock()
		return ctx
	}
	writers.started[writer]++
	if writers.started[writer] != 1 {
		writers.fail("an unaccounted native writer overlaps the target request")
	}
	if writer != writers.winner && writers.started[writer] == 1 {
		close(writers.loserReady)
	}
	writers.mu.Unlock()
	wait := writers.winnerDone
	if writer == writers.winner {
		wait = writers.loserReady
	}
	select {
	case <-wait:
	case <-writers.abort:
	case <-ctx.Done():
		writers.mu.Lock()
		writers.fail("native tree writers did not reach the controlled batch boundary")
		writers.mu.Unlock()
	}
	return context.WithValue(ctx, ruleProjectTreeBatchContext{}, &ruleProjectTreeBatch{writer: writer})
}

func (writers *ruleProjectTreeWriters) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, scheduled := ctx.Value(ruleProjectTreeBatchContext{}).(*ruleProjectTreeBatch)
	if !scheduled {
		return
	}
	if strings.Join(strings.Fields(data.SQL), " ") == strings.Join(strings.Fields(ruleProjectTreeInsert), " ") {
		batch.inserts++
		batch.rows = data.CommandTag.RowsAffected()
	}
	if data.SQL == "commit" && data.Err == nil && data.CommandTag.String() == "COMMIT" {
		batch.commits++
	}
}

func (writers *ruleProjectTreeWriters) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	batch, scheduled := ctx.Value(ruleProjectTreeBatchContext{}).(*ruleProjectTreeBatch)
	if !scheduled {
		return
	}
	writers.mu.Lock()
	defer writers.mu.Unlock()
	if data.Err != nil || batch.inserts != 1 || batch.commits != 1 {
		writers.fail(fmt.Sprintf("%s tree pipeline did not finish its insert and wrapper COMMIT: %+v, %v", batch.writer, batch, data.Err))
	} else if batch.writer == writers.winner && writers.completed[batch.writer].writer == "" {
		close(writers.winnerDone)
	}
	writers.completed[batch.writer] = *batch
	select {
	case writers.done <- struct{}{}:
	default:
		writers.fail("more than two native tree pipelines completed")
	}
}

func (writers *ruleProjectTreeWriters) finish(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code >= 200 && response.Code < 300 {
		ctx, cancel := context.WithTimeout(t.Context(), storeTreesTimeout)
		defer cancel()
		for range 2 {
			select {
			case <-writers.done:
			case <-writers.abort:
				writers.mu.Lock()
				problems := slices.Clone(writers.errors)
				writers.mu.Unlock()
				t.Fatalf("native tree schedule failed: %v", problems)
			case <-ctx.Done():
				writers.stop.Do(func() { close(writers.abort) })
				t.Fatal("both native tree writers did not complete")
			}
		}
	}
	writers.mu.Lock()
	defer writers.mu.Unlock()
	if len(writers.errors) != 0 {
		t.Fatalf("native tree schedule: %v", writers.errors)
	}
	if response.Code < 200 || response.Code >= 300 {
		if len(writers.started) != 0 {
			t.Fatal("a refused approval request started a native target writer")
		}
		return
	}
	var answer struct{ Ask *struct{ Question string } }
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Ask == nil || answer.Ask.Question != writers.question {
		t.Fatalf("the controlled writers do not match the real approval answer: %s (%v)", response.Body.Bytes(), err)
	}
	if writers.seedRows == 0 || len(writers.texts) != 5 {
		t.Fatal("the controlled request has no retained cache history or no complete five-key event")
	}
	for key := range writers.texts {
		if writers.seedKeys[key] {
			t.Fatal("an expected new native tree key was present before the request")
		}
	}
	wantEvent, wantRoute := int64(5), int64(0)
	if writers.winner == "route" {
		wantEvent, wantRoute = 4, 1
	}
	if writers.started["event"] != 1 || writers.started["route"] != 1 ||
		writers.completed["event"].rows != wantEvent || writers.completed["route"].rows != wantRoute {
		t.Fatalf("native outcomes do not prove %s-first: starts=%v completed=%v", writers.winner, writers.started, writers.completed)
	}
	t.Logf("native text-tree schedule=%s_writer_first retained_rows=%d new_keys=5 event_inserted=%d route_inserted=%d wrapper_commits=2",
		writers.winner, writers.seedRows, wantEvent, wantRoute)
}

func (writers *ruleProjectTreeWriters) checkRows(t *testing.T, after map[string][]json.RawMessage) {
	t.Helper()
	writers.mu.Lock()
	defer writers.mu.Unlock()
	if len(writers.errors) != 0 {
		t.Fatalf("an unaccounted writer overlapped the native outcomes: %v", writers.errors)
	}
	times := map[ruleProjectTreeKey]string{}
	for _, raw := range after["text_trees"] {
		key, err := ruleProjectStoredTreeKey(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, target := writers.texts[key]; target {
			var at string
			if err := json.Unmarshal(ruleProjectFields(raw)["created_at"], &at); err != nil || at == "" {
				t.Fatalf("a native tree has no concrete created_at: %s, %v", raw, err)
			}
			times[key] = at
		}
	}
	if len(writers.completed) == 0 {
		return
	}
	if len(times) != len(writers.texts) {
		t.Fatal("the controlled native inserts did not leave every expected tree")
	}
	var optionsTime string
	for key, at := range times {
		if key == writers.questionKey {
			continue
		}
		if optionsTime != "" && optionsTime != at {
			t.Fatal("one native event split its four option timestamps")
		}
		optionsTime = at
	}
	if (times[writers.questionKey] == optionsTime) != (writers.winner == "event") {
		t.Fatal("the stored timestamp partition does not prove the controlled winner")
	}
}

func TestRuleProjectTreeWritersIdentifyCompleteNativeArguments(t *testing.T) {
	t.Parallel()
	const artifact = "00000000-0000-4000-8000-000000000401"
	retained := "A text stored by the retained request history."
	sum := pmdoc.TextSum(retained)
	tree := pmdoc.DisplayTreeToStore(retained, pmdoc.DisplayLatest)
	seed := map[string][]json.RawMessage{
		"artifacts":         {ruleProjectWriteJSON(map[string]any{"id": artifact, "name": "Spec", "issue_key": "P-1"})},
		"artifact_versions": {ruleProjectWriteJSON(map[string]any{"artifact_id": artifact, "number": 2})},
		"text_trees": {ruleProjectWriteJSON(map[string]any{
			"sum": `\x` + hex.EncodeToString(sum[:]), "tree": `\x` + hex.EncodeToString(tree),
			"mode": int(pmdoc.DisplayLatest), "version": pmdoc.DisplayTreeVersionNow(),
		})},
	}
	writers := newRuleProjectTreeWriters("event")
	if err := writers.arm(seed, []byte(`{"summary":"The native request's own summary."}`),
		httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+artifact+"/approval-requests", nil)); err != nil {
		t.Fatal(err)
	}
	query := func(writer string) *pgx.QueuedQuery {
		keys := []ruleProjectTreeKey{writers.questionKey}
		if writer == "event" {
			for key := range writers.texts {
				if key != writers.questionKey {
					keys = append(keys, key)
				}
			}
		}
		var sums, trees [][]byte
		var modes []int16
		for _, key := range keys {
			sums = append(sums, slices.Clone(key.sum[:]))
			modes = append(modes, int16(key.mode))
			trees = append(trees, pmdoc.DisplayTreeToStore(writers.texts[key], pmdoc.DisplayMode(key.mode)))
		}
		return &pgx.QueuedQuery{SQL: ruleProjectTreeInsert, Arguments: []any{pmdoc.DisplayTreeVersionNow(), sums, modes, trees}}
	}
	for _, want := range []string{"route", "event"} {
		if got, err := writers.identify(query(want)); err != nil || got != want {
			t.Fatalf("complete %s arguments identified as %s: %v", want, got, err)
		}
	}
	for _, name := range []string{"partial event", "wrong sum", "wrong tree", "wrong mode", "wrong version", "duplicate key", "wrong argument type", "wrong statement"} {
		t.Run(name, func(t *testing.T) {
			bad := query("event")
			sums, modes, trees := bad.Arguments[1].([][]byte), bad.Arguments[2].([]int16), bad.Arguments[3].([][]byte)
			switch name {
			case "partial event":
				bad.Arguments[1], bad.Arguments[2], bad.Arguments[3] = sums[:4], modes[:4], trees[:4]
			case "wrong sum":
				sums[1][0] ^= 1
			case "wrong tree":
				trees[1] = []byte(`{}`)
			case "wrong mode":
				modes[1] = int16(pmdoc.DisplayBody)
			case "wrong version":
				bad.Arguments[0] = pmdoc.DisplayTreeVersionNow() + 1
			case "duplicate key":
				sums[1], modes[1], trees[1] = sums[0], modes[0], trees[0]
			case "wrong argument type":
				bad.Arguments[2] = []int{0, 0, 0, 0, 0}
			case "wrong statement":
				bad.SQL += " returning sum"
			}
			if _, err := writers.identify(bad); err == nil {
				t.Fatal("incomplete native arguments were accepted as a target writer")
			}
		})
	}
	direct := query("route")
	writers.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: direct.SQL, Args: direct.Arguments})
	if len(writers.errors) == 0 {
		t.Fatal("a direct insert bypassed the request-pipeline boundary")
	}
}

func TestRuleProjectTreeWritersReleaseOnlyAfterCommittedBatch(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"committed", "insert only", "rollback", "failed batch"} {
		t.Run(outcome, func(t *testing.T) {
			writers := newRuleProjectTreeWriters("event")
			batch := &ruleProjectTreeBatch{writer: "event"}
			ctx := context.WithValue(t.Context(), ruleProjectTreeBatchContext{}, batch)
			blocked := func() {
				t.Helper()
				select {
				case <-writers.winnerDone:
					t.Fatal("the losing writer was released before successful batch completion")
				default:
				}
			}
			writers.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{
				SQL: ruleProjectTreeInsert, CommandTag: pgconn.NewCommandTag("INSERT 0 5"),
			})
			blocked()
			if outcome != "insert only" {
				tag := "COMMIT"
				if outcome == "rollback" {
					tag = "ROLLBACK"
				}
				writers.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "commit", CommandTag: pgconn.NewCommandTag(tag)})
				blocked()
			}
			end := pgx.TraceBatchEndData{}
			if outcome == "failed batch" {
				end.Err = fmt.Errorf("the pipeline did not close successfully")
			}
			writers.TraceBatchEnd(ctx, nil, end)
			select {
			case <-writers.winnerDone:
				if outcome != "committed" {
					t.Fatal("an unsuccessful wrapper commit released the losing writer")
				}
			default:
				if outcome == "committed" {
					t.Fatal("a completed committed batch did not release the losing writer")
				}
			}
		})
	}
}
