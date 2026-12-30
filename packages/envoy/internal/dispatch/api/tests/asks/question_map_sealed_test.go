//go:build testhooks

package asks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func qmSeedBlockAsk(t *testing.T, db *store.Store, issueKey, doc, blockID string) string {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, db, "the ask of "+blockID, `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, $4)
	`, id, issueKey, doc, blockID)
	return id
}

func qmSeedCopy(t *testing.T, handler http.Handler, db *store.Store, issueKey, sourceAsk string) string {
	t.Helper()
	doc := qmNewDocument(t, handler, db, issueKey, "copy")
	qmInsertVersion(t, db, doc, "# Copy\n\n"+apitest.QuestionBlockText("cq1", "Q?"))
	qmSeedBlockAndCopyTuple(t, db, doc, "cq1", "ask", apitest.QmArtifactRefKey(t, db, doc)+"#cq1", sourceAsk, true)
	return doc
}

func qmMakePrivate(t *testing.T, db *store.Store, project string) {
	t.Helper()
	apitest.SeedExec(t, db, "make "+project+" private", `update projects set visibility = 'private', owner = 'alice' where key = $1`, project)
}

func qmListBob(t *testing.T, db *store.Store, project string) {
	t.Helper()
	apitest.SeedExec(t, db, "list bob on "+project, `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', 'bob', '{"kind":"user","id":"alice"}'::jsonb)
	`, project)
}

func qmUnlistBob(t *testing.T, db *store.Store, project string) {
	t.Helper()
	apitest.SeedExec(t, db, "take bob off "+project, `delete from project_access where project_key = $1 and principal = 'bob'`, project)
}

func qmRequireRepeat(t *testing.T, srv conditionalQuestionMapServer, login, doc, tag, what string) {
	t.Helper()
	res, _ := srv.poll(t, login, "artifact", doc, tag)
	if res.Code != http.StatusNotModified || res.Body.Len() != 0 || res.Header().Get("ETag") != tag {
		t.Fatalf("%s: %s repeats the tag %s and reads %d %q with the tag %s, want 304 with the same one", what, login, tag, res.Code, res.Body.String(), res.Header().Get("ETag"))
	}
}

func qmRequireTag(t *testing.T, srv conditionalQuestionMapServer, login, doc string, sealed bool, want questionMapAnswer, what string) string {
	t.Helper()
	tag, answer := requireFreshTag(t, srv, login, "artifact", doc, what)
	if got := strings.HasPrefix(tag, `"`+core.QuestionMapETagPrefix); got != sealed {
		t.Errorf("%s: %s's tag %s is sealed=%t, want %t", what, login, tag, got, sealed)
	}
	requireQuestionMap(t, answer, want, what)
	if sealed {
		require304(t, srv, login, "artifact", doc, tag, what)
	} else {
		qmRequireRepeat(t, srv, login, doc, tag, what)
	}
	return tag
}

func qmRequireRefused(t *testing.T, srv conditionalQuestionMapServer, login, doc, old string, want questionMapAnswer, what string) string {
	t.Helper()
	res, _ := srv.poll(t, login, "artifact", doc, old)
	if res.Code != http.StatusOK {
		t.Fatalf("%s: %s repeats an old tag and reads %d %s, want 200", what, login, res.Code, res.Body.String())
	}
	requireQuestionMap(t, apitest.DecodeBody[questionMapAnswer](t, res), want, what)
	tag := res.Header().Get("ETag")
	if tag == "" || tag == old {
		t.Fatalf("%s: %s reads the tag %q after %q, want a new one", what, login, tag, old)
	}
	qmRequireRepeat(t, srv, login, doc, tag, what)
	return tag
}

