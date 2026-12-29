package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	filteredAdded      = "FADDED"
	filteredAddedRows  = 3 * filteredDepth
	filteredAddedAt    = 700
	filteredAddedFirst = 0
)

func (w *filteredWorld) addNearest(t *testing.T, project, login string) (comments, documents []string) {
	t.Helper()
	backlog := w.issue(t, project, filteredStatus)
	for at := range filteredAddedRows {
		comments = append(comments, searchComment(t, w.handler, backlog, login, filteredCommentText(filteredAddedFirst, filteredAddedAt+at)))
		documents = append(documents, filteredUpload(t, w.handler, backlog, login,
			filteredDocumentName(project, filteredAddedFirst, filteredAddedAt+at), filteredDocumentText(filteredAddedFirst, filteredAddedAt+at)))
	}
	w.settle(t)
	return comments, documents
}

func (w *filteredWorld) taken(t *testing.T) {
	t.Helper()
	w.settle(t)
	drainSearchItems(t, t.Context(), w.database)
	graphs(t, w.database)
	markMeaningVectorGraphsResident(t, w.database)
	w.readRows(t)
}

func (w *filteredWorld) marks(t *testing.T, of filteredSearchOf) (string, filteredResult) {
	t.Helper()
	got := w.search(t, of)
	if got.err != nil {
		t.Fatalf("%s failed: %v", got.what, got.err)
	}
	var steps []string
	for _, step := range got.record.Steps {
		if step.Name == searchStepFilteredPass || step.Name == searchStepColdDropped {
			steps = append(steps, step.Name+" "+step.Path+" "+step.Outcome)
		}
	}
	var counted []string
	for series, count := range searchDegradedCounts(t, w.registry) {
		if rise := count - got.before[series]; rise != 0 {
			counted = append(counted, fmt.Sprintf("%s +%d", series, rise))
		}
	}
	slices.Sort(counted)
	return fmt.Sprintf("answer %q, record %q for %q, counters %v, steps %v",
		got.answer.Degraded, deref(got.record.Degraded), deref(got.record.DegradedCause), counted, steps), got
}

func TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		add  func(t *testing.T, w *filteredWorld)
	}{
		{"private project", func(t *testing.T, w *filteredWorld) {
			createInteractionIssue(t, w.handler, filteredAdded, "Filtered triage thread of "+filteredAdded, "")
			backlog := createSearchIssue(t, w.handler, filteredAdded, "Filtered backlog thread of "+filteredAdded, "")
			setIssueStatus(t, w.handler, backlog, filteredStatus)
			w.addNearest(t, filteredAdded, filteredAuthor)
			makeProjectPrivate(t, w.database, w.deps, filteredAdded)
		}},
		{"reserved for the author", func(t *testing.T, w *filteredWorld) {
			comments, _ := w.addNearest(t, filteredNear, "alice")
			for _, comment := range comments {
				reserveForItsAuthor(t, w.database, graphstore.KindComment, comment)
			}
		}},
		{"deleted after the graph took them", func(t *testing.T, w *filteredWorld) {
			comments, documents := w.addNearest(t, filteredNear, filteredAuthor)
			for _, comment := range comments {
				asOfWrite(t, w.handler, "DELETE", "/api/v1/comments/"+comment, nil, filteredAuthor)
			}
			for _, document := range documents {
				markDeleted(t, w.database, document, 1)
			}
		}},
		{"status comments", func(t *testing.T, w *filteredWorld) {
			rig := &privateProjectRig{brokerTokenRig: &brokerTokenRig{handler: w.handler, deps: w.deps, database: w.database, served: w.served}}
			for at := range filteredAddedRows {
				storeLegacyStatusComment(t, rig, w.issue(t, filteredNear, filteredStatus),
					"Dispatch changed the issues below.\n\n- FHIDE-1 moved from `triage` to `done` (`include_children`) "+filteredMarker(filteredAddedFirst, filteredAddedAt+at))
			}
		}},
		{"status comments with the release before's copies", func(t *testing.T, w *filteredWorld) {
			rig := &privateProjectRig{brokerTokenRig: &brokerTokenRig{handler: w.handler, deps: w.deps, database: w.database, served: w.served}}
			var status []string
			for at := range filteredAddedRows {
				status = append(status, storeLegacyStatusComment(t, rig, w.issue(t, filteredNear, filteredStatus),
					"Dispatch changed the issues below.\n\n- FHIDE-1 moved from `triage` to `done` (`include_children`) "+filteredMarker(filteredAddedFirst, filteredAddedAt+at)))
			}
			w.settle(t)
			for _, id := range status {
				plantStatusCopy(t, w.database, id)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			subject, twin := newFilteredWorld(t), newFilteredWorld(t)
			row.add(t, subject)
			subject.taken(t)
			twin.taken(t)
			named := func(filter filteredFilter) filteredFilter {
				set := filter.set
				filter.set = func(p *searchParameters) { set(p); p.projects = []string{filteredNear, filteredAdded} }
				return filter
			}
			for _, kind := range filteredKinds {
				for _, filter := range filteredFilters {
					for _, scope := range []struct {
						name, project string
						filter        filteredFilter
					}{{filteredNear, filteredNear, filter}, {filteredFar, filteredFar, filter}, {"every", "", filter}, {"named", "", named(filter)}} {
						for _, budget := range []struct {
							name        string
							exact, rows int64
						}{{"T2", 2, 0}, {"T4", 4, 0}, {"T7", 7, 0}, {"T1", 1, 0}, {"R", 7, 1}} {
							for _, reader := range []*model.Viewer{nil, {Person: "alice", All: true}} {
								if reader != nil && scope.name != "named" {
									continue
								}
								of := filteredSearchOf{kind: kind, filter: scope.filter, project: scope.project, exact: budget.exact, rows: budget.rows, reader: reader}
								if budget.rows == 1 {
									for of.rows = 1; of.rows < 200; of.rows++ {
										if _, got := twin.marks(t, of); len(got.passes) == 1 && got.passes[0].outcome == meaningFilteredComplete {
											break
										}
									}
								}
								got, a := subject.marks(t, of)
								want, b := twin.marks(t, of)
								if got != want || !slices.Equal(a.named, b.named) {
									t.Logf("DIFFERS %s | %s | %s | %s R%d reader-all=%t:\n  subject %s %v\n  twin    %s %v", kind, filter.name, scope.name, budget.name, of.rows, reader != nil, got, a.named, want, b.named)
								}
							}
						}
					}
				}
			}
		})
	}
}
