//go:build testhooks

package issuestate_test

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const patchHolder = "session-patch-holder"

type issuePatchWorld struct {
	*testserver.PrivateProjectRig
	merges int
}

func newIssuePatchWorld(t *testing.T) *issuePatchWorld {
	t.Helper()
	live := &apitest.LiveRegistry{}
	live.Set(patchHolder)
	serving := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "behind" })
	serving.EnvoyURL = apitest.ClaimListener(t, live, nil).URL
	w := &issuePatchWorld{PrivateProjectRig: testserver.NewPrivateProjectRig(t, serving, apitest.ServeDelegationForTest)}
	testserver.SetDefaultRepository(t, w.Handler, apitest.PrivateTestProject, apitest.CloseRepo)
	apitest.SeedExec(t, w.Database, "the default branch of "+apitest.CloseRepo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.CloseRepo)
	w.MakePrivate(t)
	return w
}

func (w *issuePatchWorld) request(t *testing.T, method, path string, body any) *http.Request {
	t.Helper()
	return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson)
}

type issuePatchCase struct {
	name, chosen, method, path string
	claimed, merged, asked     bool
	body                       func(sequence int) (old, patch map[string]any)
}

func issuePatchCases() []issuePatchCase {
	closing := func(more map[string]any, renamed map[string]any) func(int) (map[string]any, map[string]any) {
		return func(sequence int) (map[string]any, map[string]any) {
			old := apitest.WithFields(map[string]any{"request_id": uuid.NewString(), "expected_revision": sequence}, more)
			patch := apitest.WithFields(old, map[string]any{"state": "done"})
			if renamed != nil {
				delete(patch, "reason")
				delete(patch, "comment")
				maps.Copy(patch, renamed)
			}
			return old, patch
		}
	}
	stating := func(body map[string]any) func(int) (map[string]any, map[string]any) {
		return func(int) (map[string]any, map[string]any) { return body, body }
	}
	const cancels, delivered = "The work ended.", "The work is on main."
	return []issuePatchCase{
		{name: "a state and its reason", chosen: "state", method: http.MethodPut, path: "/state",
			body: stating(map[string]any{"state": "in_progress", "reason": "Work starts."})},
		{name: "a state that closes an issue with an open question", chosen: "state", method: http.MethodPut, path: "/state", claimed: true, asked: true,
			body: stating(map[string]any{"state": "done", "reason": "The work is done."})},
		{name: "a status write with a mark", chosen: "status_write", method: http.MethodPost, path: "/status-writes",
			body: func(sequence int) (map[string]any, map[string]any) {
				return map[string]any{"status": "in_progress", "expected_sequence": sequence, "write_id": uuid.NewString()},
					map[string]any{"status": "in_progress", "expected_sequence": sequence, "write_id": uuid.NewString()}
			}},
		{name: "a close on its checks", chosen: "close", method: http.MethodPost, path: "/close", claimed: true, merged: true,
			body: closing(nil, nil)},
		{name: "a close on its checks with its closer's words", chosen: "close", method: http.MethodPost, path: "/close", claimed: true, merged: true,
			body: closing(map[string]any{"comment": delivered}, map[string]any{"reason": delivered})},
		{name: "a close that cancels", chosen: "close", method: http.MethodPost, path: "/close",
			body: closing(map[string]any{"reason": cancels}, map[string]any{"cancel_reason": cancels})},
	}
}