// TestAQuestionMapIsSealedOnlyWhereNoSourceMayBeHidden: a sealed tag answers a repeat from the revisions alone, so it may
// stand only where no revision can hide a change of what the reader sees. A reader who misses some project gets a tag of
// the body for a map in which a block shows another document's question or none.
//
// Control: give a sealed tag whatever the map holds.
func TestAQuestionMapIsSealedOnlyWhereNoSourceMayBeHidden(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db, handler := srv.database, srv.handler
	issue := qmCreateIssue(t, handler, db, "QSEAL", "Maps", "# Spec")
	qmCreateIssue(t, handler, db, "QAPART", "Unrelated", "# Unrelated")

	own := qmNewDocument(t, handler, db, issue.Key, "own")
	qmInsertVersion(t, db, own, "# Own\n\n"+apitest.QuestionBlockText("oq1", "Q?"))
	ask := qmSeedBlockAsk(t, db, issue.Key, own, "oq1")
	copied := qmSeedCopy(t, handler, db, issue.Key, ask)
	unanswered := qmNewDocument(t, handler, db, issue.Key, "unanswered")
	qmInsertVersion(t, db, unanswered, "# Unanswered\n\n"+apitest.QuestionBlockText("uq1", "Q?"))
	ofOwn, ofCopy, ofUnanswered := qmIssueMap(own, issue.Key, "oq1", ask), qmIssueMap(copied, issue.Key, "cq1", ask), qmIssueMap(unanswered, issue.Key)

	ownTags, copyTags := map[string]string{}, map[string]string{}
	for _, login := range []string{"alice", "bob"} {
		ownTags[login] = qmRequireTag(t, srv, login, own, true, ofOwn, "own questions, nothing private")
		copyTags[login] = qmRequireTag(t, srv, login, copied, true, ofCopy, "an answered copy, nothing private")
		qmRequireTag(t, srv, login, unanswered, true, ofUnanswered, "an unanswered block, nothing private")
	}

	qmMakePrivate(t, db, "QAPART")
	require304(t, srv, "alice", "artifact", own, ownTags["alice"], "the owner's own questions beside an unrelated private project")
	require304(t, srv, "alice", "artifact", copied, copyTags["alice"], "the owner's copy beside an unrelated private project")
	qmRequireRefused(t, srv, "bob", copied, copyTags["bob"], ofCopy, "bob's sealed copy tag from before a project was private")
	qmRequireTag(t, srv, "bob", own, true, ofOwn, "own questions beside an unrelated private project")
	qmRequireTag(t, srv, "bob", copied, false, ofCopy, "an answered copy beside an unrelated private project")
	qmRequireTag(t, srv, "alice", unanswered, true, ofUnanswered, "an unanswered block beside a private project of its reader")
	qmRequireTag(t, srv, "bob", unanswered, false, ofUnanswered, "an unanswered block beside an unrelated private project")
}

// TestAReaderWhoLosesACopysSourceProjectReadsTheMapWithoutTheCopy: neither kind of tag brings back the copy to a reader
// who lost its source.
//
// Control: leave what the reader sees out of the tag.
func TestAReaderWhoLosesACopysSourceProjectReadsTheMapWithoutTheCopy(t *testing.T) {
	t.Parallel()
	for _, held := range []struct {
		name          string
		sealed        bool
		prepare, lose func(*testing.T, *store.Store, string)
	}{
		{"by a sealed tag", true, func(*testing.T, *store.Store, string) {}, qmMakePrivate},
		{"by a tag of the body", false, func(t *testing.T, db *store.Store, project string) {
			qmMakePrivate(t, db, project)
			qmListBob(t, db, project)
		}, qmUnlistBob},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			srv := newConditionalQuestionMapServer(t, testserver.TestServerOptions{})
			db, handler := srv.database, srv.handler
			source := qmCreateIssue(t, handler, db, "QFROM", "Source", "# Source")
			qmInsertVersion(t, db, source.PrimaryArtifactID, "# Source\n\n"+apitest.QuestionBlockText("sq1", "Q?"))
			ask := qmSeedBlockAsk(t, db, source.Key, source.PrimaryArtifactID, "sq1")
			if !held.sealed {
				qmCreateIssue(t, handler, db, "QHIDDEN", "Hidden from bob", "# Hidden")
				qmMakePrivate(t, db, "QHIDDEN")
			}
			into := qmCreateIssue(t, handler, db, "QINTO", "Copy", "# Copy")
			copied := qmSeedCopy(t, handler, db, into.Key, ask)
			shown, without := qmIssueMap(copied, source.Key, "cq1", ask), qmIssueMap(copied, source.Key)

			held.prepare(t, db, "QFROM")
			tag := qmRequireTag(t, srv, "bob", copied, held.sealed, shown, "bob while he sees the source project")
			held.lose(t, db, "QFROM")
			qmRequireRefused(t, srv, "bob", copied, tag, without, "bob after he lost the source project")
			qmRequireTag(t, srv, "alice", copied, true, shown, "the source project's owner")
		})
	}
}

// TestAChangedGrantRefusesTheSealedTagOfOwnQuestions: a tag names what its reader saw, so each change of a grant ends it.
//
// Control: leave what the reader sees out of the sealed tag's additional data.
func TestAChangedGrantRefusesTheSealedTagOfOwnQuestions(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testserver.TestServerOptions{})
	db, handler := srv.database, srv.handler
	issue := qmCreateIssue(t, handler, db, "QGRANT", "Own questions", "# Spec")
	qmCreateIssue(t, handler, db, "QOTHER", "Granted", "# Granted")
	qmInsertVersion(t, db, issue.PrimaryArtifactID, "# Spec\n\n"+apitest.QuestionBlockText("q1", "Q?"))
	want := qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", qmSeedBlockAsk(t, db, issue.Key, issue.PrimaryArtifactID, "q1"))
	qmMakePrivate(t, db, "QOTHER")

	tag := qmRequireTag(t, srv, "bob", issue.PrimaryArtifactID, true, want, "bob before the grant")
	qmListBob(t, db, "QOTHER")
	tag = qmRequireRefused(t, srv, "bob", issue.PrimaryArtifactID, tag, want, "bob once he is granted another project")
	qmUnlistBob(t, db, "QOTHER")
	qmRequireRefused(t, srv, "bob", issue.PrimaryArtifactID, tag, want, "bob once the grant is gone")
}
