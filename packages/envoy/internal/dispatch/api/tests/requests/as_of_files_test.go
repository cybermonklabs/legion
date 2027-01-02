//go:build testhooks

package requests_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type pastReads struct {
	rig           *testserver.AsOfRig
	person, token apitest.AsOfReader
	cut           asof.Cut
}

func cutThenWrite(t *testing.T, rig *testserver.AsOfRig, write func()) pastReads {
	t.Helper()
	rig.Settle(t)
	reads := pastReads{rig: rig, cut: rig.Cut(t)}
	apitest.AwaitDatabasePast(t, rig.Database, reads.cut.Time())
	write()
	rig.Settle(t)
	reads.token = rig.CutCaller(t, reads.cut)
	for _, caller := range rig.Callers(t) {
		if caller.Login == reads.token.Login {
			reads.person = caller
			return reads
		}
	}
	t.Fatalf("no caller names %s, the person that the cut token names", reads.token.Login)
	return reads
}

func (r pastReads) now(t *testing.T, target string) apitest.AsOfAnswer {
	t.Helper()
	return r.rig.Read(t, r.person, target, false)
}

func (r pastReads) asOf(t *testing.T, target string) apitest.AsOfAnswer {
	t.Helper()
	return r.rig.Read(t, r.person, testserver.WithAsOf(t, target, r.cut), false)
}

func (r pastReads) requireTokenReadsAlike(t *testing.T, target string) {
	t.Helper()
	want := r.asOf(t, target)
	requireSameAnswer(t, "GET "+target+" with a token of that time", r.rig.Read(t, r.token, target, false), want,
		"Content-Type", "Content-Disposition", "ETag", contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader)
	if want.Status == http.StatusOK && want.Header.Get(contracts.DispatchAsOfHeader) != r.cut.String() {
		t.Errorf("GET %s with as_of names the time %q, want %s", target, want.Header.Get(contracts.DispatchAsOfHeader), r.cut)
	}
}

func requireSameAnswer(t *testing.T, what string, got, want apitest.AsOfAnswer, headers ...string) {
	t.Helper()
	if got.Status != want.Status || string(got.Body) != string(want.Body) {
		t.Errorf("%s answers %d %s, want %d %s", what, got.Status, apitest.AbbreviateAnswer(got.Body), want.Status, apitest.AbbreviateAnswer(want.Body))
	}
	for _, header := range headers {
		if got.Header.Get(header) != want.Header.Get(header) {
			t.Errorf("%s answers the %s %q, want %q", what, header, got.Header.Get(header), want.Header.Get(header))
		}
	}
}

func requireAnswered(t *testing.T, what string, answer apitest.AsOfAnswer, want string) {
	t.Helper()
	got := "200"
	if answer.Status != http.StatusOK {
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(answer.Body, &refusal)
		got = fmt.Sprintf("%d %s", answer.Status, refusal.Code)
	}
	if got != want {
		t.Errorf("%s answers %s, want %s: %s", what, got, want, apitest.AbbreviateAnswer(answer.Body))
	}
}

func sendFile(t *testing.T, handler http.Handler, owner, name, contentType, content string) model.Artifact {
	t.Helper()
	response := apitest.MultipartRequest(t, handler, owner+"/artifacts", map[string]string{"name": name}, name, contentType, []byte(content), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.UploadedArtifact](t, response).Artifact
}

func TestAVersionAtAPastTimeIsTheOneThatTheOldRouteAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	handler, database := rig.Handler, rig.Database
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": apitest.AsOfProject, "name": "Versions of a past time"}, "alice")
	owner := "/api/v1/issues/" + apitest.AsOfIssue(t, handler, map[string]any{"project": apitest.AsOfProject, "title": "Versions of a past time", "spec": "The spec.\n"}).Key
	write := func(name, text string) string {
		return apitest.AsOfUpload(t, handler, owner, name, "# "+name+"\n\n"+text+"\n").ID
	}
	picture := string(apitest.PngBytes("first"))

	write("notes.md", "The first version.")
	notes := write("notes.md", "The second version.")
	retiredBefore, retiredSince := write("retired-before.md", "Retired before."), write("retired-since.md", "Retired since.")
	deletedBefore, deletedSince := write("deleted-before.md", "Deleted before."), write("deleted-since.md", "Deleted since.")
	diagram := sendFile(t, handler, owner, "diagram.png", "image/png", picture).ID
	rig.Settle(t)
	apitest.RetireTestDocument(t, database, retiredBefore)
	apitest.MarkDeleted(t, database, deletedBefore, 1)
	var madeSince string
	reads := cutThenWrite(t, rig, func() {
		write("notes.md", "The third version.")
		sendFile(t, handler, owner, "diagram.png", "image/png", string(apitest.PngBytes("second")))
		madeSince = write("made-since.md", "Made since.")
		rig.Settle(t)
		apitest.RetireTestDocument(t, database, retiredSince)
		apitest.MarkDeleted(t, database, deletedSince, 1)
	})

	const versionMissing, oldVersionMissing = "404 VERSION_NOT_FOUND", "404 NOT_FOUND"
	for _, read := range []struct{ name, version, now, then, oldThen string }{
		{"a version of a document", notes + "/versions/2", "200", "200", "200"},
		{"a version of a document, downloaded", notes + "/versions/2?download=true", "200", "200", "200"},
		{"a version of a picture", diagram + "/versions/1", "200", "200", "200"},
		{"a version of a picture, downloaded", diagram + "/versions/1?download=true", "200", "200", "200"},
		{"a version of a document made since", notes + "/versions/3", "200", versionMissing, oldVersionMissing},
		{"a version of a picture made since", diagram + "/versions/2", "200", versionMissing, oldVersionMissing},
		{"a version that was never made", notes + "/versions/99", versionMissing, versionMissing, oldVersionMissing},
		{"a document retired before", retiredBefore + "/versions/1", "200", "200", "200"},
		{"a document retired since", retiredSince + "/versions/1", "200", "200", "200"},
		{"a document deleted before", deletedBefore + "/versions/1", "410 ARTIFACT_DELETED", "410 ARTIFACT_DELETED", "410 ARTIFACT_DELETED"},
		{"a document deleted since", deletedSince + "/versions/1", "410 ARTIFACT_DELETED", "200", "200"},
		{"a document made since", madeSince + "/versions/1", "200", "404 ARTIFACT_NOT_FOUND", "404 ARTIFACT_NOT_FOUND"},
	} {
		t.Run(read.name, func(t *testing.T) {
			target := "/api/v2/artifacts/" + read.version
			requireAnswered(t, "GET "+target, reads.now(t, target), read.now)
			then, old := reads.asOf(t, target), reads.asOf(t, "/api/v1/artifacts/"+read.version)
			requireAnswered(t, "GET "+target+" with as_of", then, read.then)
			requireAnswered(t, "the old route with as_of", old, read.oldThen)
			if read.then == "200" {
				requireSameAnswer(t, "GET "+target+" with as_of, beside the old route,", then, old, "Content-Type", "Content-Disposition")
			}
			reads.requireTokenReadsAlike(t, target)
		})
	}
	if answer := reads.asOf(t, "/api/v2/artifacts/"+diagram+"/versions/1"); string(answer.Body) != picture || answer.Header.Get("Content-Type") != "image/png" {
		t.Errorf("the picture at the past time is %q of type %q, want the bytes first sent as image/png", answer.Body, answer.Header.Get("Content-Type"))
	}
}