func (w *issuePatchWorld) issue(t *testing.T, write issuePatchCase) string {
	t.Helper()
	key := w.Issue(t, apitest.PrivateTestProject, "An issue that two addresses change", nil)
	if write.merged {
		w.merges++
		apitest.WriteKnownMergeOnBase(t, w.Database, apitest.CloseRepo, w.merges, fmt.Sprintf("%040x", w.merges), key, "main", fmt.Sprintf("%040x", 1<<20+w.merges))
		apitest.VerifyFixturePullRepository(t, w.Database, apitest.CloseRepo, w.merges)
	}
	if write.asked {
		apitest.WantStatus(t, "ask a question on "+key, w.Serve(w.Caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", apitest.NamingToken,
			map[string]any{"question": "Which way does the work go?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}})), http.StatusCreated)
	}
	if write.claimed {
		apitest.SeedExec(t, w.Database, "the claim of "+key, `update issues set claimed_at = now(),
			claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text, 'proven', true, 'project', project_key) where key = $1`, key, patchHolder)
	}
	testserver.AwaitBackgroundWrites(t, w.Served)
	return key
}

func (w *issuePatchWorld) sent(t *testing.T, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	response := w.Serve(request)
	testserver.AwaitBackgroundWrites(t, w.Served)
	return response
}

func (w *issuePatchWorld) stored(t *testing.T, key string) string {
	t.Helper()
	var held string
	if err := w.Database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'title', i.title, 'status', i.status, 'labels', i.labels, 'parent', i.parent_key, 'last_seq', i.last_seq,
			'claimed_by', i.claimed_by, 'claimed', i.claimed_at is not null, 'closed', i.closed_at is not null,
			'closes', (select coalesce(jsonb_agg(to_jsonb(c) order by c.answered_at), '[]') from issue_close_requests c where c.issue_key = i.key),
			'messages', (select coalesce(jsonb_agg(m.body order by m.created_at), '[]') from messages m where m.issue_key = i.key),
			'comments', (select coalesce(jsonb_agg(c.body order by c.created_at, c.body), '[]') from comments c where c.issue_key = i.key),
			'events', (select jsonb_agg(jsonb_build_object('type', e.type, 'actor', e.actor, 'payload', e.payload, 'notify', e.notify) order by e.seq)
				from events e where e.issue_key = i.key and e.type <> 'issue.created'))::text
		from issues i where i.key = $1`, key).Scan(&held); err != nil {
		t.Fatalf("read what %s holds: %v", key, err)
	}
	return held
}

var (
	patchedUUID  = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	patchedTime  = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}[0-9.:+Z-]*`)
	patchedEvent = regexp.MustCompile(`"(id|opened_event_id)": ?\d+`)
	patchedPlace = regexp.MustCompile(`"(rank|number|event_ids)": ?("[^"]*"|\d+|\[[^\]]*\])`)
)

func ofNoIssue(text, key string) string {
	text = regexp.MustCompile(regexp.QuoteMeta(key)+`\b`).ReplaceAllString(text, "ISSUE")
	text = patchedPlace.ReplaceAllString(text, `"$1":"PLACE"`)
	text = patchedEvent.ReplaceAllString(text, `"$1":0`)
	return patchedTime.ReplaceAllString(patchedUUID.ReplaceAllString(text, "UUID"), "TIME")
}

func TestAChangeOfAnIssueRefusesTheMembersOfTwoCasesAndWritesNothing(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	key := w.issue(t, issuePatchCase{merged: true})
	before := w.stored(t, key)
	sequence := apitest.ReadMarkedIssueState(t, w.Database, key).LastSeq
	actor := map[string]any{"kind": "user", "id": apitest.BrokerTestPerson}
	closing := map[string]any{"state": "done", "request_id": uuid.NewString(), "expected_revision": sequence}
	marked := map[string]any{"status": "in_progress", "expected_sequence": sequence, "write_id": uuid.NewString()}
	for name, body := range map[string]map[string]any{
		"a state and a title":                       {"state": "in_progress", "title": "Another title"},
		"a state and a status":                      {"state": "in_progress", "status": "in_progress"},
		"a state and the reason of a cancellation":  {"state": "in_progress", "cancel_reason": "The work ended."},
		"a state and a write_id":                    apitest.WithFields(marked, map[string]any{"state": "in_progress"}),
		"a close and a title":                       apitest.WithFields(closing, map[string]any{"title": "Another title"}),
		"a close and an expected_sequence":          apitest.WithFields(closing, map[string]any{"expected_sequence": sequence}),
		"a close and a dry run":                     apitest.WithFields(closing, map[string]any{"dry_run": true}),
		"a close and its children":                  apitest.WithFields(closing, map[string]any{"include_children": true}),
		"a close and an actor":                      apitest.WithFields(closing, map[string]any{"actor": actor}),
		"a close of an issue in another state":      apitest.WithFields(closing, map[string]any{"state": "testing"}),
		"a close by status":                         {"status": "done", "request_id": uuid.NewString(), "expected_revision": sequence},
		"a status write and a title":                apitest.WithFields(marked, map[string]any{"title": "Another title"}),
		"a status write and an expected_revision":   apitest.WithFields(marked, map[string]any{"expected_revision": sequence}),
		"a status write and a dry run":              apitest.WithFields(marked, map[string]any{"dry_run": true}),
		"a title and a reason":                      {"title": "Another title", "reason": "Work starts."},
		"a status and the reason of a cancellation": {"status": "done", "cancel_reason": "The work ended."},
	} {
		response := w.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, body)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_INPUT" {
			t.Errorf("%s: answered %d %s, want 400 INVALID_INPUT", name, response.Code, response.Body)
		}
		testserver.AwaitBackgroundWrites(t, w.Served)
		if after := w.stored(t, key); after != before {
			t.Fatalf("%s left %s, want %s", name, after, before)
		}
	}
}

