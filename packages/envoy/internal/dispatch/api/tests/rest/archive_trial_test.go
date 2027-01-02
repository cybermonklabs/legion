//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestArchiveTrial(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "ARC", "Archive", apitest.TwoRequirements)
	requirement := "dispatch://" + issue.Key + "/spec#b-r1"
	link := "dispatch://" + issue.Key + "/spec"
	task := func(needs string) string {
		return "\n:::plan_task{#t2" + needs + "}\nThen this.\n:::\n"
	}
	needs := ` needs="dispatch://` + issue.Key + `/artifact/notes-md#b-t1"`
	head := apitest.PlanTaskServing("t1", requirement) + "\n" + apitest.CheckServing("k1", requirement) +
		"\n:::decision{#d1 shaped=\"" + requirement + "\"}\nOne region.\n:::\n"
	for _, text := range []string{
		"First words, see " + link + " here.\n\nSecond words stand alone.\n\n" + head + task(needs),
		"First words stand alone.\n\nSecond words, see " + link + " here.\n\n" + head + task(needs),
		"First words stand alone.\n\nSecond words stand alone.\n\n" + head + task(""),
		"First words stand alone.\n\nSecond words, see " + link + " here.\n\n" + head + task(needs),
	} {
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", text)
	}
	apitest.CreateReferenceAPIAsk(t, handler, issue.Key, "Is "+link+" right?")
	moved := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+link+" first.\n\nThen nothing.")
	gone := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+link+" once.")
	for id, body := range map[string]string{moved.ID: "See nothing.\n\nThen " + link + " last.", gone.ID: "See nothing."} {
		current := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+id, nil, "alice")
		etag := current.Header().Get("ETag")
		response := apitest.PutCommentBody(t, handler, id, []string{etag}, map[string]any{"body": body})
		if response.Code != http.StatusOK {
			t.Fatalf("edit %s with %q: %d %s", id, etag, response.Code, response.Body)
		}
	}
	for _, file := range []string{"archive-selects.sql", "further-values.sql"} {
		text, err := os.ReadFile(os.Getenv("ARCHIVE_DIR") + "/" + file)
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range strings.Split(string(text), "-- name: ")[1:] {
			name, statement, _ := strings.Cut(part, "\n")
			rows, err := database.Pool.Query(t.Context(), statement, pgx.QueryExecModeSimpleProtocol)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var lines []string
			var columns []string
			for _, field := range rows.FieldDescriptions() {
				columns = append(columns, field.Name)
			}
			for rows.Next() {
				values, err := rows.Values()
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, fmt.Sprint(values...))
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			t.Logf("== %s: %d rows\n%s\n%s", name, len(lines), strings.Join(columns, " | "), strings.Join(lines, "\n"))
		}
	}
}
