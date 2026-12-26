package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A filtered search's document or comment slice above its exact-read bound takes the path its
// kind's count pass chooses: a code read where the complete count is at or below T, a walk at
// hnsw.max_scan_tuples 1 above it, and a walk wherever the pass proves no count. Each path is
// proved by an answer a forced difference sets apart, on the filtered fixture, whose first graph
// searches reach FFAR's slices short of their far passing rows and FNEAR's whole; each mark is
// read in the answer's degraded field, in the search's record through /api/v2/search-records and
// in the degraded counter.
func TestAFilteredDocumentOrCommentArmChoosesItsPathByCountAndMarksBudgetLoss(t *testing.T) {
	t.Parallel()
	t.Run("a pass restores its connection before later work", testFilteredPassRestoresConnectionBeforeLaterWork)
	every := []string{filteredFar, ""}
	t.Run("a slice at or below T is read by its codes", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		eachFiltered(t, filteredFilters, every, func(t *testing.T, kind string, filter filteredFilter, project string) {
			count := w.count(kind, filteredFar, filter)
			code := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: count})
			w.requireAnswer(t, code, w.exactCodeAnswer(kind, project, filter), "")
			walked := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: count - 1})
			w.requireAnswer(t, walked, w.countedAnswer(kind, project, filter, count-1), searchCauseFilterBudget)
			requireFilteredDifference(t, code, walked)
		})
	})
	t.Run("a slice above T is walked with the filter before its limit", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		eachFiltered(t, filteredFilters, every, func(t *testing.T, kind string, filter filteredFilter, project string) {
			walked := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: 1})
			w.requireAnswer(t, walked, w.walkAnswer(kind, project, filter), searchCauseFilterBudget)
			// FFAR's h07 passes past the walk's depth nearest rows, h01 to h04: a filter applied after
			// the walk's limit leaves it out.
			if beyond := w.row(t, kind, filteredFar, 7).label(); !slices.Contains(walked.named, beyond) {
				t.Errorf("%s answered %v, without %s, which passes past the walk's depth nearest rows", walked.what, walked.named, beyond)
			}
			code := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: w.count(kind, filteredFar, filter)})
			w.requireAnswer(t, code, w.exactCodeAnswer(kind, project, filter), "")
			requireFilteredDifference(t, walked, code)
		})
	})
	t.Run("a first-search walk that ends before every passing row is marked", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		eachFiltered(t, filteredFilters, every, func(t *testing.T, kind string, filter filteredFilter, project string) {
			got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: 1})
			w.requireAnswer(t, got, w.walkAnswer(kind, project, filter), searchCauseFilterBudget)
			if missed := w.row(t, kind, filteredFar, filteredFarFrom).label(); slices.Contains(got.named, missed) {
				t.Errorf("%s answered %s, a passing row its first graph search does not reach", got.what, missed)
			}
		})
	})
	t.Run("a complete count proves a short walk that holds every counted row complete", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		const exact = 2
		eachFiltered(t, filteredFilters, []string{filteredNear, filteredFar, ""}, func(t *testing.T, kind string, filter filteredFilter, project string) {
			if count := w.count(kind, filteredNear, filter); count <= exact || count >= filteredDepth {
				t.Fatalf("FNEAR's %s slice passes %d rows, want more than T %d and fewer than the depth %d", kind, count, exact, filteredDepth)
			}
			got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: exact})
			cause := searchCauseFilterBudget
			if project == filteredNear {
				cause = ""
			}
			w.requireAnswer(t, got, w.walkAnswer(kind, project, filter), cause)
		})
	})
	t.Run("a short walk that misses a counted row and finds an uncounted one is marked", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		// A depth one past FNEAR's failing h04, so the walk of FNEAR reaches it and still comes back
		// short.
		w.mu.Lock()
		w.depth = filteredDepth + 1
		w.mu.Unlock()
		// A passing row of each kind past every first graph search, which the worker takes, so the
		// pass counts it and no walk hands it up.
		const far, similarity = filteredFarFrom, 880
		backlog, triage := w.issue(t, filteredNear, filteredStatus), w.issue(t, filteredNear, model.IssueStatusTriage)
		searchComment(t, w.handler, backlog, filteredAuthor, filteredCommentText(far, similarity))
		filteredUpload(t, w.handler, backlog, filteredAuthor, filteredDocumentName(filteredNear, far, similarity), filteredDocumentText(far, similarity))
		w.settle(t)
		drainSearchItems(t, t.Context(), w.database)
		// The one change the search_items worker does not take: alice's old h04 of each kind
		// written again now, which the walk reads live and the pass reads as the worker left it.
		comment, document := w.row(t, "comment", filteredNear, 4), w.row(t, "document", filteredNear, 4)
		asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/comments/"+comment.id,
			map[string]any{"body": "Filtered remark " + comment.marker + ". Revised."}, "alice")
		if response := issueDocumentUpload(t, w.handler, triage, document.name,
			"Revised. Filtered note "+document.marker+".\n"); response.Code/100 != 2 {
			t.Fatalf("write %s again: status=%d body=%s", document.name, response.Code, response.Body.String())
		}
		w.settle(t)
		w.readRows(t)
		// The far row and h04's new window went into FNEAR's graphs by insert: rebuild a graph whose
		// first search reaches the far row or misses h04, as the template's build does.
		if err := checkFilteredFirstSearch(t.Context(), w.database, w.distances(), []string{filteredNear}, []int{filteredDepth + 1}); err != nil {
			t.Fatal(err)
		}
		markMeaningVectorGraphsResident(t, w.database)
		eachFiltered(t, filteredWrittenFilters, []string{filteredNear}, func(t *testing.T, kind string, filter filteredFilter, project string) {
			changed := w.row(t, kind, filteredNear, 4)
			walked := w.walk(kind, filteredNear, filter)
			var ids []string
			for _, row := range w.slice(kind, filteredNear) {
				ids = append(ids, row.id)
			}
			var counted int
			if err := w.database.Pool.QueryRow(t.Context(), `select count(*)::int from search_items
				where kind = $1 and id = any($2) and written_at >= $3 and written_at < $4`, kind, ids, filteredSince, filteredUntil).Scan(&counted); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(walked, changed) || counted != len(walked) || len(walked) >= w.depth {
				t.Fatalf("FNEAR's %s walk hands up %d rows, h04 among them %t, of the %d search_items counts, want a short walk of as many rows as the count with h04",
					kind, len(walked), slices.Contains(walked, changed), counted)
			}
			got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: 1})
			w.requireAnswer(t, got, w.walkAnswer(kind, project, filter), searchCauseFilterBudget)
		})
	})
	t.Run("a pass stopped at R proves no count", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		eachFiltered(t, filteredFilters, []string{filteredNear, filteredFar, ""}, func(t *testing.T, kind string, filter filteredFilter, project string) {
			if walked, code := w.walkAnswer(kind, filteredNear, filter), w.exactCodeAnswer(kind, filteredNear, filter); !slices.Equal(walked, code) {
				t.Fatalf("FNEAR's %s walk hands up %v, not every row a pass could count, %v", kind, walked, code)
			}
			got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: w.count(kind, filteredFar, filter), rows: 1})
			w.requireAnswer(t, got, w.walkAnswer(kind, project, filter), searchCauseFilterBudget)
			requireFilteredPass(t, got, kind, meaningFilteredRowBound)
		})
	})
	t.Run("before the search_items fill is done", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		seedExec(t, w.database, "the search_items fill not done", `update search_items_fill set done = false, completed_at = null`)
		eachFiltered(t, filteredFilters, []string{""}, func(t *testing.T, kind string, filter filteredFilter, project string) {
			got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: w.count(kind, filteredFar, filter)})
			var refusal *apiError
			if !errors.As(got.err, &refusal) || refusal.code != apicode.SearchItemsNotFilled || len(got.answer.Results) != 0 {
				t.Errorf("%s answered %v, %v, want %s", got.what, got.named, got.err, apicode.SearchItemsNotFilled)
			}
			if len(got.passes) != 0 {
				t.Errorf("%s ran the passes %+v before the fill was done", got.what, got.passes)
			}
		})
	})
	t.Run("a missing pass index proves no count until the boot's build", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		projects := []string{filteredNear, filteredFar, ""}
		var hasIndex bool
		if err := w.database.Pool.QueryRow(t.Context(), `select to_regclass('public.search_items_project_kind_author') is not null`).Scan(&hasIndex); err != nil {
			t.Fatalf("find the fixture's pass index: %v", err)
		}
		if !hasIndex {
			// The template uses the builder under test; provisioning must not depend on its list.
			seedExec(t, w.database, "provision the fixture's pass index",
				`create index search_items_project_kind_author on public.search_items using btree (project_key, kind, ((author ->> 'id'::text)))`)
		}
		requireFilteredIndexesReady(t, w.database, true)
		seedExec(t, w.database, "drop a pass index", `drop index public.search_items_project_kind_author`)
		t.Run("with the index missing", func(t *testing.T) {
			eachFiltered(t, filteredFilters, projects, func(t *testing.T, kind string, filter filteredFilter, project string) {
				got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: w.count(kind, filteredFar, filter)})
				w.requireAnswer(t, got, w.walkAnswer(kind, project, filter), searchCauseFilterBudget)
				requireFilteredPass(t, got, kind, meaningFilteredIndexesMissing)
			})
		})
		requireFilteredIndexesReady(t, w.database, false)
		if _, err := w.database.BuildSearchIndexes(t.Context()); err != nil {
			t.Fatalf("build the search indexes: %v", err)
		}
		requireFilteredIndexesReady(t, w.database, true)
		t.Run("once the build made it", func(t *testing.T) {
			eachFiltered(t, filteredFilters, projects, func(t *testing.T, kind string, filter filteredFilter, project string) {
				got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: w.count(kind, filteredFar, filter)})
				w.requireAnswer(t, got, w.exactCodeAnswer(kind, project, filter), "")
				requireFilteredPass(t, got, kind, meaningFilteredComplete)
			})
		})
	})
	t.Run("deleted passing rows past R leave the readable slice its code read", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		const rows = 20
		eachFiltered(t, filteredFilters, every, func(t *testing.T, kind string, filter filteredFilter, project string) {
			var live []string
			for _, row := range w.slice(kind, filteredFar) {
				live = append(live, row.id)
			}
			var deleted int
			if err := w.database.Pool.QueryRow(t.Context(), `select count(*)::int from search_items
				where project_key = $1 and kind = $2 and author ->> 'id' = $3 and not (id = any($4))`,
				filteredFar, kind, filteredAuthor, live).Scan(&deleted); err != nil {
				t.Fatal(err)
			}
			if deleted <= rows {
				t.Fatalf("search_items holds %d deleted passing %s rows of FFAR, want more than R %d", deleted, kind, rows)
			}
			got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: w.count(kind, filteredFar, filter), rows: rows})
			w.requireAnswer(t, got, w.exactCodeAnswer(kind, project, filter), "")
			requireFilteredPass(t, got, kind, meaningFilteredComplete)
		})
	})
	t.Run("a slice at or below T is read by its codes whatever its graph's state", func(t *testing.T) {
		t.Parallel()
		graph := func(kind string) string {
			return "public." + store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(filteredFar), kind)
		}
		for _, state := range []struct{ name, cause string }{
			{"its graph dropped", searchCauseGraphMissing},
			{"its graph not recorded warm", searchCauseGraphCold},
			{"its graph swapped by a rebuild", searchCauseGraphHeld},
		} {
			t.Run(state.name, func(t *testing.T) {
				t.Parallel()
				w := newFilteredWorld(t)
				switch state.cause {
				case searchCauseGraphMissing:
					seedExec(t, w.database, "drop FFAR's document and comment graphs", `drop index `+graph("document")+`, `+graph("comment"))
				case searchCauseGraphCold:
					seedExec(t, w.database, "forget FFAR's document and comment graphs were read",
						`delete from public.meaning_vectors_residency where graph_oid in (to_regclass($1), to_regclass($2))`, graph("document"), graph("comment"))
				case searchCauseGraphHeld:
					w.served.meaningArmsInline = true
				}
				author := filteredFilters[slices.IndexFunc(filteredFilters, func(filter filteredFilter) bool { return filter.name == "author" })]
				eachFiltered(t, []filteredFilter{author}, every, func(t *testing.T, kind string, filter filteredFilter, project string) {
					search := func(exact int64) filteredResult {
						of := filteredSearchOf{kind: kind, filter: filter, project: project, exact: exact}
						if state.cause != searchCauseGraphHeld {
							return w.search(t, of)
						}
						got := w.searchHeld(t, of, func(answered <-chan filteredRan) (drive, finish func()) {
							return holdDegradedGraphSwap(t, w.served, w.database, graph(kind), answered)
						})
						// The rebuilt graph's files are not the recorded ones until the next record.
						markMeaningVectorGraphsResident(t, w.database)
						return got
					}
					count := w.count(kind, filteredFar, filter)
					code := search(count)
					w.requireAnswer(t, code, w.exactCodeAnswer(kind, project, filter), "")
					out := search(count - 1)
					var near []filteredRow
					if project == "" {
						near = w.code(kind, filteredNear, filter)
					}
					w.requireAnswer(t, out, w.answer(project, near), state.cause)
					requireFilteredDifference(t, code, out)
				})
			})
		}
	})
}

