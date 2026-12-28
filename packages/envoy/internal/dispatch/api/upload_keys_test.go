package api

import (
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryRowOfAnUploadHoldsTheKeysThatItsSourcesGive uploads a file of a conversation, a file of a project and a
// document of a project through both API versions, each by one person and then by another, and makes the rows that the
// server makes from their text. A conversation refuses a document, and no table holds the text of its file but
// artifact_versions. The control takes the step away that gives the file its newest writer's keys.
func TestEveryRowOfAnUploadHoldsTheKeysThatItsSourcesGive(t *testing.T) {
	t.Parallel()
	const conversation = "a file of a conversation"
	type upload struct {
		kind, owner, name string
		word              string   // a word of the text that no other upload holds
		text              []string // tables that hold the text
		rows              []string // further tables that hold a row of the upload
	}
	uploads := []upload{
		{conversation, "/agents/" + agentSession, "notes.txt", "quokka", []string{"artifact_versions"},
			[]string{"artifact_version_counts", "artifacts", "question_document_revisions", "question_version_revisions"}},
		{"a file of a project", "/projects/" + brokerTestProject, "data.txt", "numbat", []string{"artifact_versions", "file_text"},
			[]string{"artifact_version_counts", "artifacts", "events"}},
		{"a document of a project", "/projects/" + brokerTestProject, "design.md", "wombat",
			[]string{"artifact_versions", "asks", "document_blocks", "document_search", "embeddings", "search_items"},
			[]string{"artifact_version_counts", "artifacts", "events"}},
	}
	for _, passes := range []bool{true, false} {
		t.Run(map[bool]string{true: "a version passes its keys", false: "a version passes nothing"}[passes], func(t *testing.T) {
			t.Parallel()
			embedder := &fakeEmbedder{}
			rig := newPrivateProjectRig(t, testServerOptions{embedder: embedder})
			seedMember(t, rig.database, rig.deps, "bob", "full", "")
			service, ok := documentServiceOf(rig.deps.Docs)
			if !ok {
				t.Fatalf("the document service is a %T, want *docs.Service", rig.deps.Docs)
			}
			if !passes {
				seedExec(t, rig.database, "make a version's insert pass nothing", store.WithoutInsertStepForTest("artifact_versions"))
			}
			ids := map[string][]string{}
			for round, person := range []string{"alice", "bob"} {
				for _, sent := range uploads {
					if !passes && sent.kind != conversation {
						continue
					}
					for index, version := range []string{"v1", "v2"} {
						target, name := "/api/"+version+sent.owner+"/artifacts", version+"-"+sent.name
						text := person + " saw a " + sent.word + ".\n"
						var response *httptest.ResponseRecorder
						if strings.HasSuffix(sent.name, ".md") {
							body := map[string]any{"name": name, "content": "# Design\n\n" + text + "\n" + askBlockMarkdown("where", "Where does the "+sent.word+" dig?")}
							if round != 0 {
								body["precondition"] = uploadBase(t, rig.handler, ids[sent.kind][index])
							}
							response = dispatchRequest(t, rig.handler, http.MethodPost, target, body, person)
						} else {
							response = multipartRequest(t, rig.handler, target, map[string]string{"name": name}, name, "text/plain", []byte(text), person)
						}
						requireTaken(t, "upload "+name+" as "+person, response, http.StatusCreated)
						stored := decodeBody[struct {
							Artifact struct{ ID string }
							Version  struct{ Number int }
						}](t, response)
						if round == 0 {
							ids[sent.kind] = append(ids[sent.kind], stored.Artifact.ID)
						} else if stored.Artifact.ID != ids[sent.kind][index] || stored.Version.Number < 2 {
							t.Fatalf("%s's upload of %s is version %d of %s, want a later version of %s", person, name, stored.Version.Number, stored.Artifact.ID, ids[sent.kind][index])
						}
					}
				}
				awaitSettledDocuments(t, rig.database)
				drainBlockIndexes(t, rig.database, service)
				windowOwedOwners(t, rig.deps)
				windowOwedItems(t, rig.database)
				processAllPending(t, rig.database, embedder)
				drainSearchItems(t, t.Context(), rig.database)
				refreshTermStatsPass(t, rig.database, brokerTestProject)
				for owed := true; owed; {
					documents, full, err := service.ReconcileReferenceExcerpts(t.Context())
					if err != nil {
						t.Fatalf("reconcile the reference excerpts: %v", err)
					}
					owed = documents != 0 || full
				}
			}
			if !passes {
				found, err := rig.database.MisKeyedRowsForTest(t.Context(), store.KeyedTablesForTest()...)
				if err != nil || !slices.ContainsFunc(found, func(rows string) bool { return strings.HasPrefix(rows, "artifacts holds 2 rows ") }) {
					t.Errorf("the check of every table reports %q (%v), want both files that kept Alice's keys", found, err)
				}
				return
			}
			storetest.RequireExpectedKeys(t, rig.database)
			for _, sent := range uploads {
				text := keyedTablesHolding(t, rig.database, sent.word, hex.EncodeToString([]byte(sent.word)))
				rows := keyedTablesHolding(t, rig.database, ids[sent.kind]...)
				t.Logf("%s: its text is in %v, and rows of it in %v", sent.kind, text, rows)
				for _, table := range sent.text {
					if !slices.Contains(text, table) {
						t.Errorf("%s holds no text of %s", table, sent.kind)
					}
				}
				for _, table := range sent.rows {
					if !slices.Contains(rows, table) {
						t.Errorf("%s holds no row of %s", table, sent.kind)
					}
				}
				if sent.kind == conversation && !slices.Equal(text, sent.text) {
					t.Errorf("the text of %s is in %v, want %v alone", sent.kind, text, sent.text)
				}
			}
		})
	}
}

func keyedTablesHolding(t *testing.T, database *store.Store, parts ...string) []string {
	t.Helper()
	patterns := make([]string, len(parts))
	for index, part := range parts {
		patterns[index] = "%" + part + "%"
	}
	return slices.DeleteFunc(store.KeyedTablesForTest(), func(table string) bool {
		var holds bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from `+pgx.Identifier{"public", table}.Sanitize()+
			` t where to_jsonb(t)::text like any($1::text[]))`, patterns).Scan(&holds); err != nil {
			t.Fatalf("look for the upload in %s: %v", table, err)
		}
		return !holds
	})
}