func TestARepeatedChangeOfAnIssueWritesOnce(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	keyed := func(t *testing.T, method, path, key string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		request := w.request(t, method, path, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return w.sent(t, request)
	}
	for _, write := range issuePatchCases() {
		t.Run(write.name, func(t *testing.T) {
			issue := w.issue(t, write)
			address := "/api/v2/issues/" + issue
			before := w.stored(t, issue)
			_, body := write.body(apitest.ReadMarkedIssueState(t, w.Database, issue).LastSeq)
			key := uuid.NewString()
			first := apitest.WantStatus(t, "the change", keyed(t, http.MethodPatch, address, key, body), http.StatusOK)
			once := w.stored(t, issue)
			if once == before {
				t.Fatalf("the change stored nothing: %s", once)
			}
			again := apitest.WantStatus(t, "its repeat", keyed(t, http.MethodPatch, address, key, body), http.StatusOK)
			if twice := w.stored(t, issue); twice != once {
				t.Errorf("the repeat left %s, want %s", twice, once)
			}
			if write.chosen == "close" {
				if answer := apitest.DecodeBody[map[string]any](t, again); apitest.Replayed(again) || answer["key"] != issue || answer["status"] != "done" {
					t.Errorf("the repeated request_id answers %s (replayed %v), want the closed issue read again", again.Body, apitest.Replayed(again))
				}
			} else if !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
				t.Errorf("the repeat answers %s (replayed %v), want the first answer %s", again.Body, apitest.Replayed(again), first.Body)
			}
		})
	}
}

func (w *issuePatchWorld) together(t *testing.T, issue string, requests ...*http.Request) []*httptest.ResponseRecorder {
	t.Helper()
	hold, err := w.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the hold of %s: %v", issue, err)
	}
	defer func() { _ = hold.Rollback(t.Context()) }()
	if err := store.LockOwner(t.Context(), hold, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold %s: %v", issue, err)
	}
	answered := make(chan *httptest.ResponseRecorder, len(requests))
	for _, request := range requests {
		go func() { answered <- w.Serve(request) }()
	}
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("%d requests to wait for %s", len(requests), issue), func() (int, bool) {
		if len(answered) != 0 {
			early := <-answered
			t.Fatalf("a request was answered %d %s while another write held %s, want it to wait", early.Code, early.Body, issue)
		}
		waiting, err := storetest.LockWaiters(reading, hold)
		if err != nil {
			t.Fatalf("read who waits for %s: %v", issue, err)
		}
		waiting += storetest.WritersInMemory(t, w.Database.Pool)
		return waiting, waiting >= len(requests)
	})
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatalf("let %s go: %v", issue, err)
	}
	var answers []*httptest.ResponseRecorder
	for range requests {
		answers = append(answers, testwait.Receive(t, "the answer of a request that waited", answered))
	}
	return answers
}

func (w *issuePatchWorld) count(t *testing.T, issue, kind string) int64 {
	t.Helper()
	return apitest.CountRows(t, w.Database, `select count(*) from events where issue_key = $1 and type = $2`, issue, kind)
}