// requireFilteredIndexesReady fails t unless database's search indexes, the pass's among them,
// stand as ready says (store.SearchIndexesReady).
func requireFilteredIndexesReady(t *testing.T, database *store.Store, ready bool) {
	t.Helper()
	got, err := database.SearchIndexesReady(t.Context())
	if err != nil || got != ready {
		t.Fatalf("SearchIndexesReady answered %t, %v, want %t", got, err, ready)
	}
}

func testFilteredPassRestoresConnectionBeforeLaterWork(t *testing.T) {
	w := newFilteredWorld(t)
	author := filteredBudgetFilter(t)
	w.served.beforeMeaningItem = func(_ context.Context, seen meaningItemSeen) []string {
		bitmap, sort := "on", "on"
		switch seen.kind {
		case meaningPassItem:
			bitmap, sort = "off", "off"
		case meaningWalkItem:
			sort = "off"
		}
		return []string{fmt.Sprintf(`select 1 / case when current_setting('enable_bitmapscan') = '%s'
			and current_setting('enable_sort') = '%s' then 1 else 0 end`, bitmap, sort)}
	}
	for _, arm := range meaningVectorFormArms {
		for _, role := range []meaningRole{meaningConn0, meaningFirstHelper, meaningOtherHelper} {
			for _, explain := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/explain=%t", arm.graph.Key, role, explain), func(t *testing.T) {
					ctx := t.Context()
					tx, err := w.database.Pool.BeginTx(ctx, presentSearchTx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
					bound := sharedWaitBound(t)
					settings := append(searchScanSettings(searchMeaningScan, bound),
						"set local enable_bitmapscan = on", "set local enable_sort = on")
					if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
						t.Fatal(err)
					}
					var backend int
					if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&backend); err != nil {
						t.Fatal(err)
					}
					restored := func() {
						t.Helper()
						var pid int
						var bitmap, sort string
						if err := tx.QueryRow(ctx, `select pg_backend_pid(), current_setting('enable_bitmapscan'),
							current_setting('enable_sort')`).Scan(&pid, &bitmap, &sort); err != nil {
							t.Fatalf("reuse the pass's connection: %v", err)
						}
						if pid != backend || bitmap != "on" || sort != "on" {
							t.Fatalf("connection after item: backend=%d bitmap=%s sort=%s, want backend=%d and both on", pid, bitmap, sort, backend)
						}
					}
					parameters := w.prepare(t, filteredSearchOf{kind: arm.graph.Key, filter: author, exact: filteredAmpleRows}).parameters
					q := w.served.newMeaningQueue(parameters, []*meaningVectorArmKind{arm}, nil, false,
						w.clock.Now().Add(bound), filteredEmbedder{}.Identity(), nil)
					q.explain = explain
					q.setVector(ctx, queryVector())
					pass := &meaningFilteredPassState{graph: arm.graph.Key, budget: w.served.meaningFilteredBudgetOf(arm),
						slices: map[string]*meaningFilteredSlice{}}
					for _, project := range []string{filteredFar, filteredNear} {
						pass.slices[project] = &meaningFilteredSlice{pass: pass}
					}
					state := &meaningConnState{role: role}
					item := &meaningItem{kind: meaningPassItem, arm: arm, pass: pass}
					runPass := func() meaningItemAnswer {
						t.Helper()
						answer, err := q.runItem(ctx, tx, state, item)
						if err != nil || !answer.flag || answer.rolledBack {
							t.Fatalf("run the pass: flag=%t rolledBack=%t error=%v", answer.flag, answer.rolledBack, err)
						}
						var read meaningPassAnswer
						if err := json.Unmarshal([]byte(answer.rows), &read); err != nil {
							t.Fatal(err)
						}
						if read.Bounded || len(read.Projects) != 2 {
							t.Fatalf("pass answered %+v, want complete counts for two projects", read)
						}
						for at, want := range []struct {
							project string
							count   int64
						}{{filteredFar, 7}, {filteredNear, 3}} {
							got := read.Projects[at]
							if got.Project != want.project || got.Count != want.count || len(got.IDs) != int(want.count) {
								t.Fatalf("pass project %d: %+v, want %s with %d windows and ids", at, got, want.project, want.count)
							}
						}
						restored()
						return answer
					}
					if err := q.recordPass(item, runPass()); err != nil {
						t.Fatal(err)
					}
					runLater := func(walkPath meaningFilteredPath) {
						t.Helper()
						for _, project := range []string{filteredFar, filteredNear} {
							for _, next := range []meaningItemKind{meaningCodeItem, meaningWalkItem} {
								slice := pass.slices[project]
								slice.path = meaningFilteredCode
								want := []int{2, 7, 8, 200}
								if next == meaningWalkItem {
									slice.path, want = walkPath, []int{2, 7, 8}
								}
								if project == filteredNear {
									want = []int{1, 2, 3}
								}
								answer, err := q.runItem(ctx, tx, state, &meaningItem{kind: next, arm: arm, project: project, filtered: slice})
								if err != nil || !answer.flag || next == meaningWalkItem && !answer.held {
									t.Fatalf("reuse the connection for %s in %s: flag=%t held=%t error=%v",
										meaningItemMarker[next], project, answer.flag, answer.held, err)
								}
								var rows []meaningRow
								if err := json.Unmarshal([]byte(answer.rows), &rows); err != nil {
									t.Fatal(err)
								}
								var owners []string
								for _, row := range rows {
									owners = append(owners, row.Owner)
								}
								var wanted []string
								for _, hamming := range want {
									wanted = append(wanted, w.row(t, arm.graph.Key, project, hamming).id)
								}
								slices.Sort(owners)
								slices.Sort(wanted)
								if !slices.Equal(owners, wanted) {
									t.Errorf("%s in %s answered owners %v, want %v", meaningItemMarker[next], project, owners, wanted)
								}
								restored()
							}
						}
					}
					runLater(meaningFilteredWalk)
					recorded := len(q.plans)
					pass.budget.passRows = -2
					failed, err := q.runItem(ctx, tx, state, item)
					if !store.ReadSQLState(err).Is("2201W") || !failed.rolledBack {
						t.Fatalf("pass with a negative row limit: rolledBack=%t error=%v, want SQLSTATE 2201W and a recovered savepoint", failed.rolledBack, err)
					}
					if len(q.plans) != recorded {
						t.Fatal("the failed pass recorded a successful executed plan")
					}
					restored()
					pass.budget.passRows = filteredAmpleRows
					runLater(meaningFilteredFallback)
					wantPlans := 0
					if explain {
						wantPlans = 9
					}
					if len(q.plans) != wantPlans {
						t.Errorf("recorded %d successful item plans, want %d", len(q.plans), wantPlans)
					}
				})
			}
		}
	}
}
