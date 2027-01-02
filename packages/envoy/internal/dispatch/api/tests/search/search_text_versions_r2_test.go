//go:build testhooks

package search_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type postKeywordVersion struct {
	eventType, body, bodyFrom string
	startedAt                 time.Time
	vectorOfBody              bool
}

func keywordVersions(t *testing.T, database *store.Store, kind, id string) []postKeywordVersion {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select e.type, w.words, v.body_from, v.started_at, v.search = search_vector('', search_text(w.words))
		  from search_text_versions v join events e on e.id = v.event_id
		  cross join lateral (select `+store.TextVersionWords("v")+` as words) w
		 where v.kind = $1 and v.id = $2
		 order by v.event_seq`, kind, id)
	if err != nil {
		t.Fatalf("read the keyword versions of %s %s: %v", kind, id, err)
	}
	defer rows.Close()
	var versions []postKeywordVersion
	for rows.Next() {
		var v postKeywordVersion
		if err := rows.Scan(&v.eventType, &v.body, &v.bodyFrom, &v.startedAt, &v.vectorOfBody); err != nil {
			t.Fatalf("read a keyword version of %s %s: %v", kind, id, err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the keyword versions of %s %s: %v", kind, id, err)
	}
	return versions
}

func versionAt(t *testing.T, database *store.Store, kind, id string, at time.Time) (string, *time.Time, bool) {
	t.Helper()
	var body string
	var deletedAt *time.Time
	err := database.Pool.QueryRow(t.Context(), `select `+store.TextVersionWords("v")+`, v.deleted_at from `+store.TextVersions{Cut: at}.SQL()+` v
		where v.kind = $1 and v.id = $2`, kind, id).Scan(&body, &deletedAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil, false
	case err != nil:
		t.Fatalf("read the version of %s %s at %s: %v", kind, id, at, err)
	}
	return body, deletedAt, true
}

func requireVersions(t *testing.T, got []postKeywordVersion, kind, id string, want ...[2]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s %s has %d keyword versions, want %d", kind, id, len(got), len(want))
	}
	for index, v := range got {
		if v.eventType != want[index][0] || v.body != want[index][1] || !v.vectorOfBody {
			t.Errorf("%s %s's version %d is %s %s (its vector the body's: %t), want %s %s", kind, id, index,
				v.eventType, apitest.AbbreviateAnswer([]byte(v.body)), v.vectorOfBody, want[index][0], apitest.AbbreviateAnswer([]byte(want[index][1])))
		}
	}
}

func TestAnEditedIssueMessageStartsAKeywordVersion(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "KVME", "Count the waders", "The count's notes.")
	message := w.Message(t, "The tern count is due.")
	w.Edit(t, "/api/v1/messages/"+message, "The plover count is due.")
	w.Settle(t)
	apitest.FillTextVersions(t, w.database)

	versions := keywordVersions(t, w.database, "comment", message)
	requireVersions(t, versions, "comment", message,
		[2]string{"comment.created", "The tern count is due."}, [2]string{"comment.edited", "The plover count is due."})
	if versions[1].bodyFrom != "event" {
		t.Errorf("the edit's version holds its body from %s, want the event", versions[1].bodyFrom)
	}
	if body, _, _ := versionAt(t, w.database, "comment", message, versions[1].startedAt.Add(-time.Microsecond)); body != "The tern count is due." {
		t.Errorf("the relation gives the message %q just before the edit, want the text before it", body)
	}
	if body, _, _ := versionAt(t, w.database, "comment", message, versions[1].startedAt); body != "The plover count is due." {
		t.Errorf("the relation gives the message %q at the edit, want the edited text", body)
	}
}

func TestALongEditedIssueMessageKeepsItsWholeEarlierBody(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "KVLM", "Count the waders", "The count's notes.")
	message := w.Message(t, "The tern count is due.")
	paragraph := strings.Repeat("shoreline ", 2000)
	long := "The plover count is due.\n\n" + paragraph + "\n\n" + paragraph + "\n\nThe avocet count closes it."
	if _, truncated := model.EventBody(long); !truncated {
		t.Fatalf("the long edit rides whole in its event; the test needs one its event cuts")
	}
	w.Edit(t, "/api/v1/messages/"+message, long)
	w.Edit(t, "/api/v1/messages/"+message, "The curlew count is due.")
	w.Settle(t)
	apitest.FillTextVersions(t, w.database)

	versions := keywordVersions(t, w.database, "comment", message)
	requireVersions(t, versions, "comment", message, [2]string{"comment.created", "The tern count is due."},
		[2]string{"comment.edited", long}, [2]string{"comment.edited", "The curlew count is due."})
	if versions[1].bodyFrom != "history" {
		t.Errorf("the long edit's version holds its body from %s, want the post's body history", versions[1].bodyFrom)
	}
}

func TestADeletedPostHasNoKeywordTextFromItsDelete(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "KVDL", "Count the shorebirds", "The count's notes.")
	posts := map[string]string{
		"comment": w.Comment(t, "A note on the zebrafinch survey."),
		"message": w.Message(t, "The kingfisher count is due."),
	}
	bodies := map[string]string{"comment": "A note on the zebrafinch survey.", "message": "The kingfisher count is due."}
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+posts["comment"], nil, "alice")
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/messages/"+posts["message"], nil, "alice")
	w.Settle(t)
	apitest.FillTextVersions(t, w.database)

	for what, id := range posts {
		versions := keywordVersions(t, w.database, "comment", id)
		requireVersions(t, versions, "comment", id, [2]string{"comment.created", bodies[what]}, [2]string{"comment.deleted", ""})
		if versions[1].bodyFrom != "event" {
			t.Errorf("the %s's delete holds its body from %s, want the event", what, versions[1].bodyFrom)
		}
		deletedAt := presentDeletedAt(t, w.database, "comment", id)
		for _, at := range []time.Time{versions[0].startedAt, versions[1].startedAt, versions[1].startedAt.Add(time.Hour)} {
			body, given, found := versionAt(t, w.database, "comment", id, at)
			wantBody := bodies[what]
			if !at.Before(versions[1].startedAt) {
				wantBody = ""
			}
			if !found || body != wantBody || given == nil || !given.Equal(deletedAt) {
				t.Errorf("at %s the relation gives the %s %q deleted at %v (found %t), want %q deleted at %s",
					at.Format(time.RFC3339Nano), what, body, given, found, wantBody, deletedAt.Format(time.RFC3339Nano))
			}
		}
	}
}

func TestADeletedPostCarriesItsDeletedAtBeforeTheFillReachesTheDelete(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "KVDB", "Count the shorebirds", "The count's notes.")
	posts := map[string]string{
		"comment": w.Comment(t, "A note on the zebrafinch survey."),
		"message": w.Message(t, "The kingfisher count is due."),
	}
	w.Edit(t, "/api/v1/comments/"+posts["comment"], "A note on the zebrafinch survey, corrected.")
	w.Edit(t, "/api/v1/messages/"+posts["message"], "The kingfisher count is due on Friday.")
	w.Settle(t)
	apitest.FillTextVersions(t, w.database)
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+posts["comment"], nil, "alice")
	apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/messages/"+posts["message"], nil, "alice")

	for what, id := range posts {
		versions := keywordVersions(t, w.database, "comment", id)
		if len(versions) != 2 {
			t.Fatalf("the %s has %d keyword versions before the fill reads its delete, want its create and its edit", what, len(versions))
		}
		deletedAt := presentDeletedAt(t, w.database, "comment", id)
		for _, v := range versions {
			body, given, found := versionAt(t, w.database, "comment", id, v.startedAt)
			if !found || body != v.body || given == nil || !given.Equal(deletedAt) {
				t.Errorf("at its %s the relation gives the %s %q deleted at %v (found %t), want its version %q deleted at %s",
					v.eventType, what, body, given, found, v.body, deletedAt.Format(time.RFC3339Nano))
			}
		}
	}
}

func presentDeletedAt(t *testing.T, database *store.Store, kind, id string) time.Time {
	t.Helper()
	var deletedAt *time.Time
	if err := database.Pool.QueryRow(t.Context(), `select deleted_at from `+kind+`s where id = $1::uuid`, id).Scan(&deletedAt); err != nil || deletedAt == nil {
		t.Fatalf("read the %s's deleted_at: %v, %v", kind, deletedAt, err)
	}
	return *deletedAt
}
