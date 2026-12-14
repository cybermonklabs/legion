package asof_test

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The documents of the artifacts history's rows: the issue DOCS-1's plan document, whose events
// are its issue's, the project DOCS's own handbook, whose events are its own, and an issue's draft
// that a test removes.
const (
	docsProject    = "DOCS"
	docsIssue      = "DOCS-1"
	notesID        = "00000000-0000-4000-8000-0000000d0c01"
	handbookID     = "00000000-0000-4000-8000-0000000d0c02"
	draftID        = "00000000-0000-4000-8000-0000000d0c03"
	verificationID = "00000000-0000-4000-8000-0000000d0c04"
)

func init() {
	registerHistory(historyEntity{
		table: "artifacts",
		// last_seq reads every event of a project document, whatever its type.
		types: slices.Clone(contracts.DispatchEventTypes),
		// The name reads a rename of any owner, the role a retirement on the issue of an issue's
		// document or on the document itself, and last_seq every event of the document.
		owners: func(row string) string {
			return row + ".artifact_id is not null or " + row + ".type = 'artifact.renamed' or (" +
				row + ".issue_key is not null and " + row + ".type = 'document.retired')"
		},
		ownerColumns: []string{"issue_key", "artifact_id"},
		keys:         []string{"id"},
		oldShadow:    oldShadowArtifacts,
		times:        `select created_at from public.artifacts union all select retired_at from public.artifact_retirements`,
		seed:         seedDocuments,
		eventOf: func(eventType string) historyWrite {
			switch eventType {
			case "artifact.renamed":
				return historyWrite{artifactOwned(handbookID), eventType, renamedPayload(handbookArtifact("handbook-b.md"), "handbook.md")}
			case model.DocumentRetiredEventType:
				return historyWrite{artifactOwned(handbookID), eventType, retiredPayload(handbookID, "handbook.md", "guide")}
			}
			return historyWrite{artifactOwned(handbookID), eventType, map[string]any{"artifact_id": handbookID}}
		},
		commits: []historyCommitRow{
			{
				name:     "a comment on the project's document records its event, which writes no artifacts row",
				write:    historyWrite{artifactOwned(handbookID), "comment.created", map[string]any{"artifact_id": handbookID}},
				recorded: true,
				columns:  map[string]any{"issue_key": nil, "artifact_id": handbookID, "document_id": nil, "previous_name": nil, "role": nil},
			},
			{
				name:     "a rename of an issue's document records the name it replaced",
				write:    historyWrite{issueOwned(docsIssue), "artifact.renamed", renamedPayload(notesArtifact("plan-b.md"), "plan.md")},
				recorded: true,
				columns:  map[string]any{"issue_key": docsIssue, "artifact_id": nil, "document_id": notesID, "previous_name": "plan.md", "role": nil},
			},
			{
				name:     "a retirement of an issue's document records the role it held",
				write:    historyWrite{issueOwned(docsIssue), model.DocumentRetiredEventType, retiredPayload(notesID, "plan.md", "plan")},
				recorded: true,
				columns:  map[string]any{"issue_key": docsIssue, "artifact_id": nil, "document_id": notesID, "previous_name": nil, "role": "plan"},
			},
			{
				name:  "any other event of an issue records nothing",
				write: historyWrite{issueOwned(docsIssue), "comment.created", map[string]any{"issue_key": docsIssue}},
			},
			{
				name: "a rename whose payload names no valid document id commits and names no document",
				write: historyWrite{issueOwned(docsIssue), "artifact.renamed",
					map[string]any{"artifact": map[string]any{"id": "not-a-document"}, "previous_name": "plan.md"}},
				recorded: true,
				columns:  map[string]any{"issue_key": docsIssue, "artifact_id": nil, "document_id": nil, "previous_name": "plan.md", "role": nil},
			},
			{
				name:     "a retirement whose payload names no valid document id commits and names no document",
				write:    historyWrite{issueOwned(docsIssue), model.DocumentRetiredEventType, retiredPayload("not-a-document", "plan.md", "plan")},
				recorded: true,
				columns:  map[string]any{"issue_key": docsIssue, "artifact_id": nil, "document_id": nil, "previous_name": nil, "role": "plan"},
			},
			{
				// The shadow compared the payload's document id with the document's as text, so an id
				// in upper case matched no document.
				name: "a rename whose document id is no uuid's own lower-case text names no document",
				write: historyWrite{issueOwned(docsIssue), "artifact.renamed",
					map[string]any{"artifact": map[string]any{"id": strings.ToUpper(notesID)}, "previous_name": "plan.md"}},
				recorded: true,
				columns:  map[string]any{"issue_key": docsIssue, "document_id": nil, "previous_name": "plan.md"},
				filled:   true,
			},
			{
				name:     "a retirement whose document id is no uuid's own lower-case text names no document",
				write:    historyWrite{issueOwned(docsIssue), model.DocumentRetiredEventType, retiredPayload(strings.ToUpper(notesID), "plan.md", "plan")},
				recorded: true,
				columns:  map[string]any{"issue_key": docsIssue, "document_id": nil, "role": "plan"},
				filled:   true,
			},
		},
		reads: []historyReadRow{
			{"the name the first rename after the cut replaced", func(w world) historyRead {
				id := renameDocument(w, issueOwned(docsIssue), notesArtifact("plan-b.md"), "plan.md", docsClock("10:00:00"))
				return historyRead{
					event: id, change: `update artifacts_history set previous_name = 'plan-history.md' where event_id = $1`,
					cut: "2026-11-10T09:30:00Z", read: `select name from artifacts where id = $1`, args: []any{notesID},
					payload: "plan.md", history: "plan-history.md",
				}
			}},
			{"the seq of the document's newest event at the cut", func(w world) historyRead {
				id := w.event(artifactOwned(handbookID), "artifact.version", alice, map[string]any{"artifact_id": handbookID}, docsClock("10:00:00"))
				return historyRead{
					event: id, change: `update artifacts_history set event_seq = 99 where event_id = $1`,
					cut: "2026-11-10T10:30:00Z", read: `select last_seq::text from artifacts where id = $1`, args: []any{handbookID},
					payload: "2", history: "99",
				}
			}},
			{"the role the first retirement recorded", func(w world) historyRead {
				id := retireDocument(w, issueOwned(docsIssue), notesID, "plan.md", "plan", docsClock("12:00:00"))
				return historyRead{
					event: id, change: `update artifacts_history set role = 'decisions' where event_id = $1`,
					cut: "2026-11-10T11:00:00Z", read: `select role from artifacts where id = $1`, args: []any{notesID},
					payload: "plan", history: "decisions",
				}
			}},
		},
		workload: artifactsWorkload(),
		rules:    artifactsRules(),
		shapes: map[string][]historyShapeColumn{
			"artifact.renamed":             {{"document_id", []string{"artifact", "id"}}, {"previous_name", []string{"previous_name"}}},
			model.DocumentRetiredEventType: {{"document_id", []string{"artifact_id"}}, {"role", []string{"role"}}},
		},
	})
}

