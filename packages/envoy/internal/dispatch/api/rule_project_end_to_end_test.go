//go:build !race

package api

import (
	"bytes"
	"context"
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

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
							var want *httptest.ResponseRecorder
							var wantRows map[string][]json.RawMessage
							for index, database := range databases {
								if err := origin.restore(t.Context(), database); err != nil {
									t.Fatal(err)
								}
								ruleProjectPreparePhase(t, base, database, phases[index])
								ruleProjectStaleSources(t, database)
							}
							var wireRequest *http.Request
							var wireBody []byte
							var wireHeaders []byte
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
									tour := fixture.open(t, database, lifetime)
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
									response := sweep.serve(sending)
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
									if err := generated.prepareWrites(t.Context(), database, seed, after, response.Body.Bytes()); err != nil {
										t.Fatalf("%s generated write proof: %v", phases[index], err)
									}
									canonicalResponse, err := generated.writeResponse(response.Body.Bytes())
									if err != nil {
										t.Fatalf("%s generated response proof: %v", phases[index], err)
									}
									response.Body = bytes.NewBuffer(canonicalResponse)
									rows := base.normalizeRowsWith(generated, seed, after)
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
										want, wantRows = response, rows
										return
									}
									if difference := allPublicDifference(response, want, nil); difference != "" {
										t.Errorf("%s: %s", phases[index], difference)
									}
									ruleProjectSameBaseRows(t, phases[index]+" "+name, wantRows, rows)
								}()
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