func TestTwoClosesByAChangeOfAnIssueAtOnceCloseItOnce(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	issue := w.issue(t, issuePatchCase{merged: true})
	body := map[string]any{"state": "done", "request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, w.Database, issue).LastSeq}
	closing := func() *http.Request { return w.request(t, http.MethodPatch, "/api/v2/issues/"+issue, body) }
	for _, answer := range w.together(t, issue, closing(), closing()) {
		if closed := apitest.DecodeBody[map[string]any](t, answer); answer.Code != http.StatusOK || closed["key"] != issue || closed["status"] != "done" {
			t.Errorf("a close answers %d %s, want 200 and the closed issue", answer.Code, answer.Body)
		}
	}
	if records := apitest.CountRows(t, w.Database, `select count(*) from issue_close_requests where issue_key = $1`, issue); records != 1 {
		t.Errorf("two closes of one request_id stored %d records, want one", records)
	}
	if closes := w.count(t, issue, "issue.closed"); closes != 1 {
		t.Errorf("two closes at once wrote %d issue.closed, want one", closes)
	}
}

// The close of an issue names the comment that holds the reason of its change of state, at the change and at a later read.
func TestACloseNamesTheCommentOfItsReason(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	type closeState struct {
		State         string  `json:"state"`
		ReasonComment *string `json:"reason_comment"`
	}
	named := func(id *string) string {
		if id == nil {
			return "none"
		}
		return *id
	}
	for name, body := range map[string]map[string]any{
		"a reason": {"state": "done", "reason": "The work is done."}, "no reason": {"state": "done"},
	} {
		t.Run(name, func(t *testing.T) {
			issue := w.issue(t, issuePatchCase{})
			path := "/api/v2/issues/" + issue
			change := apitest.DecodeBody[struct {
				Close closeState `json:"close"`
			}](t, apitest.WantStatus(t, "close "+issue, w.sent(t, w.request(t, http.MethodPatch, path, body)), http.StatusOK)).Close
			read := apitest.DecodeBody[closeState](t, apitest.WantStatus(t, "read the close of "+issue, w.sent(t, w.request(t, http.MethodGet, path+"/close", nil)), http.StatusOK))
			var held *string
			if err := w.Database.Pool.QueryRow(t.Context(), `select min(id::text) from comments where issue_key = $1 and body = $2`, issue, fmt.Sprint(body["reason"])).Scan(&held); err != nil {
				t.Fatalf("read the reason of %s: %v", issue, err)
			}
			if _, given := body["reason"]; given != (held != nil) {
				t.Fatalf("%s holds the comment %s for the body %v", issue, named(held), body)
			}
			for what, state := range map[string]closeState{"the change": change, "a later read": read} {
				if state.State != "closed" || named(state.ReasonComment) != named(held) {
					t.Errorf("%s answers the close %q with the comment %s, want closed with %s", what, state.State, named(state.ReasonComment), named(held))
				}
			}
		})
	}
}

// The repeat of a change judges again which issues it names, and whether its caller sees the issue at all.
func TestARepeatedChangeOfAnIssueNamesOnlyWhatItsCallerStillSees(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	testserver.SeedMember(t, w.Database, w.Deps, apitest.UnlistedPerson, "full", "")
	for member, project := range map[string]string{"state": "MOVEA", "status": "MOVEB"} {
		t.Run(member, func(t *testing.T) {
			nested := member == "status"
			w.CreateProject(t, project)
			own := project + "P"
			w.CreateProject(t, own)
			parent := w.Issue(t, own, "A parent", nil)
			child := w.Issue(t, project, "Its child", map[string]any{"parent": parent})
			send := func() *httptest.ResponseRecorder {
				request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v2/issues/"+parent,
					map[string]any{member: "done", "include_children": true}, "", ""), apitest.UnlistedPerson)
				request.Header.Set(contracts.IdempotencyKeyHeader, "the-close-of-"+parent)
				return w.sent(t, request)
			}
			hide := func(project string) {
				apitest.SeedExec(t, w.Database, "hide "+project, `update projects set visibility = 'private' where key = $1`, project)
			}
			named := func(what string, response *httptest.ResponseRecorder) []string {
				t.Helper()
				answer := apitest.DecodeBody[struct {
					Key     string
					Issue   struct{ Key string }
					Changed []struct{ Key string }
				}](t, apitest.WantStatus(t, what, response, http.StatusOK))
				if answer.Changed == nil || nested && answer.Issue.Key != parent || !nested && answer.Key != parent {
					t.Fatalf("%s answers %s, want %s and a changed list", what, response.Body, parent)
				}
				keys := []string{}
				for _, entry := range answer.Changed {
					if !nested || entry.Key != parent {
						keys = append(keys, entry.Key)
					}
				}
				return keys
			}
			if keys := named("the change", send()); !slices.Equal(keys, []string{child}) {
				t.Fatalf("the change names %v, want the child %s", keys, child)
			}
			hide(project)
			repeat := send()
			if keys := named("its repeat", repeat); !apitest.Replayed(repeat) || len(keys) != 0 {
				t.Errorf("the repeat names %v (replayed %v), want no issue of a project its caller lost sight of", keys, apitest.Replayed(repeat))
			}
			hide(own)
			apitest.RequireRefused(t, send(), http.StatusNotFound, "ISSUE_NOT_FOUND")
		})
	}
}