func TestAConversationsFileAtAPastTimeIsTheOneThatTheOldRouteAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	files := "/agents/" + apitest.AsOfAgentSession + "/artifacts"
	send := func(name, contentType, content string) model.Artifact {
		t.Helper()
		return sendFile(t, rig.Handler, "/api/v1/agents/"+apitest.AsOfAgentSession, name, contentType, content)
	}
	brief := send("brief.txt", "text/plain", "The brief as first sent.")
	diagram := send("diagram.png", "image/png", string(apitest.PngBytes("first")))
	var madeSince model.Artifact
	reads := cutThenWrite(t, rig, func() {
		send("brief.txt", "text/plain", "The brief as sent again.")
		send("diagram.png", "image/png", string(apitest.PngBytes("second")))
		madeSince = send("made-since.txt", "text/plain", "A file made since.")
	})

	for _, read := range []struct {
		name, slug    string
		heldNow, held bool
	}{
		{"a file", brief.Slug, true, true},
		{"a picture", diagram.Slug, true, true},
		{"a file made since", madeSince.Slug, true, false},
		{"a file that was never sent", "never-sent-txt", false, false},
	} {
		t.Run(read.name, func(t *testing.T) {
			target := "/api/v2" + files + "?slug=" + read.slug
			rows := func(what string, answer apitest.AsOfAnswer, held bool) []documentkit.ArtifactV2 {
				t.Helper()
				var page core.Page[documentkit.ArtifactV2]
				want := 0
				if held {
					want = 1
				}
				if err := json.Unmarshal(answer.Body, &page); err != nil || answer.Status != http.StatusOK || len(page.Items) != want || page.Total != want {
					t.Fatalf("%s answers %d %s (%v), want 200 with %d files", what, answer.Status, apitest.AbbreviateAnswer(answer.Body), err, want)
				}
				return page.Items
			}
			rows("GET "+target, reads.now(t, target), read.heldNow)
			then := rows("GET "+target+" with as_of", reads.asOf(t, target), read.held)
			reads.requireTokenReadsAlike(t, target)
			old := reads.asOf(t, "/api/v1"+files+"/"+read.slug)
			if !read.held {
				requireAnswered(t, "the old route with as_of", old, "404 ARTIFACT_NOT_FOUND")
				return
			}
			var file model.Artifact
			if err := json.Unmarshal(old.Body, &file); err != nil || old.Status != http.StatusOK || len(file.Versions) != 1 {
				t.Fatalf("the old route with as_of answers %d %s (%v), want 200 with the one version of then", old.Status, apitest.AbbreviateAnswer(old.Body), err)
			}
			row, version := then[0], file.Versions[0]
			if row.ID != file.ID || row.Name != file.Name || row.Slug != file.Slug || row.Kind != file.Kind || !row.CreatedAt.Equal(file.CreatedAt) ||
				row.VersionCount != 1 || row.LatestVersion == nil || *row.LatestVersion != version.Number ||
				row.LatestVersionAt == nil || !row.LatestVersionAt.Equal(version.CreatedAt) {
				t.Errorf("GET %s with as_of holds %+v, want the file that the old route answers: %+v", target, row, file)
			}
		})
	}

	list := "/api/v2" + files
	requireAnswered(t, "GET "+list, reads.now(t, list), "200")
	requireAnswered(t, "GET "+list+" with as_of and no slug", reads.asOf(t, list), "400 "+contracts.DispatchAsOfNotServed)
	requireAnswered(t, "the old list with as_of", reads.asOf(t, "/api/v1"+files), "400 "+contracts.DispatchAsOfNotServed)
	reads.requireTokenReadsAlike(t, list)
}