// docsClock is a time of 2026-11-10, the day of the documents' rows, in UTC.
func docsClock(clock string) time.Time {
	at, err := time.Parse(time.RFC3339, "2026-11-10T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return at
}

func notesArtifact(name string) model.Artifact {
	key := docsIssue
	return model.Artifact{ID: notesID, IssueKey: &key, Project: docsProject, Slug: "plan-md", Name: name, Kind: "doc",
		CreatedBy: alice, CreatedAt: docsClock("09:00:00")}
}

func handbookArtifact(name string) model.Artifact {
	return model.Artifact{ID: handbookID, Project: docsProject, Slug: "handbook", Name: name, Kind: "doc",
		CreatedBy: alice, CreatedAt: docsClock("09:00:00")}
}

func draftArtifact(name string) model.Artifact {
	key := docsIssue
	return model.Artifact{ID: draftID, IssueKey: &key, Project: docsProject, Slug: "draft", Name: name, Kind: "doc",
		CreatedBy: alice, CreatedAt: docsClock("09:30:00")}
}

// renamedPayload is artifact.renamed's payload (api/artifact_rename.go): the document as renamed
// and the name the rename replaced.
func renamedPayload(renamed model.Artifact, previous string) map[string]any {
	return map[string]any{"artifact": renamed, "previous_name": previous}
}

func retiredPayload(id, name, role string) model.DocumentRetiredEventPayload {
	return model.DocumentRetiredEventPayload{ArtifactID: id, Name: name, Role: role, Reason: "Folded into the spec."}
}

// seedDocuments writes the project DOCS and its issue DOCS-1 at 08:00, and at 09:00 the issue's
// plan document, with the role plan, and the project's handbook, each with its artifact.created
// on its owner.
func seedDocuments(w world) {
	w.t.Helper()
	made := docsClock("08:00:00")
	w.project(docsProject, "carol", made)
	issue := newIssue(docsIssue, docsProject, 1, "Documents", made)
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, made)
	documents := docsClock("09:00:00")
	w.exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at, role)
		values ($1, $2, $3, 'plan-md', 'plan.md', 'doc', $4, $5, 'plan')`, notesID, docsIssue, docsProject, w.encode(alice), documents)
	w.event(issueOwned(docsIssue), "artifact.created", alice, map[string]any{"artifact": notesArtifact("plan.md")}, documents)
	w.exec(`insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		values ($1, $2, 'handbook', 'handbook.md', 'doc', $3, $4)`, handbookID, docsProject, w.encode(alice), documents)
	w.event(artifactOwned(handbookID), "artifact.created", alice, map[string]any{"artifact": handbookArtifact("handbook.md")}, documents)
}

// seedDraft writes DOCS-1's draft at 09:30, whose events are its issue's, so its row can be
// removed with them standing.
func seedDraft(w world) {
	w.t.Helper()
	made := docsClock("09:30:00")
	w.exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
		values ($1, $2, $3, 'draft', 'draft.md', 'doc', $4, $5)`, draftID, docsIssue, docsProject, w.encode(alice), made)
	w.event(issueOwned(docsIssue), "artifact.created", alice, map[string]any{"artifact": draftArtifact("draft.md")}, made)
}

