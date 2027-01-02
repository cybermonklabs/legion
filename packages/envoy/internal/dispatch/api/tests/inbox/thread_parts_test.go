//go:build testhooks

package inbox_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (rig seenRig) ask(t *testing.T, owner, question, login string) string {
	t.Helper()
	return apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, login+"'s ask on "+owner, apitest.DispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v2/"+owner+"/asks", map[string]any{"question": question}, login), http.StatusCreated)).ID
}

func (rig seenRig) answers(t *testing.T, paths ...string) map[string]string {
	t.Helper()
	bodies := map[string]string{}
	for _, path := range paths {
		response := rig.send(t, http.MethodGet, path, nil)
		bodies[path] = fmt.Sprint(response.Code, " ", apitest.ReadTimeField.ReplaceAllString(response.Body.String(), ""))
	}
	return bodies
}

func requireSameAnswers(t *testing.T, when string, got, want map[string]string) {
	t.Helper()
	for _, path := range slices.Sorted(maps.Keys(want)) {
		if got[path] != want[path] {
			t.Errorf("%s, GET %s answers %s\nwant %s", when, path, got[path], want[path])
		}
	}
}

func TestAReplyAfterASnoozeAloneChangesNoInbox(t *testing.T) {
	t.Parallel()
	inbox := []string{"/api/v1/me/replies?state=unread", "/api/v1/me/replies?state=inbox", "/api/v2/me/inbox"}
	without := map[string]string{}
	for _, planted := range []bool{false, true} {
		rig := newSeenRig(t)
		storetest.LetThreadRowsLackAPart(t, rig.database)
		issue := rig.issue(t, countsPublicProject)
		comments := "/api/v1/issues/" + issue + "/comments"
		ask := rig.ask(t, "issues/"+issue, "Who lights it?", "alice")
		root := apitest.CreateThreadComment(t, rig.handler, issue, map[string]any{"body": "Is it lit?"}, "alice").ID
		inEach := func(write func(fields map[string]any)) {
			write(map[string]any{"ask_id": ask})
			write(map[string]any{"reply_to": root})
		}
		sessionReplies := func() {
			inEach(func(fields map[string]any) {
				fields["body"] = "It burns."
				apitest.SessionComment(t, rig.handler, comments, fields)
			})
		}

		before := rig.answers(t, inbox...)
		if planted {
			storetest.PlantSnoozeAlone(t, rig.database, seenReader, "ask", ask)
			storetest.PlantSnoozeAlone(t, rig.database, seenReader, "comment", root)
		}
		sessionReplies()
		requireSameAnswers(t, fmt.Sprintf("after a reply, with rows without a part %t", planted), rig.answers(t, inbox...), before)

		inEach(func(fields map[string]any) {
			fields["body"] = "I will look."
			apitest.CreateThreadComment(t, rig.handler, issue, fields, seenReader)
		})
		sessionReplies()
		if row := apitest.ReplyRow(t, apitest.GetMyReplies(t, rig.handler, seenReader, "?state=unread"), root); !row.Unread {
			t.Errorf("with rows without a part %t, the comment thread that the reader joined is %+v, want it unread", planted, row)
		}
		joined := rig.answers(t, inbox...)
		for path, body := range joined {
			joined[path] = apitest.AlikeOnEachRig(body)
		}
		if !planted {
			without = joined
			continue
		}
		requireSameAnswers(t, "after the reader joined threads where they held rows without a part", joined, without)
	}
}

type partlessRig struct {
	seenRig
	threadsOn, snoozed, commented string
}

