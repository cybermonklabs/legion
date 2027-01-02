//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestALateIndexPublishesTheMentionsNoReadCouldHaveListed(t *testing.T) {
	t.Parallel()
	for arm, kinds := range map[string][]string{
		"forms-drain":       {"new mention", "unrecorded version", "published link", "document to blocks", "second block", "unpublished link"},
		"block-index-drain": {"new mention", "unpublished link"},
	} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), DocumentClock: clocktest.Held()})
			service := deps.Docs.(*docs.Service)
			apitest.CreateReferenceAPIProject(t, handler, "CORE")
			apitest.CreateReferenceAPIProject(t, handler, "OPS")
			holder := apitest.CreateExcerptTargetIssue(t, handler, "OPS", "Late publication owner")
			owner := "/api/v1/issues/" + holder.Key
			cursor := int64(0)
			for number, kind := range kinds {
				t.Run(kind, func(t *testing.T) {
					ctx := t.Context()
					targetKey := fmt.Sprintf("CORE-%d", number+1)
					line := "Track " + targetKey + " closely."
					first := kind == "new mention" || kind == "unrecorded version"
					if !first {
						apitest.CreateExcerptTargetIssue(t, handler, "CORE", "Target "+kind)
					}
					name := fmt.Sprintf("late-%d.md", number)
					markdown := "# Notes\n\n" + line + "\n"
					if kind == "document to blocks" {
						markdown = "# Notes\n\nNo target yet.\n"
					}
					if first {
						markdown += "\n" + strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound)
					}
					document := apitest.UploadDocument(t, handler, owner, name, markdown).Artifact
					version := 1
					if first {
						apitest.CreateExcerptTargetIssue(t, handler, "CORE", "Target "+kind)
					} else {
						markdown = "# Notes\n\n" + line + "\n"
						if kind == "document to blocks" || kind == "second block" {
							markdown += "\nAnother mention of " + targetKey + ".\n"
						}
						markdown += "\n" + strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound)
						apitest.UploadDocument(t, handler, owner, name, markdown)
						version = 2
					}
					versionType := "artifact.version"
					if version == 1 {
						versionType = "artifact.created"
					}
					versionEvent := apitest.LatestArtifactEventID(t, database, holder.Key, versionType, document.ID, version)
					cause := versionEvent
					if kind == "unrecorded version" {
						apitest.LegionExec(t, database, `delete from events where id = $1`, versionEvent)
						cause = graphstore.NoEvent
					}
					if got := apitest.BlockIndexVersion(t, database, document.ID); got != nil {
						t.Fatalf("deployed 2,000-block bound indexed version %d", *got)
					}
					target := refs.Target{Kind: "issue", ID: targetKey}
					if kind == "unpublished link" {
						apitest.LegionExec(t, database, `update text_links set source_seq = null, source_event = null where from_kind = 'artifact' and from_id = $1`, document.ID)
					}
					before := apitest.StoredLinksTo(t, database, document.ID, target)
					if first {
						if len(before) != 0 {
							t.Fatalf("a target created after v already has document references: %+v", before)
						}
						if read := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://" + targetKey}, "kind": {"mentions"}}); len(read.Edges) != 0 {
							t.Fatalf("the mention was listed before the late pass: %+v", read.Edges)
						}
					} else if len(before) != 1 || (before[0].BlockID == "") != (kind == "document to blocks") || (before[0].SourceSeq == 0) != (kind == "unpublished link") {
						t.Fatalf("before the late pass the document holds the links %+v to %s, want the one that the case %q starts from", before, targetKey, kind)
					}
					marker := apitest.UploadDocument(t, handler, owner, fmt.Sprintf("cursor-%d.md", number), "Read "+holder.Key+".\n").Artifact
					read := apitest.WholeSinceRead(t, "reader acquires its cursor", handler, func(bounded http.Handler) model.GraphReferences {
						return apitest.GraphEdges(t, bounded, url.Values{"from": {"dispatch://" + holder.Key + "/artifact/" + marker.Slug}, "kind": {"mentions"}, "since": {strconv.FormatInt(cursor, 10)}})
					}, func(answer model.GraphReferences) bool {
						return len(answer.Edges) == 1 && answer.Edges[0].SourceSeq != nil
					})
					cursor = *read.Edges[0].SourceSeq
					if cursor < versionEvent {
						t.Fatalf("reader cursor %d is below version event %d", cursor, versionEvent)
					}
					var head int64
					if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&head); err != nil || head != cursor {
						t.Fatalf("cursor %d does not cover all preceding fixture events: head %d, %v", cursor, head, err)
					}
					if arm == "forms-drain" {
						tick, err := service.ReconcileRefsForms(ctx, refs.RefsFormsOwed, refs.Owed{}, apitest.ZeroFormsMemo(service.ReconcileRefsForms))
						if err != nil || tick.Documents < 1 {
							t.Fatalf("forms pass = %+v, %v", tick, err)
						}
					} else {
						tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
						if err != nil || tick.Documents < 1 {
							t.Fatalf("block-index pass = %+v, %v", tick, err)
						}
					}
					want := 1
					if kind == "published link" || kind == "document to blocks" {
						want = 0
					}
					after := publicationWholeRead(t, handler, "v1", targetKey, cursor, want)
					publicationWholeRead(t, handler, "v2", targetKey, cursor, want)
					if want == 1 && (after.Edges[0].SourceSeq == nil || *after.Edges[0].SourceSeq <= cursor) {
						t.Fatalf("new mention has no publication above %d: %+v", cursor, after.Edges[0])
					}
					full := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://" + targetKey}, "kind": {"mentions"}})
					if len(full.Edges) < 1 {
						t.Fatal("full read lost the mention")
					}
					var publicationID int64
					var payload model.ReferencesPublishedEventPayload
					var issue, artifact, project *string
					var notify bool
					var actor model.Actor
					if err := database.Pool.QueryRow(ctx, `select id, payload, issue_key, artifact_id::text, project_key, notify, actor from events where type = 'references.published' and payload->>'artifact_id' = $1 order by id desc limit 1`, document.ID).Scan(&publicationID, &payload, &issue, &artifact, &project, &notify, &actor); err != nil {
						t.Fatalf("read late pass publication: %v", err)
					}
					if issue != nil || artifact != nil || project != nil || notify || actor.Kind != "system" || actor.ID != "block-index" || publicationID <= cursor || payload.ArtifactID != document.ID || payload.Version != version {
						t.Fatalf("invalid publication %d: %+v owner %v/%v/%v actor %+v notify %t", publicationID, payload, issue, artifact, project, actor, notify)
					}
					// The first batch of the second block case publishes the mention that is new, and the last batch of each
					// case says that the index is complete.
					wantPublications := 1
					if kind == "second block" {
						wantPublications = 2
					}
					publications := publicationTransactions(t, database, document.ID)
					if len(publications) != wantPublications {
						t.Fatalf("late pass appended the publication events %v for its fresh document, want %d", publications, wantPublications)
					}
					if kind == "unrecorded version" {
						if payload.VersionEventID != nil {
							t.Fatalf("unrecorded version payload has event %d", *payload.VersionEventID)
						}
					} else if payload.VersionEventID == nil || *payload.VersionEventID != versionEvent {
						t.Fatalf("payload version event = %v, want %d", payload.VersionEventID, versionEvent)
					}
					var versionAt time.Time
					if err := database.Pool.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1 and number = $2`, document.ID, version).Scan(&versionAt); err != nil {
						t.Fatal(err)
					}
					links := apitest.StoredLinksTo(t, database, document.ID, target)
					if len(links) != len(full.Edges) {
						t.Fatalf("the document holds the links %+v for %d full-read mentions", links, len(full.Edges))
					}
					oldest := slices.MinFunc(links, func(a, b apitest.StoredLink) int { return a.CreatedAt.Compare(b.CreatedAt) })
					if !first && !oldest.CreatedAt.Equal(before[0].CreatedAt) {
						t.Fatalf("the late pass moved the date of the document's oldest link from %s to %s", before[0].CreatedAt, oldest.CreatedAt)
					}
					if kind == "published link" && !slices.Equal(links, before) {
						t.Fatalf("the late pass wrote the published link again: %+v, had %+v", links, before)
					}
					if kind == "second block" && !slices.Contains(links, before[0]) {
						t.Fatalf("the late pass wrote the link of the first block again: %+v, had %+v", links, before[0])
					}
					newMentions := 0
					for _, link := range links {
						if link.BlockID == "" || link.Kind != "mentions" || link.SourceSeq == 0 {
							t.Errorf("the late pass left the link %+v, want a published mention of a block", link)
							continue
						}
						publicationTransaction, publishedLate := publications[link.SourceSeq]
						if publishedLate && link.Transaction != publicationTransaction {
							t.Errorf("block %s link transaction %s differs from publication transaction %s", link.BlockID, link.Transaction, publicationTransaction)
						}
						switch kind {
						case "published link":
						case "document to blocks":
							if link.SourceSeq != before[0].SourceSeq || link.SourceEvent != before[0].SourceEvent {
								t.Errorf("moved block has cause %d publication %d, want the document's %d/%d", link.SourceEvent, link.SourceSeq, before[0].SourceEvent, before[0].SourceSeq)
							}
						case "second block":
							if publishedLate {
								newMentions++
								if link.SourceEvent != cause {
									t.Errorf("block %s link = cause %d, want %d", link.BlockID, link.SourceEvent, cause)
								}
							}
						default:
							if link.SourceSeq != publicationID || link.SourceEvent != cause {
								t.Errorf("block %s link = cause %d publication %d, want %d/%d", link.BlockID, link.SourceEvent, link.SourceSeq, cause, publicationID)
							}
						}
						if first && (link.CreatedVersion != version || !link.CreatedAt.Equal(versionAt)) {
							t.Errorf("new block provenance = %d/%s, want %d/%s", link.CreatedVersion, link.CreatedAt, version, versionAt)
						}
					}
					if kind == "second block" && newMentions != 1 {
						t.Fatalf("late pass published %d mentions of the second block case, want its new one", newMentions)
					}
					if want == 1 {
						cursor = *after.Edges[0].SourceSeq
					}
				})
			}
		})
	}
}

// A late index that leaves no link of the document without a source_seq has no mention to publish.
// It appends its one references.published event, since an open page loads the document's reads
// again at it, and moves no mention to it: every link of the document keeps the source_seq it
// held. Two versions show it: one whose every mention an earlier write already published, and one
// that mentions nothing. A second pass, which finds nothing owed, appends none.
func TestALateIndexThatLeavesNoMentionUnpublishedAppendsOneEventThatMovesNone(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"forms-drain", "block-index-drain"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), DocumentClock: clocktest.Held()})
			service := deps.Docs.(*docs.Service)
			apitest.CreateReferenceAPIProject(t, handler, "CORE")
			apitest.CreateReferenceAPIProject(t, handler, "OPS")
			holder := apitest.CreateExcerptTargetIssue(t, handler, "OPS", "Quiet late index owner")
			owner := "/api/v1/issues/" + holder.Key
			items := "\n" + strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound)
			for number, kind := range []string{"every mention published", "no mention"} {
				t.Run(kind, func(t *testing.T) {
					ctx := t.Context()
					name := fmt.Sprintf("quiet-%d.md", number)
					var document string
					version := 1
					if kind == "every mention published" {
						target := apitest.CreateExcerptTargetIssue(t, handler, "CORE", "Target "+kind)
						notes := "# Notes\n\nTrack " + target.Key + " closely.\n"
						document = apitest.UploadDocument(t, handler, owner, name, notes).Artifact.ID
						apitest.UploadDocument(t, handler, owner, name, notes+items)
						version = 2
					} else {
						document = apitest.UploadDocument(t, handler, owner, name, "# Notes\n\nNo target here.\n"+items).Artifact.ID
					}
					if got := apitest.BlockIndexVersion(t, database, document); got != nil {
						t.Fatalf("the write indexed the %d-item version at %d, want it left to the late pass", apitest.ItemsOverTheBlockBound, *got)
					}
					before := referencePositions(t, database, document)
					blockLinks := 0
					for row, seq := range before {
						if seq == nil {
							t.Fatalf("before the late pass %s holds %s with no source_seq, so this test proves nothing", document, row)
						}
						if strings.HasPrefix(row, "block ") {
							blockLinks++
						}
					}
					if kind == "every mention published" && blockLinks == 0 {
						t.Fatalf("before the late pass %s holds the links %v, want its published mention at a block", document, before)
					}
					if kind == "no mention" && len(before) != 0 {
						t.Fatalf("before the late pass %s holds the links %v, want none", document, before)
					}
					head := apitest.EventHead(t, database)
					if arm == "forms-drain" {
						tick, err := service.ReconcileRefsForms(ctx, refs.RefsFormsOwed, refs.Owed{}, apitest.ZeroFormsMemo(service.ReconcileRefsForms))
						if err != nil || tick.Documents < 1 {
							t.Fatalf("forms pass = %+v, %v", tick, err)
						}
					} else {
						tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
						if err != nil || tick.Documents < 1 {
							t.Fatalf("block-index pass = %+v, %v", tick, err)
						}
					}
					if _, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
						t.Fatalf("a pass over a document that owes nothing: %v", err)
					}
					appended := eventsNamed(t, database, `select id, type from events where id > $1 order by id`, head)
					published := eventsNamed(t, database, `select id, type from events where type = 'references.published' and payload->>'artifact_id' = $1 order by id`, document)
					if len(appended) != 1 || !slices.Equal(appended, published) {
						t.Fatalf("the late pass of %s and the one after it appended %v, and the document has the references.published events %v, want one event and the same one",
							document, appended, published)
					}
					apitest.RequireIndexedAt(t, database, document, version)
					var owed bool
					if err := database.Pool.QueryRow(ctx, `
						select b.version is null or `+refs.OwedMarkListed("b", "$2::integer")+`
						from document_block_versions b where b.artifact_id = $1
					`, document, refs.BlockIndexMarkingRule).Scan(&owed); err != nil || owed {
						t.Fatalf("after the late pass %s still owes a block index: %t, %v", document, owed, err)
					}
					after := referencePositions(t, database, document)
					for row, seq := range before {
						if held := after[row]; held == nil || *held != *seq {
							t.Errorf("the late pass moved %s of %s from source_seq %d to %v, want it kept", row, document, *seq, positionText(held))
						}
					}
					for row, seq := range after {
						if seq == nil {
							t.Errorf("the late pass left %s of %s with no source_seq, which it would have had to publish", row, document)
						}
					}
				})
			}
		})
	}
}

func referencePositions(t *testing.T, database *store.Store, artifactID string) map[string]*int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select case when block_id = '' then 'whole text ' else 'block ' || block_id || ' ' end || kind || ' ' || to_kind || ':' || to_id, source_seq
		from text_links where from_kind = 'artifact' and from_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the links of %s: %v", artifactID, err)
	}
	defer rows.Close()
	positions := map[string]*int64{}
	for rows.Next() {
		var row string
		var seq *int64
		if err := rows.Scan(&row, &seq); err != nil {
			t.Fatalf("scan a link of %s: %v", artifactID, err)
		}
		positions[row] = seq
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the links of %s: %v", artifactID, err)
	}
	return positions
}

// publicationTransactions holds the transaction of each references.published event of the document.
func publicationTransactions(t *testing.T, database *store.Store, artifactID string) map[int64]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(),
		`select id, xmin::text from events where type = 'references.published' and payload->>'artifact_id' = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the publication events of %s: %v", artifactID, err)
	}
	transactions := map[int64]string{}
	var id int64
	var transaction string
	if _, err := pgx.ForEachRow(rows, []any{&id, &transaction}, func() error {
		transactions[id] = transaction
		return nil
	}); err != nil {
		t.Fatalf("read the publication events of %s: %v", artifactID, err)
	}
	return transactions
}