func changesThatChooseARecovery() map[string]map[string]any {
	return map[string]map[string]any{
		"a state":             {"state": "in_progress", "reason": "Work starts."},
		"a status change":     {"status": "in_progress", "include_children": true},
		"a checked admission": {"status": "in_progress", "check_admission": true},
	}
}

func sentWith(t *testing.T, rig *testserver.LegionStatusRig, issue, key, credential string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if credential == ownSignIn {
		request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v2/issues/"+issue, body, "", ""), apitest.UnlistedPerson)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	caller := testserver.NewBrokerCaller(t)
	answer, token := testserver.LiveDaemonToken(caller.Jkt), "token."+caller.Jkt
	if answer.Projects = []string{credential}; credential == ofItsPerson {
		scoped := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Person, answer.ProjectScope, answer.Projects = apitest.UnlistedPerson, scoped.ProjectScope, scoped.Projects
	}
	rig.Broker.Says(token, answer)
	request := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+issue, token, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return rig.Serve(request)
}

const (
	ofItsPerson = "a token for each project that its person sees"
	ownSignIn   = "the person's own sign-in"
)

// TestEachChangeThatChoosesARecoveryAnswersTheRepeatOfItsLostAnswer: the repeat has the first answer, and the issue
// stays as the first request left it.
func TestEachChangeThatChoosesARecoveryAnswersTheRepeatOfItsLostAnswer(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	for name, body := range changesThatChooseARecovery() {
		t.Run(name, func(t *testing.T) {
			issue, key := rig.Issue(t, []string{"legion"}, "", "todo"), uuid.NewString()
			body := apitest.WithFields(body, map[string]any{"expected_sequence": readIssueSequence(t, rig.Database, issue)})
			send := func(what string) (*httptest.ResponseRecorder, map[string]any) {
				response := apitest.WantStatus(t, what, sentWith(t, rig, issue, key, apitest.BrokerTestProject, body), http.StatusOK)
				return response, apitest.DecodeBody[map[string]any](t, response)
			}
			_, first := send("the change")
			left := readIssueSequence(t, rig.Database, issue)
			apitest.LoseAnswer(t, rig.Database, key)
			response, repeat := send("its repeat")
			if !apitest.Replayed(response) {
				t.Errorf("the repeat has the headers %v, want it marked as a replay", response.Header())
			}
			delete(first, "write_recipients")
			delete(repeat, "write_recipients")
			for _, member := range slices.Sorted(maps.Keys(apitest.WithFields(first, repeat))) {
				if !reflect.DeepEqual(repeat[member], first[member]) {
					t.Errorf("the repeat answered %s %v, want the first answer's %v", member, repeat[member], first[member])
				}
			}
			if now := readIssueSequence(t, rig.Database, issue); now != left {
				t.Errorf("the repeat moved the issue to event %d, want %d, where the first request left it", now, left)
			}
		})
	}
}

// TestARepeatByACallerWhoLostTheIssueIsAnsweredAsAFreshRequest: a session or a person repeats each change that
// chooses a Recovery after the caller has lost the issue, by a token of another project or because the person sees the
// project no more. Whether the server still keeps the first answer or only the point that a Recovery answers from, the
// caller gets the refusal of the same write under a new key, and no word of the issue. Only the project's daemon checks
// an admission, so no credential of a person has one to repeat.
func TestARepeatByACallerWhoLostTheIssueIsAnsweredAsAFreshRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	testserver.SeedMember(t, rig.Database, core.Deps{}, apitest.UnlistedPerson, "full", "")
	sees := func(t *testing.T, visibility string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "the project is "+visibility, `update projects set visibility = $1 where key = $2`, visibility, apitest.BrokerTestProject)
	}
	for name, body := range changesThatChooseARecovery() {
		for _, loses := range []struct{ how, before, after string }{
			{"by its token", apitest.BrokerTestProject, apitest.LegionOtherProject},
			{"by its person", ofItsPerson, ofItsPerson},
			{"as a person", ownSignIn, ownSignIn},
		} {
			if body["check_admission"] != nil && loses.before != apitest.BrokerTestProject {
				continue
			}
			for _, answer := range []string{"kept", "lost"} {
				t.Run(name+", "+loses.how+", its answer "+answer, func(t *testing.T) {
					sees(t, "public")
					issue, key := rig.Issue(t, []string{"legion"}, "", "todo"), uuid.NewString()
					body := apitest.WithFields(body, map[string]any{"expected_sequence": readIssueSequence(t, rig.Database, issue)})
					send := func(key, credential string) *httptest.ResponseRecorder {
						return sentWith(t, rig, issue, key, credential, body)
					}
					first := apitest.DecodeBody[struct {
						Title string
						Issue struct{ Title string }
					}](t, apitest.WantStatus(t, "the change", send(key, loses.before), http.StatusOK))
					if again := apitest.WantStatus(t, "its repeat", send(key, loses.before), http.StatusOK); !apitest.Replayed(again) {
						t.Fatalf("premise: the same caller is answered %s, want the first answer replayed", again.Body)
					}
					if answer == "lost" {
						apitest.LoseAnswer(t, rig.Database, key)
					}
					sees(t, "private")
					fresh, repeat := send(uuid.NewString(), loses.after), send(key, loses.after)
					if fresh.Code < http.StatusBadRequest || repeat.Code != fresh.Code || repeat.Body.String() != fresh.Body.String() {
						t.Errorf("the repeat answered %d %s, want the refusal of a fresh request, %d %s", repeat.Code, repeat.Body, fresh.Code, fresh.Body)
					}
					if title := cmp.Or(first.Title, first.Issue.Title); title == "" || strings.Contains(repeat.Body.String(), title) {
						t.Errorf("the repeat answered %s, want no word of the issue %q", repeat.Body, title)
					}
				})
			}
		}
	}
}