func newPartlessRig(t *testing.T, limit func(*testing.T, seenRig)) partlessRig {
	t.Helper()
	rig := partlessRig{seenRig: newSeenRig(t)}
	storetest.LetThreadRowsLackAPart(t, rig.database)
	issue, hidden := rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	rig.threadsOn = issue
	rig.snoozed = rig.ask(t, "issues/"+issue, "Who snuffs it?", "alice")
	apitest.WantStatus(t, "snooze the ask", rig.send(t, http.MethodPatch, "/api/v2/me/marks/ask/"+rig.snoozed,
		map[string]any{"snoozed_until": "2126-01-07T00:00:00Z"}), http.StatusOK)
	rig.commented = apitest.CreateThreadComment(t, rig.handler, issue, map[string]any{"body": "Is it out?"}, "alice").ID
	apitest.SessionComment(t, rig.handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "It is out.", "reply_to": rig.commented})
	rig.comments(t, "/api/v1/issues/"+hidden+"/comments", seenWords[countsPrivateProject], map[string]any{})

	rig.threads(t, countsPublicProject)
	rig.direct(t, countsPublicProject)
	apitest.WantStatus(t, "mark all of it as read", rig.send(t, http.MethodPatch, "/api/v2/me/marks",
		map[string]any{"filter": map[string]any{}, "set": map[string]any{"read_through": rig.now(t)}}), http.StatusOK)
	for kind, thread := range rig.threads(t, countsPublicProject) {
		rig.dismiss(t, kind, thread)
	}
	rig.threads(t, countsPublicProject)
	rig.direct(t, countsPublicProject)
	rig.dismiss(t, "a direct message to an agent", rig.direct(t, countsPublicProject))
	limit(t, rig.seenRig)
	return rig
}

func (rig seenRig) now(t *testing.T) string {
	t.Helper()
	return testserver.DatabaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano)
}

func (rig partlessRig) plant(t *testing.T) {
	t.Helper()
	storetest.PlantSnoozeAlone(t, rig.database, seenReader, "ask", rig.snoozed)
	storetest.PlantSnoozeAlone(t, rig.database, seenReader, "comment", rig.commented)
}

func (rig partlessRig) planted() []string {
	return []string{rig.snoozed, rig.commented}
}

func (rig partlessRig) plantedRows(t *testing.T) []string {
	t.Helper()
	return slices.DeleteFunc(storetest.ThreadRowsOf(t, rig.database, seenReader), func(row string) bool {
		return !slices.ContainsFunc(rig.planted(), func(thread string) bool { return strings.Contains(row, thread) })
	})
}

type markRequest struct {
	method, path string
	body         map[string]any
}

func (request markRequest) String() string {
	return fmt.Sprint(request.method, " ", request.path, " ", request.body)
}

func (rig partlessRig) requestsByID(t *testing.T) []markRequest {
	t.Helper()
	const marks, dismiss = "/api/v2/me/marks", "/api/v1/me/inbox/dismiss"
	now, version := rig.now(t), 0
	item := func(thread string, fields map[string]any) map[string]any {
		fields["kind"], fields["id"] = "thread", thread
		return map[string]any{"items": []any{fields}}
	}
	var requests []markRequest
	for _, thread := range rig.planted() {
		rows := []string{dismissedRowOf("a thread", thread)}
		requests = append(requests,
			markRequest{http.MethodPut, "/api/v1/me/threads/" + thread + "/read", map[string]any{"read_through": now}},
			markRequest{http.MethodPatch, marks, item(thread, map[string]any{"read_through": now})},
			markRequest{http.MethodPatch, marks, item(thread, map[string]any{"dismissed": true, "version": version})},
			markRequest{http.MethodPatch, marks, item(thread, map[string]any{"dismissed": false})},
			markRequest{http.MethodPost, dismiss, map[string]any{"threads": rows, "seen_replies": map[string]any{rows[0]: map[string]any{"version": version}}}},
			markRequest{http.MethodPost, dismiss, map[string]any{"threads": rows, "restore": true}},
		)
	}
	return requests
}