func positionText(seq *int64) string {
	if seq == nil {
		return "null"
	}
	return strconv.FormatInt(*seq, 10)
}

func eventsNamed(t *testing.T, database *store.Store, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read the events (%s): %v", query, err)
	}
	defer rows.Close()
	var named []string
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatalf("scan an event (%s): %v", query, err)
		}
		named = append(named, fmt.Sprintf("event %d (%s)", id, kind))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events (%s): %v", query, err)
	}
	return named
}

func publicationWholeRead(t *testing.T, handler http.Handler, version, target string, cursor int64, want int) model.GraphReferences {
	t.Helper()
	return apitest.WholeSinceRead(t, fmt.Sprintf("%s reader's next whole since=%d read of %s wants %d mentions", version, cursor, target, want), handler, func(bounded http.Handler) model.GraphReferences {
		query := url.Values{"to": {"dispatch://" + target}, "kind": {"mentions"}}
		if version == "v1" {
			query.Set("since", strconv.FormatInt(cursor, 10))
			return apitest.GraphEdges(t, bounded, query)
		}
		query.Set("after", strconv.FormatInt(cursor, 10))
		response := apitest.DispatchRequest(t, bounded, http.MethodGet, "/api/v2/references?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("v2 references = %d %s", response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[struct {
			Items []model.GraphEdge `json:"items"`
			Node  model.GraphNode   `json:"node"`
		}](t, response)
		return model.GraphReferences{Node: answer.Node, Edges: answer.Items}
	}, func(answer model.GraphReferences) bool { return len(answer.Edges) == want })
}
