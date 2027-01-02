//go:build testhooks

package routes_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

var replacedArtifactReads = []replacedRead{
	{name: "a version", now: "/api/v2/artifacts/$notes/versions/1?include=blocks", final: "/api/v2/artifacts/$notes?version=1&include=text,blocks",
		parts: []string{"selected_version", "markdown", "blocks"}},
	{name: "a version that a hidden agent wrote", now: "/api/v2/artifacts/$notes/versions/2?include=blocks", final: "/api/v2/artifacts/$notes?version=2&include=text,blocks",
		parts: []string{"selected_version", "markdown", "blocks"}},
	{name: "a version with the addresses of its tasks", now: "/api/v2/artifacts/$notes/versions/2?include=blocks&task-identities=true",
		final: "/api/v2/artifacts/$notes?version=2&include=text,blocks,task_identities", parts: []string{"selected_version", "markdown", "blocks"}},
	{name: "a version that no document has", now: "/api/v2/artifacts/$notes/versions/99", final: "/api/v2/artifacts/$notes?version=99&include=text"},
}

// TestEachCallerReadsAVersionOfAnArtifactAsAtItsOwnAddress sends, among the callers, a token that lists
// one project alone, at a document of that project, of another one and of none.
func TestEachCallerReadsAVersionOfAnArtifactAsAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	for name, server := range map[string]callerfixture.CallerServer{"private projects": {}, "public projects": {Public: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			compareReplacedReads(t, server, replacedArtifactReads)
		})
	}
}

// TestARestrictedMemberReadsTheVersionsOfTheirOwnProjectsArtifactsAlone: a version is read behind the
// one check of the artifact's row, so that check is what holds such a member to their own projects.
func TestARestrictedMemberReadsTheVersionsOfTheirOwnProjectsArtifactsAlone(t *testing.T) {
	t.Parallel()
	for name, server := range map[string]callerfixture.CallerServer{"private projects": {}, "public projects": {Public: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, things := newReplacedWorld(t, server)
			const row = "/api/v2/artifacts/$notes?include=text"
			then := "as_of=" + url.QueryEscape(w.Cut)
			for _, read := range []struct{ now, final string }{
				{row, row},
				{"/api/v2/artifacts/$notes/versions/1", "/api/v2/artifacts/$notes?version=1&include=text"},
				{"/api/v2/artifacts/$notes/versions/1?" + then, "/api/v2/artifacts/$notes?version=1&include=text&" + then},
			} {
				sendAsRestrictedMember(t, w, read.now, read.final, things[replacedElsewhere], "200")
				for _, anothers := range []string{replacedPresent, replacedMissing} {
					sendAsRestrictedMember(t, w, read.now, read.final, things[anothers], "404 ARTIFACT_NOT_FOUND")
				}
			}
			for _, version := range []string{"/api/v2/artifacts/$notes/versions/2", "/api/v2/artifacts/$notes/versions/2?" + then, "/api/v2/artifacts/$notes?version=2&include=text"} {
				answer := sendReplaced(t, w, replacedCaller(t, restrictedMember), version, things[replacedElsewhere], things[replacedElsewhere]["session"])
				body := answer.Body.String()
				if !strings.Contains(body, `{"kind":"session","id":"`+replacedAuthor+`","owner":"alice"`) || strings.Contains(body, replacedAuthorTitle) {
					t.Errorf("a restricted member reads %s as %d %s, want the id, the kind and the person of the agent that wrote it, and not its title", version, answer.Code, body)
				}
				if !server.Public {
					continue
				}
				answer = sendReplaced(t, w, replacedCaller(t, fullMember), version, things[replacedElsewhere], things[replacedElsewhere]["session"])
				if body := answer.Body.String(); !strings.Contains(body, replacedAuthorTitle) {
					t.Errorf("a full member reads %s as %d %s, want the title of the agent that wrote it", version, answer.Code, body)
				}
			}
		})
	}
}
