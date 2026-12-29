package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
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
	t.Run("a keyword hit that a marked walk misses keeps the meaning of its own windows", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		eachFiltered(t, filteredFilters[:1], every, func(t *testing.T, kind string, filter filteredFilter, project string) {
			missed := w.row(t, kind, filteredFar, filteredFarFrom)
			rank := func(keywordsOnly bool, degraded string) float64 {
				t.Helper()
				running := w.prepare(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: 1})
				running.parameters.text, running.parameters.keywordsOnly = missed.marker, keywordsOnly
				w.launch(t.Context(), running)
				ran := testwait.Receive(t, "the search for "+missed.marker, running.answered)
				w.served.detached.Wait()
				if ran.err != nil || ran.answer.Degraded != degraded {
					t.Fatalf("%s for the words %s answered marked %q (%v), want %q", running.what, missed.marker, ran.answer.Degraded, ran.err, degraded)
				}
				at := slices.IndexFunc(ran.answer.Results, func(result displaymodel.SearchResult) bool { return result.ID == missed.id })
				if at < 0 {
					t.Fatalf("%s for the words %s does not find %s", running.what, missed.marker, missed.label())
				}
				return ran.answer.Results[at].Rank
			}
			words, marked := rank(true, ""), rank(false, contracts.SearchDegradedMeaningPartial)
			if marked <= words {
				t.Errorf("beside a marked walk that misses it %s ranks %v, and by its words alone %v: want the meaning of its own windows added",
					missed.label(), marked, words)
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
		w.mu.Lock()
		w.depth = filteredDepth + 1
		w.mu.Unlock()
		const far, similarity = filteredFarFrom, 880
		backlog, triage := w.issue(t, filteredNear, filteredStatus), w.issue(t, filteredNear, model.IssueStatusTriage)
		searchComment(t, w.handler, backlog, filteredAuthor, filteredCommentText(far, similarity))
		filteredUpload(t, w.handler, backlog, filteredAuthor, filteredDocumentName(filteredNear, far, similarity), filteredDocumentText(far, similarity))
		w.settle(t)
		drainSearchItems(t, t.Context(), w.database)
		comment, document := w.row(t, "comment", filteredNear, 4), w.row(t, "document", filteredNear, 4)
		since := databaseClock(t, w.database)
		asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/comments/"+comment.id,
			map[string]any{"body": "Filtered remark " + comment.marker + ". Revised."}, "alice")
		if response := issueDocumentUpload(t, w.handler, triage, document.name,
			"Revised. Filtered note "+document.marker+".\n"); response.Code/100 != 2 {
			t.Fatalf("write %s again: status=%d body=%s", document.name, response.Code, response.Body.String())
		}
		w.settle(t)
		w.readRows(t)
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
			var indexed bool
			if err := w.database.Pool.QueryRow(t.Context(), `select written_at < $3 and search @@ plainto_tsquery('english', $2)
				from search_items where kind = $1 and id = $4`, kind, changed.marker, since, changed.id).Scan(&indexed); err != nil || !indexed {
				t.Fatalf("the edited %s has no older indexed word match: %t, %v", kind, indexed, err)
			}
			running := w.prepare(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: 1})
			running.parameters.text = changed.marker
			running.parameters.since = &since
			w.served.meaningVectorExactWindows = filteredAmpleRows
			w.launch(t.Context(), running)
			ran := testwait.Receive(t, "the search for the edited "+kind, running.answered)
			w.served.detached.Wait()
			w.served.meaningVectorExactWindows = 1
			if ran.err != nil {
				t.Fatal(ran.err)
			}
			if len(ran.answer.Results) != 1 || ran.answer.Results[0].ID != changed.id {
				t.Fatalf("the search for the edited %s answers %+v, want %s alone", kind, ran.answer.Results, changed.id)
			}
			if ran.answer.Total != 1 || ran.answer.Reachable != 1 || ran.answer.TotalCapped {
				t.Errorf("the search for the edited %s answers total %d, reachable %d, capped %t, want 1, 1, false",
					kind, ran.answer.Total, ran.answer.Reachable, ran.answer.TotalCapped)
			}
		})
	})
	t.Run("an edited message absent from the written-time count is counted with the arms off", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		w.served.deps.MeaningVectorArms = false
		const marker = "qvx04s880"
		issue := w.issue(t, filteredNear, model.IssueStatusTriage)
		message := createIssueMessage(t, w.handler, issue, map[string]any{"body": "Filtered message " + marker + "."}, "alice")
		seedExec(t, w.database, "the message written before the filter",
			`update messages set created_at = $2 where id = $1`, message.ID, filteredOld)
		w.settle(t)
		drainSearchItems(t, t.Context(), w.database)
		asOfWrite(t, w.handler, http.MethodPatch, "/api/v1/messages/"+message.ID,
			map[string]any{"body": "Revised. Filtered message " + marker + "."}, "alice")
		w.settle(t)
		query := "q=" + marker + "&kind=message&project=" + filteredNear
		keyword := searchResponse(t, w.handler, query+"&keywords_only=true")
		if len(keyword.Results) != 1 || keyword.Results[0].ID != message.ID || keyword.Total != 1 {
			t.Fatalf("the indexed message answers %+v, want %s alone counted once", keyword, message.ID)
		}
		answer := searchResponse(t, w.handler, query+"&updated_since=2001-01-01T00:00:00Z")
		if len(answer.Results) != 1 || answer.Results[0].ID != message.ID || answer.Degraded != "" {
			t.Fatalf("the search for the edited message answers %+v, want %s alone without degradation", answer, message.ID)
		}
		if answer.Total != 1 || answer.Reachable != 1 || answer.TotalCapped {
			t.Errorf("the search for the edited message answers total %d, reachable %d, capped %t, want 1, 1, false",
				answer.Total, answer.Reachable, answer.TotalCapped)
		}
		if invalid := dispatchRequest(t, w.handler, http.MethodGet, "/api/v1/search?"+query+"&updated_since=invalid", nil, "alice"); invalid.Code != http.StatusBadRequest {
			t.Errorf("an invalid written time answers status %d: %s, want 400", invalid.Code, invalid.Body.String())
		}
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
	t.Run("a missing pass index proves no count until the boot's build", func(t *testing.T) {
		t.Parallel()
		w := newFilteredWorld(t)
		projects := []string{filteredNear, filteredFar, ""}
		var hasIndex bool
		if err := w.database.Pool.QueryRow(t.Context(), `select to_regclass('public.search_items_project_kind_author') is not null`).Scan(&hasIndex); err != nil {
			t.Fatalf("find the fixture's pass index: %v", err)
		}
		if !hasIndex {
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

func requireFilteredIndexesReady(t *testing.T, database *store.Store, ready bool) {
	t.Helper()
	got, err := database.SearchIndexesReady(t.Context())
	if err != nil || got != ready {
		t.Fatalf("SearchIndexesReady answered %t, %v, want %t", got, err, ready)
	}
}
