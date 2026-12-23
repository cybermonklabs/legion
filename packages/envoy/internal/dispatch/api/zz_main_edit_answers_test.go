package api

// INFRA-7437 throwaway, never committed: main's answer to the two edits of the head's row
// TestJobRowAnEditPastTheHoldBoundWithNoReadableRendering, each sent through the edits route as a
// client sends it, into a document uploaded as `Planted.\n\nsee [x](https://u.test "a")\n` whose room
// a browser peer holds open: the status, the code and the error the route served, the document's
// versions before and after, and the latest version's markdown, by the row's name, as JSON to the
// file ZZ_MAIN_EDIT_ANSWERS names (zz_mainholds.sh), which the head's row reads through
// SPELLINGJOB_MAIN_EDIT_ANSWERS.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// zzEditAnswer is main's whole answer to one edit.
type zzEditAnswer struct {
	Status         int    `json:"status"`
	Code           string `json:"code"`
	Error          string `json:"error"`
	VersionsBefore int    `json:"versions_before"`
	VersionsAfter  int    `json:"versions_after"`
	Stored         string `json:"stored"`
}

func TestZZMainEditAnswers(t *testing.T) {
	out := os.Getenv("ZZ_MAIN_EDIT_ANSWERS")
	if out == "" {
		t.Fatal("ZZ_MAIN_EDIT_ANSWERS names no file to write main's answers to")
	}
	answers := map[string]zzEditAnswer{}
	for _, row := range []struct{ name, title string }{
		{name: "readable", title: "a&#10;b"},
		{name: "misread", title: "a&#10;# b"},
	} {
		handler, service, issue := zzServer(t)
		artifact := uploadIssueDocument(t, handler, issue.Key, "planted.md", "Planted.\n\nsee [x](https://u.test \"a\")\n")
		peer := connectBrowserPeer(t, service, artifact.ID)
		testcleanup.Add(t, peer.close)
		zzIdle(t, service)
		answer := zzEditAnswer{VersionsBefore: len(documentVersions(t, handler, artifact.ID))}
		response := editDocument(t, handler, artifact.ID, map[string]any{"ops": []map[string]any{{
			"op": "replace", "find": `[x](https://u.test "a")`, "with": `[x](https://u.test "` + row.title + `")`,
		}}})
		zzIdle(t, service)
		answer.Status = response.Code
		if response.Code != http.StatusOK {
			body := decodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			answer.Code, answer.Error = body.Code, body.Error
		}
		versions := documentVersions(t, handler, artifact.ID)
		answer.VersionsAfter = len(versions)
		answer.Stored = versionMarkdown(t, handler, artifact.ID, versions[len(versions)-1].Number)
		answers[row.name] = answer
		fmt.Printf("ZZMAIN edit-answer row=%s status=%d code=%q error=%q versions_before=%d versions_after=%d stored=%q\n",
			row.name, answer.Status, answer.Code, answer.Error, answer.VersionsBefore, answer.VersionsAfter, answer.Stored)
	}
	encoded, err := json.MarshalIndent(answers, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
}