// A plain change that was committed and lost its answer never runs again under its key, although a status change at
// the same address resumes there. The later change shows a second run in what the issue holds.
func TestAPlainChangeThatLostItsAnswerNeverRunsTwice(t *testing.T) {
	t.Parallel()
	w := newIssuePatchWorld(t)
	for name, body := range map[string]map[string]any{
		"a title":  {"title": "The first title"},
		"a status": {"status": "in_progress"},
	} {
		t.Run(name, func(t *testing.T) {
			issue, key := w.issue(t, issuePatchCase{}), uuid.NewString()
			change := func() *httptest.ResponseRecorder {
				request := w.request(t, http.MethodPatch, "/api/v2/issues/"+issue, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return w.sent(t, request)
			}
			apitest.WantStatus(t, "the change", change(), http.StatusOK)
			if !apitest.CommittedAt(t, w.Database, key) {
				t.Fatal("premise: the change left its key without the mark of its commit")
			}
			apitest.LoseAnswer(t, w.Database, key)
			apitest.WantStatus(t, "a later change", w.sent(t, w.request(t, http.MethodPatch, "/api/v2/issues/"+issue,
				map[string]any{"title": "A later title", "status": "todo"})), http.StatusOK)
			before := w.stored(t, issue)
			apitest.RequireRefused(t, change(), http.StatusConflict, contracts.IdempotencyKeyCommitted)
			if after := w.stored(t, issue); after != before {
				t.Errorf("the repeat left %s, want %s", after, before)
			}
		})
	}
}