func (rig partlessRig) requestsByFilter(t *testing.T) []markRequest {
	t.Helper()
	now, tallied := rig.now(t), []string{countsPublicProject}
	return []markRequest{
		{http.MethodPatch, "/api/v2/me/marks", map[string]any{"filter": map[string]any{}, "set": map[string]any{"read_through": now}}},
		{http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"project": tallied, "dismiss_through": now}},
		{http.MethodPatch, "/api/v2/me/marks", map[string]any{"filter": map[string]any{"project": tallied}, "set": map[string]any{"dismissed": false}}},
		{http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": now}},
		{http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": now, "restore": true}},
	}
}

func (rig seenRig) answer(t *testing.T, request markRequest) string {
	t.Helper()
	response := rig.send(t, request.method, request.path, request.body)
	body, _, written := strings.Cut(strings.TrimSpace(response.Body.String()), `,"write_recipients":`)
	if written {
		body += "}"
	}
	return fmt.Sprint(response.Code, " ", body)
}

func TestARowWithoutAPartIsNoThreadOfItsPerson(t *testing.T) {
	t.Parallel()
	for name, limit := range map[string]func(*testing.T, seenRig){
		"no project is private":               func(*testing.T, seenRig) {},
		"the reader sees the private project": func(t *testing.T, rig seenRig) { rig.makePrivate(t) },
		"the reader lost the private project": func(t *testing.T, rig seenRig) { rig.makePrivate(t); rig.revoke(t) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, without := newPartlessRig(t, limit), newPartlessRig(t, limit)

			reads := []string{"/api/v2/me/inbox", "/api/v2/me/marks?kind=thread&limit=100"}
			for _, state := range []string{"unread", "inbox", "dismissed"} {
				reads = append(reads, "/api/v1/me/replies?kind=reply,agent&state="+state, "/api/v2/me/threads?kind=reply,agent&state="+state)
			}
			for _, thread := range rig.planted() {
				reads = append(reads, "/api/v2/me/marks/thread/"+thread)
			}
			before := rig.answers(t, reads...)
			for path, answer := range before {
				if !strings.HasPrefix(answer, "200 ") {
					t.Fatalf("before a row without a part, GET %s answers %s", path, answer)
				}
			}
			requests := rig.requestsByID(t)
			answered := make([]string, len(requests))
			for index, request := range requests {
				answered[index] = rig.answer(t, request)
				if request.method == http.MethodPatch && answered[index] != `200 {"updated":0}` {
					t.Errorf("before a row without a part, %s answers %s, want 200 and no mark updated", request, answered[index])
				}
			}
			requireSameAnswers(t, "after requests that name no thread of the reader", rig.answers(t, reads...), before)

			rig.plant(t)
			planted := rig.plantedRows(t)
			requirePlanted := func(request markRequest) {
				t.Helper()
				if rows := rig.plantedRows(t); !slices.Equal(rows, planted) {
					t.Errorf("%s leaves the rows without a part as %q, want %q", request, rows, planted)
				}
			}
			requireSameAnswers(t, "with rows without a part", rig.answers(t, reads...), before)
			held := apitest.HoldElsewhere(t, rig.database, store.IssueOwner(rig.threadsOn), store.ProjectOwner(countsPublicProject))
			for index, request := range requests {
				if got := rig.answer(t, request); got != answered[index] {
					t.Errorf("with rows without a part, behind %s, %s answers %s, want %s", held.Name, request, got, answered[index])
				}
				requirePlanted(request)
			}
			held.Release()

			elsewhere := without.requestsByFilter(t)
			for index, request := range rig.requestsByFilter(t) {
				got, want := rig.answer(t, request), without.answer(t, elsewhere[index])
				if got != want || !strings.HasPrefix(want, "200 ") || strings.HasSuffix(want, ":0}") {
					t.Errorf("with rows without a part, %s answers %s, and without them %s: want one answer, a 200 of a mark or more", request, got, want)
				}
				requirePlanted(request)
			}
		})
	}
}

func TestAConversationsRowHidesItFromNobody(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	rig.makePrivate(t)
	rig.revoke(t)
	plain, marked := rig.direct(t, countsPublicProject), rig.direct(t, countsPublicProject)
	dismissal := []string{dismissedRowOf("a direct message to an agent", marked)}
	rig.dismiss(t, "a direct message to an agent", marked)
	apitest.WantStatus(t, "restore the conversation", rig.send(t, http.MethodPost, "/api/v1/me/inbox/dismiss",
		map[string]any{"threads": dismissal, "restore": true}), http.StatusOK)
	for _, restore := range []bool{false, true} {
		for _, root := range []string{plain, marked} {
			rows := []string{dismissedRowOf("a direct message to an agent", root)}
			body := map[string]any{"threads": rows, "restore": true}
			if !restore {
				body = testserver.DismissBody(t, rig.database, seenReader, rows)
			}
			answer := rig.answer(t, markRequest{http.MethodPost, "/api/v1/me/inbox/dismiss", body})
			var dismissals int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(dismissed_at) from user_threads where login = $1 and thread_id = $2`,
				seenReader, root).Scan(&dismissals); err != nil {
				t.Fatalf("read the dismissals of %s: %v", root, err)
			}
			if want := map[bool]int{false: 1, true: 0}[restore]; answer != `200 {"dismissed":1}` || dismissals != want {
				t.Errorf("restore %t of a conversation with a row of its own %t answers %s and leaves %d dismissals, want 1 changed and %d",
					restore, root == marked, answer, dismissals, want)
			}
		}
	}
}