// seedVerification writes DOCS-1's verification document at 09:00, beside its plan document, so
// a role read of one document by its issue meets the other's retirement too.
func seedVerification(w world) {
	w.t.Helper()
	w.exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at, role)
		values ($1, $2, $3, 'verification-md', 'verification.md', 'doc', $4, $5, 'verification')`,
		verificationID, docsIssue, docsProject, w.encode(alice), docsClock("09:00:00"))
}

// renameDocument is the title correction of renameArtifactTo (api/artifact_rename.go): the row's
// new name, then artifact.renamed on the document's owner.
func renameDocument(w world, o owner, renamed model.Artifact, previous string, at time.Time) int64 {
	w.t.Helper()
	w.exec(`update artifacts set name = $2 where id = $1`, renamed.ID, renamed.Name)
	return w.event(o, "artifact.renamed", alice, renamedPayload(renamed, previous), at)
}

// retireDocument is docs.RetireDocument: the retirement row, whose retired_at a later retirement
// keeps, the role cleared, then document.retired on the document's owner with the role it held.
func retireDocument(w world, o owner, id, name, role string, at time.Time) int64 {
	w.t.Helper()
	w.exec(`insert into artifact_retirements (artifact_id, retired_at, last_retired_at) values ($1, $2, $2)
		on conflict (artifact_id) do update set last_retired_at = excluded.last_retired_at`, id, at)
	w.exec(`update artifacts set role = null where id = $1`, id)
	return w.event(o, model.DocumentRetiredEventType, alice, retiredPayload(id, name, role), at)
}

func renaming(o owner, renamed model.Artifact, previous, clock string) historyStep {
	return func(w world) { renameDocument(w, o, renamed, previous, docsClock(clock)) }
}

func retiring(o owner, id, name, role, clock string) historyStep {
	return func(w world) { retireDocument(w, o, id, name, role, docsClock(clock)) }
}

func handbookEvent(kind string, at time.Time) historyStep {
	return func(w world) {
		w.event(artifactOwned(handbookID), kind, alice, map[string]any{"artifact_id": handbookID}, at)
	}
}

func documentPin(read, clock, id string, want any) historyPin {
	return historyPin{cut: "2026-11-10T" + clock + "Z", read: read, args: []any{id}, want: want}
}

func nameAt(clock, id string, want any) historyPin {
	return documentPin(`select name from artifacts where id = $1`, clock, id, want)
}

func lastSeqAt(clock, id string, want any) historyPin {
	return documentPin(`select last_seq::text from artifacts where id = $1`, clock, id, want)
}

func roleAt(clock, id string, want any) historyPin {
	return documentPin(`select role from artifacts where id = $1`, clock, id, want)
}

func rowsAt(clock, id string, want any) historyPin {
	return documentPin(`select count(*)::text from artifacts where id = $1`, clock, id, want)
}

// requireHistoryCount fails w's test unless the artifacts history holds want rows of the events
// that where selects (alias e).
func requireHistoryCount(w world, what, where string, want int) {
	w.t.Helper()
	var count int
	if err := w.database.Pool.QueryRow(w.t.Context(),
		`select count(*) from public.artifacts_history h join public.events e on e.id = h.event_id where `+where).Scan(&count); err != nil {
		w.t.Fatalf("count the history rows of %s: %v", what, err)
	}
	if count != want {
		w.t.Errorf("artifacts: the history holds %d rows of %s, want %d", count, what, want)
	}
}

// artifactsWorkload are the design's workload rows that apply to documents: 2 (with 1's order of
// commits), 6, 7, 8, 9 and 11, and the role's retirements.
func artifactsWorkload() []historyWorkloadRow {
	everyType := []historyStep{seedDocuments}
	at := docsClock("10:00:00")
	retired := at.Add(time.Duration(slices.Index(contracts.DispatchEventTypes, model.DocumentRetiredEventType)) * time.Second)
	last := at.Add(time.Duration(len(contracts.DispatchEventTypes)-1) * time.Second)
	for index, eventType := range contracts.DispatchEventTypes {
		written := at.Add(time.Duration(index) * time.Second)
		switch eventType {
		case "artifact.renamed":
			everyType = append(everyType, func(w world) {
				renameDocument(w, artifactOwned(handbookID), handbookArtifact("handbook-b.md"), "handbook.md", written)
			})
		case model.DocumentRetiredEventType:
			everyType = append(everyType, func(w world) {
				retireDocument(w, artifactOwned(handbookID), handbookID, "handbook.md", "guide", written)
			})
		default:
			everyType = append(everyType, handbookEvent(eventType, written))
		}
	}
	clock := func(at time.Time) string { return at.Format("15:04:05") }
	return []historyWorkloadRow{
		{
			// Row 2: each rename of the later created_at commits first, so the first rename after
			// 10:20 by id is the 10:30 one, and the first after 10:05 is too.
			name: "renames whose later one began first, of an issue's document and of the project's",
			steps: []historyStep{
				seedDocuments,
				renaming(issueOwned(docsIssue), notesArtifact("plan-b.md"), "plan.md", "10:30:00"),
				renaming(artifactOwned(handbookID), handbookArtifact("handbook-b.md"), "handbook.md", "10:30:00"),
				renaming(issueOwned(docsIssue), notesArtifact("plan-c.md"), "plan-b.md", "10:10:00"),
				renaming(artifactOwned(handbookID), handbookArtifact("handbook-c.md"), "handbook-b.md", "10:10:00"),
			},
			straddle: 3,
			pins: []historyPin{
				nameAt("10:20:00", notesID, "plan.md"), nameAt("10:20:00", handbookID, "handbook.md"),
				nameAt("10:05:00", notesID, "plan.md"), nameAt("11:00:00", notesID, "plan-c.md"),
				lastSeqAt("10:20:00", handbookID, "3"), lastSeqAt("10:05:00", handbookID, "1"),
				lastSeqAt("10:20:00", notesID, "0"),
			},
		},
		{
			// Row 2: a removed document has no row, and so none at a cut where it stood.
			name:     "a document removed since is in no shadow at a cut where it stood",
			steps:    []historyStep{seedDocuments, seedDraft, renaming(issueOwned(docsIssue), draftArtifact("draft-b.md"), "draft.md", "10:00:00")},
			pins:     []historyPin{rowsAt("10:30:00", draftID, "1"), nameAt("09:45:00", draftID, "draft.md")},
			then:     func(w world) { w.exec(`delete from artifacts where id = $1`, draftID) },
			thenPins: []historyPin{rowsAt("10:30:00", draftID, "0"), rowsAt("09:45:00", draftID, "0")},
		},
		{
			// Row 6: last_seq reads every type, and the name and the role read two of them.
			name:  "an event of each type of the when list on the project's document",
			steps: everyType,
			pins: []historyPin{
				lastSeqAt(clock(last), handbookID, strconv.Itoa(len(contracts.DispatchEventTypes)+1)),
				roleAt(clock(retired.Add(-time.Second)), handbookID, "guide"), roleAt(clock(retired), handbookID, nil),
				nameAt("09:30:00", handbookID, "handbook.md"),
			},
		},
		{
			// Row 7: written after the trigger, each write is the release before's, which writes
			// no history row; the trigger alone records it (historyRun.applyFill).
			name: "a rename and a retirement as the release before writes them",
			steps: []historyStep{
				seedDocuments,
				renaming(artifactOwned(handbookID), handbookArtifact("handbook-b.md"), "handbook.md", "10:00:00"),
				renaming(issueOwned(docsIssue), notesArtifact("plan-b.md"), "plan.md", "10:05:00"),
				retiring(issueOwned(docsIssue), notesID, "plan-b.md", "plan", "11:00:00"),
			},
			pins: []historyPin{
				nameAt("09:59:59", handbookID, "handbook.md"), nameAt("10:01:00", notesID, "plan.md"),
				roleAt("10:30:00", notesID, "plan"), roleAt("11:00:00", notesID, nil),
			},
		},
		{
			// Row 8: one transaction start, two events, the second written after the trigger in
			// the straddling run.
			name: "two events of the project's document at one created_at",
			steps: []historyStep{
				seedDocuments,
				handbookEvent("artifact.version", docsClock("10:00:00")),
				handbookEvent("comment.created", docsClock("10:00:00")),
			},
			straddle: 2,
			pins:     []historyPin{lastSeqAt("10:00:00", handbookID, "3"), lastSeqAt("09:59:59", handbookID, "1")},
			check: func(w world) {
				requireHistoryCount(w, "the two events at 10:00", `e.artifact_id = '`+handbookID+`' and e.created_at = '2026-11-10T10:00:00Z'`, 2)
			},
		},
		{
			// Row 9: artifact.version and comment.created carry nothing the shadow reads, and each
			// alone moves last_seq.
			name: "events whose payload the shadow reads nothing of move last_seq",
			steps: []historyStep{
				seedDocuments,
				renaming(artifactOwned(handbookID), handbookArtifact("handbook-b.md"), "handbook.md", "10:00:00"),
				handbookEvent("artifact.version", docsClock("10:30:00")),
				handbookEvent("comment.created", docsClock("11:00:00")),
			},
			pins: []historyPin{lastSeqAt("10:15:00", handbookID, "2"), lastSeqAt("10:45:00", handbookID, "3"), lastSeqAt("11:00:00", handbookID, "4")},
		},
		{
			// Row 11: comment.created is the issue's on an issue and the document's own on a project
			// document, and the documents read only the latter.
			name: "comment.created on the issue and on the project's document",
			steps: []historyStep{
				seedDocuments,
				func(w world) {
					w.event(issueOwned(docsIssue), "comment.created", alice, map[string]any{"issue_key": docsIssue}, docsClock("10:00:00"))
				},
				handbookEvent("comment.created", docsClock("10:00:01")),
			},
			pins: []historyPin{lastSeqAt("10:00:01", handbookID, "2"), lastSeqAt("10:00:01", notesID, "0")},
			check: func(w world) {
				requireHistoryCount(w, "the issue's comment", `e.type = 'comment.created' and e.issue_key is not null`, 0)
				requireHistoryCount(w, "the project document's comment", `e.type = 'comment.created' and e.artifact_id = '`+handbookID+`'`, 1)
			},
		},
		{
			// The role before the first retirement is that retirement's, by seq, and null from it
			// on, whatever a later retirement or a rollback upload wrote.
			name: "retirements of an issue's document and of the project's",
			steps: []historyStep{
				seedDocuments,
				retiring(issueOwned(docsIssue), notesID, "plan.md", "plan", "12:00:00"),
				retiring(artifactOwned(handbookID), handbookID, "handbook.md", "guide", "12:00:00"),
				func(w world) { w.exec(`update artifacts set role = 'plan' where id = $1`, notesID) },
				retiring(artifactOwned(handbookID), handbookID, "handbook.md", "manual", "13:00:00"),
			},
			pins: []historyPin{
				roleAt("11:00:00", notesID, "plan"), roleAt("12:00:00", notesID, nil), roleAt("13:30:00", notesID, nil),
				roleAt("11:00:00", handbookID, "guide"), roleAt("12:30:00", handbookID, nil),
			},
		},
		{
			// The issue's arm reads the retirements of its issue by document: the plan's at 12:00
			// is the issue's first, and the verification document's first is its own at 14:00.
			name: "two documents of one issue retired at different times",
			steps: []historyStep{
				seedDocuments,
				seedVerification,
				retiring(issueOwned(docsIssue), notesID, "plan.md", "plan", "12:00:00"),
				retiring(issueOwned(docsIssue), verificationID, "verification.md", "verification", "14:00:00"),
			},
			pins: []historyPin{
				roleAt("13:00:00", verificationID, "verification"), roleAt("13:00:00", notesID, nil),
				roleAt("14:00:00", verificationID, nil),
			},
		},
		{
			// The retirement that began at 13:00 commits first, so it is the document's first by
			// seq, though the one that began at 12:30 has the earlier created_at.
			name: "two retirements of a document whose later one began first",
			steps: []historyStep{
				seedDocuments,
				retiring(artifactOwned(handbookID), handbookID, "handbook.md", "guide", "13:00:00"),
				retiring(artifactOwned(handbookID), handbookID, "handbook.md", "manual", "12:30:00"),
			},
			pins: []historyPin{roleAt("12:00:00", handbookID, "guide"), roleAt("12:45:00", handbookID, "guide"), roleAt("13:00:00", handbookID, nil)},
		},
	}
}

// artifactsRules are the rules of the artifacts shadow that read a source other than the events
// or hide a state at every cut, each source set after the fill, where the history reader still
// reads it live.
func artifactsRules() []historyRuleRow {
	nothing := func(world) {}
	seedRenamed := func(w world) {
		seedDocuments(w)
		renameDocument(w, issueOwned(docsIssue), notesArtifact("plan-b.md"), "plan.md", docsClock("10:00:00"))
	}
	return []historyRuleRow{
		{
			name: "the row gate on created_at",
			seed: seedRenamed, cut: "2026-11-10T09:30:00Z",
			read: `select count(*)::text from artifacts where id = $1`, args: []any{notesID},
			variants: []historyRuleVariant{
				{name: "made before the cut", vary: func(w world) {
					w.exec(`update artifacts set created_at = '2026-11-10T09:00:00Z' where id = $1`, notesID)
				}, want: "1"},
				{name: "made after the cut", vary: func(w world) {
					w.exec(`update artifacts set created_at = '2026-11-10T09:45:00Z' where id = $1`, notesID)
				}, want: "0"},
			},
		},
		{
			name: "a document removed since is in no shadow",
			seed: func(w world) {
				seedDocuments(w)
				seedDraft(w)
				renameDocument(w, issueOwned(docsIssue), draftArtifact("draft-b.md"), "draft.md", docsClock("10:00:00"))
			},
			cut:  "2026-11-10T10:30:00Z",
			read: `select count(*)::text from artifacts where id = $1`, args: []any{draftID},
			variants: []historyRuleVariant{
				{name: "kept", vary: nothing, want: "1"},
				{name: "removed", vary: func(w world) { w.exec(`delete from artifacts where id = $1`, draftID) }, want: "0"},
			},
		},
		{
			name: "the name is the row's with no rename after the cut",
			seed: seedRenamed, cut: "2026-11-10T11:00:00Z",
			read: `select name from artifacts where id = $1`, args: []any{notesID},
			variants: []historyRuleVariant{
				{name: "as the rename left it", vary: nothing, want: "plan-b.md"},
				{name: "changed with no event", vary: func(w world) {
					w.exec(`update artifacts set name = 'plan-by-hand.md' where id = $1`, notesID)
				}, want: "plan-by-hand.md"},
			},
		},
		{
			name: "every column no event records is the row's",
			seed: seedDocuments, cut: "2026-11-10T11:00:00Z",
			read: `select concat_ws('|', slug, kind, is_primary::text, created_by->>'id', project_key, ref_key, coalesce(session_id, '-'))
				from artifacts where id = $1`,
			args: []any{notesID},
			variants: []historyRuleVariant{
				{name: "as written", vary: nothing, want: "plan-md|doc|false|alice|DOCS|DOCS-1/plan-md|-"},
				{name: "changed with no event", vary: func(w world) {
					w.exec(`update artifacts set slug = 'plan-kept', is_primary = true, created_by = '{"kind":"user","id":"bob"}' where id = $1`, notesID)
				}, want: "plan-kept|doc|true|bob|DOCS|DOCS-1/plan-kept|-"},
			},
		},
		{
			name: "the role of a document never retired is the row's",
			seed: seedDocuments, cut: "2026-11-10T11:00:00Z",
			read: `select role from artifacts where id = $1`, args: []any{notesID},
			variants: []historyRuleVariant{
				{name: "plan", vary: nothing, want: "plan"},
				{name: "none", vary: func(w world) { w.exec(`update artifacts set role = null where id = $1`, notesID) }, want: nil},
			},
		},
		{
			name: "the role is null at and after the first retirement",
			seed: func(w world) {
				seedDocuments(w)
				retireDocument(w, issueOwned(docsIssue), notesID, "plan.md", "plan", docsClock("12:00:00"))
			},
			cut:  "2026-11-10T12:30:00Z",
			read: `select role from artifacts where id = $1`, args: []any{notesID},
			variants: []historyRuleVariant{
				{name: "first retired before the cut", vary: nothing, want: nil},
				{name: "first retired after the cut", vary: func(w world) {
					w.exec(`update artifact_retirements set retired_at = '2026-11-10T13:00:00Z', last_retired_at = '2026-11-10T13:00:00Z' where artifact_id = $1`, notesID)
				}, want: "plan"},
			},
		},
		{
			name: "the role stays null after the first retirement whatever the row holds",
			seed: func(w world) {
				seedDocuments(w)
				retireDocument(w, issueOwned(docsIssue), notesID, "plan.md", "plan", docsClock("12:00:00"))
			},
			cut:  "2026-11-10T12:30:00Z",
			read: `select role from artifacts where id = $1`, args: []any{notesID},
			variants: []historyRuleVariant{
				{name: "the row's role cleared by the retirement", vary: nothing, want: nil},
				{name: "the row's role set again by a rollback upload", vary: func(w world) {
					w.exec(`update artifacts set role = 'plan' where id = $1`, notesID)
				}, want: nil},
			},
		},
		{
			name: "kind and the owner columns are the row's",
			seed: seedDocuments, cut: "2026-11-10T11:00:00Z",
			read: `select string_agg(concat_ws('|', coalesce(issue_key, '-'), coalesce(project_key, '-'), coalesce(session_id, '-'), kind, ref_key), ';' order by id)
				from artifacts where id in ($1, $2)`,
			args: []any{notesID, handbookID},
			variants: []historyRuleVariant{
				{name: "as written", vary: nothing, want: "DOCS-1|DOCS|-|doc|DOCS-1/plan-md;-|DOCS|-|doc|DOCS/handbook"},
				{name: "the project's document's kind changed", vary: func(w world) {
					w.exec(`update artifacts set kind = 'file' where id = $1`, handbookID)
				}, want: "DOCS-1|DOCS|-|doc|DOCS-1/plan-md;-|DOCS|-|file|DOCS/handbook"},
				{name: "the project's document moved to another project", vary: func(w world) {
					w.exec(`insert into projects (key, name, default_assignee, created_at) values ('DOCS2', 'DOCS2', 'carol', '2026-11-10T08:00:00Z')`)
					w.exec(`update artifacts set project_key = 'DOCS2' where id = $1`, handbookID)
				}, want: "DOCS-1|DOCS|-|doc|DOCS-1/plan-md;-|DOCS2|-|doc|DOCS2/handbook"},
				{name: "the project's document made an agent's", vary: func(w world) {
					w.exec(`update artifacts set project_key = null, session_id = 's1' where id = $1`, handbookID)
				}, want: "DOCS-1|DOCS|-|doc|DOCS-1/plan-md;-|-|s1|doc|agent/s1/handbook"},
				{name: "the issue's document moved to another issue", vary: func(w world) {
					w.insertIssue(newIssue("DOCS-2", docsProject, 2, "More documents", docsClock("08:00:00")))
					w.exec(`update artifacts set issue_key = 'DOCS-2' where id = $1`, notesID)
				}, want: "DOCS-2|DOCS|-|doc|DOCS-2/plan-md;-|DOCS|-|doc|DOCS/handbook"},
			},
		},
	}
}
