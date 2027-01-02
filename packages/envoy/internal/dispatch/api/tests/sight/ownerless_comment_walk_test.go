//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const messageMarker = "Bramblecote"

type ownerlessWalk struct {
	thread                  ownerlessThread
	tour                    *testserver.RouteTour
	post, reply             string
	agent, scoped, inactive testserver.TourCaller
	asOf                    string
	kinded                  map[string]core.ApiRouteForTest
	steps                   []ownerlessWalkStep
	keyed, stateWrite       int
	message, restricted     string
}

func newOwnerlessWalk(t *testing.T, thread ownerlessThread) *ownerlessWalk {
	tour := thread.tour
	walk := &ownerlessWalk{
		thread: thread, tour: tour, post: thread.post, reply: thread.reply,
		agent:    brokerSession(t, tour, "ownerless-guard-session", nil),
		scoped:   brokerSession(t, tour, "ownerless-guard-project-session", []string{thread.project}),
		inactive: inactiveBrokerSession(t, tour, "ownerless-guard-inactive-session"),
		kinded:   map[string]core.ApiRouteForTest{},
	}
	testserver.AwaitBackgroundWrites(t, tour.Served)
	walk.asOf = testserver.DatabaseNow(t, tour.Database.Pool).UTC().Format(time.RFC3339Nano)

	rooted := map[string]core.ApiRouteForTest{}
	for _, route := range core.RoutesAndEntries(testserver.ServedRoutes(tour.Served)) {
		name := route.Method + " " + route.Pattern
		if route.IDs != nil && route.IDs.Kind == "comment" {
			walk.kinded[name] = route
		}
		if rootedAtAComment(route.RowAddress().Pattern) {
			rooted[name] = route
		}
	}
	for _, name := range slices.Sorted(maps.Keys(walk.kinded)) {
		if _, held := rooted[name]; !held {
			t.Errorf("%s names a comment by its {id}, and its pattern does not start /comments/{id}", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rooted)) {
		if _, held := walk.kinded[name]; !held {
			t.Errorf("%s starts /comments/{id}, and its table entry does not name its {id} a comment", name)
		}
	}
	walked := maps.Clone(walk.kinded)
	maps.Copy(walked, rooted)

	steps := map[string][]testserver.TourStep{}
	for _, step := range testserver.TourSteps() {
		steps[step.Method+" "+step.Pattern] = append(steps[step.Method+" "+step.Pattern], step)
	}
	v1Requests := ownerlessV1Requests()
	sent := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(walked)) {
		route := walked[name]
		if !core.ApiRouteColumnsForTest(&route) {
			setup, held := v1Requests[name]
			if !held {
				t.Errorf("%s addresses a comment by its {id}, and ownerlessV1Requests makes no request of it", name)
				continue
			}
			sent[name] = true
			walk.steps = append(walk.steps, ownerlessWalkStep{route: route, name: name, setup: setup})
			continue
		}
		row := route.RowAddress().Method + " " + route.RowAddress().Pattern
		if len(steps[row]) == 0 {
			t.Errorf("%s addresses a comment by its {id}, and the route tour has no step of it", name)
			continue
		}
		sent[row] = true
		for _, step := range steps[row] {
			walk.steps = append(walk.steps, ownerlessWalkStep{route: route, name: name + " " + step.Name, setup: step.Setup})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v1Requests)) {
		if !sent[name] {
			t.Errorf("ownerlessV1Requests makes a request of %s, and the walk does not send it", name)
		}
	}
	for _, row := range slices.Sorted(maps.Keys(steps)) {
		if rootedAtAComment(steps[row][0].Pattern) && !sent[row] {
			t.Errorf("the route tour has steps of %s, and the walk sends none of them", row)
		}
	}
	if len(walk.steps) == 0 {
		t.Fatal("the walk holds no route of a comment")
	}
	for index := range walk.steps {
		walk.steps[index].request = walk.steps[index].setup(t, tour)
	}
	walk.keyed = walk.indexOf(t, "PATCH /api/v2/comments/{id}")
	walk.stateWrite = walk.indexOf(t, "PUT /api/v2/comments/{id}/state")
	walk.message = walk.DirectMessage(t)
	walk.restricted = "ownerless-guard-restricted@example.com"
	testserver.SeedMember(t, tour.Database, (*api.ServerDepsForTest(tour.Served)), walk.restricted, "restricted", tour.Project(t))
	return walk
}

func (walk *ownerlessWalk) indexOf(t *testing.T, name string) int {
	t.Helper()
	index := slices.IndexFunc(walk.steps, func(step ownerlessWalkStep) bool { return step.route.Method+" "+step.route.Pattern == name })
	if index < 0 {
		t.Fatalf("the walk holds no %s", name)
	}
	return index
}

func (walk *ownerlessWalk) person(route core.ApiRouteForTest) testserver.TourCaller {
	if route.Caller.Kind == core.CallerBearerForTest {
		return testserver.TourBearer(walk.tour.PersonToken)
	}
	return testserver.TourPerson("alice")
}

func (walk *ownerlessWalk) DirectMessage(t *testing.T) string {
	t.Helper()
	sent := apitest.PostAgentMessage(t, walk.tour.Handler, apitest.TourRecipient, map[string]any{"body": messageMarker + " opens a direct message.", "delivery": "btw"}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send a direct message: status=%d body=%s", sent.Code, sent.Body.String())
	}
	return apitest.DecodeBody[model.Message](t, sent).ID
}

func besideOf(private bool) string {
	if private {
		return ", beside a private project"
	}
	return ""
}

func (walk *ownerlessWalk) readEach(t *testing.T) {
	tour := walk.tour
	for _, step := range walk.steps {
		answer := tour.Send(t, step.route, step.request, "")
		requireNoOwnerlessText(t, step.name+" of a comment on an issue", answer)
		if answer.Code < http.StatusOK || answer.Code >= http.StatusMultipleChoices {
			t.Errorf("%s of a comment on an issue: status=%d body=%s, want 2xx", step.name, answer.Code, answer.Body.String())
		}
		if step.route.Method != http.MethodGet {
			continue
		}
		for _, control := range walk.thread.controls {
			word := control.marker
			if strings.HasSuffix(step.route.Pattern, "/followers") {
				word = ""
			}
			for _, reader := range []struct {
				under string
				as    testserver.TourCaller
			}{
				{"its own credential", step.request.As},
				{"a person's credential", walk.person(step.route)},
				{"the mentioned session's token, which names no project", walk.agent},
				{"a session's token that names a project", walk.scoped},
			} {
				request := step.request.WithID(control.id)
				request.As = reader.as
				read := step.name + " of " + control.name + " under " + reader.under
				requireControlRead(t, read, tour.Send(t, step.route, request, ""), word)
				if step.route.Read.AsOf == core.AsOfAnswersForTest {
					request.Query = apitest.WithQueryValue(request.Query, "as_of", walk.asOf)
					requireControlRead(t, read+" as of "+walk.asOf, tour.Send(t, step.route, request, ""), word)
				}
			}
		}
	}
}

func (walk *ownerlessWalk) useBothTokens(t *testing.T) {
	step, control := walk.steps[walk.indexOf(t, "GET /api/v1/comments/{id}")], walk.thread.controls[0]
	request := step.request.WithID(control.id)
	for _, token := range []testserver.TourCaller{walk.agent, walk.scoped} {
		request.As = token
		requireControlRead(t, "the mentioned session's read of "+control.name, walk.tour.Send(t, step.route, request, ""), control.marker)
	}
}

func (walk *ownerlessWalk) refuseEach(t *testing.T, private bool) {
	tour, beside := walk.tour, besideOf(private)
	type refusedSend struct {
		under    string
		as       testserver.TourCaller
		query    url.Values
		status   int
		code     string
		asAbsent bool
		keyless  bool
		session  bool
	}
	testserver.AwaitBackgroundWrites(t, tour.Served)
	testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
	before := apitest.DatabaseFingerprint(t, tour.Database)
	var keys []string
	inactiveOn := map[string]bool{}
	for _, index := range []int{walk.indexOf(t, "GET /api/v1/comments/{id}"), walk.stateWrite} {
		inactiveOn[walk.steps[index].route.Method+" "+walk.steps[index].route.Pattern] = true
	}
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(tour.Served).TestHooks.Enabled, addressesAComment)
	for _, step := range walk.steps {
		read := step.route.Method == http.MethodGet
		person := walk.person(step.route)
		refused, code := ownerlessAnswer(step.route)
		scopedStatus, scopedCode := http.StatusForbidden, "PROJECT_SCOPE"
		if read {
			scopedStatus, scopedCode = refused, code
		}
		query := step.request.Query
		sends := []refusedSend{
			{under: "its own credential", as: step.request.As, query: query, status: refused, code: code},
			{under: "a person's credential", as: person, query: query, status: refused, code: code},
			{under: "the mentioned session's token, which names no project", as: walk.agent, query: query, status: refused, code: code, session: true},
			{under: "a session's token that names a project", as: walk.scoped, query: query, status: scopedStatus, code: scopedCode, session: true},
			{under: "no credential", as: testserver.TourCaller{}, query: query, status: http.StatusUnauthorized, asAbsent: true},
			{under: "a bearer no credential matches", as: testserver.TourBearer("ownerless-guard-no-such-token"), query: query,
				status: http.StatusUnauthorized, asAbsent: true},
		}
		if name := step.route.Method + " " + step.route.Pattern; inactiveOn[name] {
			inactiveOn[name] = false
			sends = append(sends, refusedSend{under: "a broker-issued token the broker answers inactive", as: walk.inactive, query: query,
				status: http.StatusUnauthorized, asAbsent: true})
		}
		if step.route.Caller.Kind == core.CallerPersonForTest {
			status, code := answerOn(step.route, apicode.OAuthScopeRequired)
			for index := range sends {
				if sends[index].session {
					sends[index].status, sends[index].code, sends[index].asAbsent = status, code, true
				}
			}
		}
		if step.route.Caller.Kind == core.CallerBearerForTest {
			status, code := answerOn(step.route, apicode.ReplyForbidden)
			sends = append(sends, refusedSend{
				under: "a browser's sign-in with no bearer, the X-Dispatch-User the test server takes for a browser's person",
				as:    testserver.TourPerson("alice"), query: query, status: status, code: code, asAbsent: true, keyless: true,
			})
		}
		if step.route.Read.AsOf == core.AsOfAnswersForTest {
			at := apitest.WithQueryValue(query, "as_of", walk.asOf)
			sends = append(sends,
				refusedSend{under: "a person's credential, as of " + walk.asOf, as: person, query: at, status: refused, code: code},
				refusedSend{under: "the mentioned session's token, as of " + walk.asOf, as: walk.agent, query: at, status: refused, code: code},
			)
		}
		for _, id := range []string{walk.post, walk.reply} {
			for _, send := range sends {
				request := step.request.WithID(id)
				request.As, request.Query = send.as, send.query
				key := func() string {
					if read || send.keyless {
						return ""
					}
					key := "ownerless-guard-" + uuid.NewString()
					keys = append(keys, key)
					return key
				}
				if send.keyless {
					request.Key = ""
				}
				row := step.name + " of " + id + " under " + send.under + beside
				if send.asAbsent {
					absentID, absentKey := uuid.NewString(), key()
					absent := tour.Send(t, step.route, request.WithID(absentID), absentKey)
					if send.status != 0 && (absent.Code != send.status || send.code != "" && apitest.RefusalCode(absent.Body.Bytes()) != send.code) {
						t.Errorf("%s of an id no row has under %s%s: status=%d body=%s, want %d %s",
							step.name, send.under, beside, absent.Code, absent.Body.String(), send.status, send.code)
					}
					ownKey := key()
					answer := tour.Send(t, step.route, request, ownKey)
					requireNoOwnerlessText(t, row, answer)
					if got, want := normalizedAnswer(answer, id, ownKey), normalizedAnswer(absent, absentID, absentKey); got != want {
						t.Errorf("%s answers otherwise than an id no row has:\n%s\nwant\n%s", row, got, want)
					}
					continue
				}
				requireOwnerlessRefused(t, row, tour.Send(t, step.route, request, key()), send.status, send.code)
			}
			if read {
				continue
			}
			request := step.request.WithID(id).NamingRun(uuid.NewString())
			key := "ownerless-guard-" + uuid.NewString()
			keys = append(keys, key)
			requireOwnerlessRefused(t, step.name+" of "+id+" naming a run no one recorded"+beside, tour.Send(t, step.route, request, key),
				refused, code)
		}
		visits.Add(step.route)
	}
	testserver.AwaitBackgroundWrites(t, tour.Served)
	after := apitest.DatabaseFingerprint(t, tour.Database)
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if table != "dpop_proofs" && table != "agent_tokens" && table != "session_owners" && before[table] != after[table] {
			t.Errorf("the refused requests%s changed the table %s", beside, table)
		}
	}
	var stored int
	if err := tour.Database.Pool.QueryRow(context.Background(),
		`select count(*) from request_keys where idempotency_key = any($1)`, keys).Scan(&stored); err != nil {
		t.Fatalf("count the request keys the walk sent: %v", err)
	}
	if stored != 0 {
		t.Errorf("request_keys holds %d rows under the %d keys the refused writes%s carried, want none", stored, len(keys), beside)
	}
}

func (walk *ownerlessWalk) answerShortIDs(t *testing.T) {
	tour, missing := walk.tour, uuid.NewString()
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(tour.Served).TestHooks.Enabled, addressesAComment)
	for _, step := range walk.steps {
		status, code := notFoundOf(step.route)
		for _, id := range []string{missing, walk.post[:8], walk.reply[:8]} {
			requireOwnerlessRefused(t, step.name+" of "+id, tour.Send(t, step.route, step.request.WithID(id), ""), status, code)
		}
		whole, short := step.setup(t, tour), step.setup(t, tour)
		if step.route.Method == http.MethodGet {
			short = whole
		}
		whole.Key, short.Key = "", ""
		wholeAnswer := tour.Send(t, step.route, whole, "")
		shortAnswer := tour.Send(t, step.route, short.WithID(short.Path["id"][:8]), "")
		row := step.name + " of a comment on an issue by the first 8 characters of its id"
		if step.route.Method == http.MethodGet {
			if got, want := normalizedAnswer(shortAnswer, whole.Path["id"], ""), normalizedAnswer(wholeAnswer, whole.Path["id"], ""); got != want {
				t.Errorf("%s answers otherwise than its whole id:\n%s\nwant\n%s", row, got, want)
			}
		} else if shortAnswer.Code != wholeAnswer.Code {
			t.Errorf("%s: status=%d body=%s, want %d as its whole id answers another such comment: %s",
				row, shortAnswer.Code, shortAnswer.Body.String(), wholeAnswer.Code, wholeAnswer.Body.String())
		}
		visits.Add(step.route)
	}
}

func (walk *ownerlessWalk) requireAnsweredAsAbsent(t *testing.T, row string, send func(id string, absent bool) string) {
	want := send(uuid.NewString(), true)
	got := send(walk.message, false)
	if strings.Contains(got, messageMarker) {
		t.Errorf("%s answers a message's id with its text:\n%s", row, got)
	}
	if got != want {
		t.Errorf("%s answers a message's id that no comment holds otherwise than an id no row holds:\n%s\nwant\n%s", row, got, want)
	}
}

func (walk *ownerlessWalk) answerAsMissing(t *testing.T, private bool) {
	tour, beside := walk.tour, besideOf(private)
	type idSend struct {
		under     string
		as        testserver.TourCaller
		malformed bool
	}
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(tour.Served).TestHooks.Enabled, addressesAComment)
	for _, step := range walk.steps {
		person := walk.person(step.route)
		write := step.route.Method != http.MethodGet
		sends := []idSend{{"a person's credential", person, false}, {"a restricted member's credential", testserver.TourPerson(walk.restricted), false}}
		if write && step.request.Body != nil {
			sends = append(sends, idSend{"a person's credential, with a malformed body", person, true})
		}
		for _, send := range sends {
			row := step.name + " under " + send.under + beside
			walk.requireAnsweredAsAbsent(t, row, func(id string, absent bool) string {
				request := step.request.WithID(id)
				request.As, request.Key = send.as, ""
				sending := tour.Request(t, step.route, request, "")
				if send.malformed {
					sending.Body, sending.ContentLength = io.NopCloser(strings.NewReader("{")), 1
				}
				answer := tour.Serve(sending)
				if send.malformed && absent && !private && step.route.Version == core.ApiV2ForTest {
					if status, code := answerOn(step.route, apicode.InvalidJSON); answer.Code != status || apitest.RefusalCode(answer.Body.Bytes()) != code {
						t.Errorf("%s of an id no row holds: status=%d body=%s, want the decoder's %d %s", row, answer.Code, answer.Body.String(), status, code)
					}
				}
				return normalizedAnswer(answer, id, "")
			})
		}
		if write {
			wantStatus, wantCode := answerOn(step.route, apicode.GoingRequestNotFound)
			if private {
				wantStatus, wantCode = notFoundOf(step.route)
			}
			run, keyings := uuid.NewString(), []bool{false}
			if usecases.KeyedMethodForTest(step.route) {
				keyings = append(keyings, true)
			}
			for _, keyed := range keyings {
				under := "its own credential, naming a run no one recorded, without a key"
				if keyed {
					under = "its own credential, naming a run no one recorded, under a key of its own"
				}
				row := step.name + " under " + under + beside
				walk.requireAnsweredAsAbsent(t, row, func(id string, absent bool) string {
					request := step.request.WithID(id).NamingRun(run)
					request.Key = ""
					key := ""
					if keyed {
						key = "ownerless-guard-run-" + uuid.NewString()
					}
					answer := tour.Send(t, step.route, request, key)
					if absent && (answer.Code != wantStatus || apitest.RefusalCode(answer.Body.Bytes()) != wantCode) {
						t.Errorf("%s of an id no row holds: status=%d body=%s, want %d %s", row, answer.Code, answer.Body.String(), wantStatus, wantCode)
					}
					return normalizedAnswer(answer, id, key)
				})
			}
		}
		visits.Add(step.route)
		if !usecases.KeyedMethodForTest(step.route) {
			continue
		}
		row := step.name + " under a person's credential and a key" + beside
		walk.requireAnsweredAsAbsent(t, row, func(id string, absent bool) string {
			key := "ownerless-guard-missing-" + uuid.NewString()
			request := step.request.WithID(id)
			request.As = person
			var both []string
			for send := range 2 {
				answer := tour.Send(t, step.route, request, key)
				replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"
				if absent && replayed != (send == 1 && !private) {
					t.Errorf("%s, send %d of an id no row holds: %s %v, want it on the second send alone, and on none where a project is private",
						row, send+1, contracts.IdempotencyReplayedHeader, replayed)
				}
				both = append(both, normalizedAnswer(answer, id, key))
			}
			return strings.Join(both, "\nsent again under the key:\n")
		})
	}
}

func (walk *ownerlessWalk) sendHeld(t *testing.T, route core.ApiRouteForTest, request testserver.TourRequest, key string) (*heldBody, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	return serveHeld(t, walk.tour.Handler, walk.tour.Request(t, route, request, key))
}

func (walk *ownerlessWalk) requireNoKeyRow(t *testing.T, row, key string, since int) {
	if claimedSince(walk.tour.Statements, since, key) {
		t.Errorf("%s: the keyed layer claimed its key %s before its refusal", row, key)
	}
	var stored int
	if err := walk.tour.Database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
		t.Fatalf("count the request keys under %s: %v", key, err)
	}
	if stored != 0 {
		t.Errorf("%s: request_keys holds %d rows under its key, want none", row, stored)
	}
}

func (walk *ownerlessWalk) holdWrites(t *testing.T) {
	walk.holdScopedState(t)
	for _, step := range walk.steps {
		if step.route.Method == http.MethodGet {
			continue
		}
		request, under := step.request, "its own credential"
		request.Key = ""
		if request.Body == nil {
			request.Body, request.As, under = map[string]any{}, testserver.TourBearer(walk.tour.PersonToken), "a person's token and an empty object"
		}
		callers := map[string]testserver.TourCaller{under: request.As}
		if step.route.Caller.Kind == core.CallerFollowerForTest {
			callers["the followed session's own token and an empty object"] = walk.agent
		}
		keys := []string{""}
		if usecases.KeyedMethodForTest(step.route) {
			keys = append(keys, "ownerless-guard-held-"+uuid.NewString())
		}
		for under, as := range callers {
			sent := request
			sent.As = as
			for _, key := range keys {
				name := step.name + " under " + under + ", without a key"
				if key != "" {
					name = step.name + " under " + under + ", with a key"
				}
				t.Run(name, func(t *testing.T) { walk.holdWrite(t, name, step.route, sent, key) })
			}
		}
	}
}

func (walk *ownerlessWalk) holdWrite(t *testing.T, name string, route core.ApiRouteForTest, request testserver.TourRequest, key string) {
	tour := walk.tour
	id := walk.DirectMessage(t)
	row := fmt.Sprintf("%s, sent the message %s held at its body until the message's copy committed", name, id)
	since := tour.Statements.Mark()
	body, served := walk.sendHeld(t, route, request.WithID(id), key)
	testwait.UntilBeforeAnswer(t, "it read its body", row, served, body.wasRead)
	apitest.SeedExec(t, tour.Database, "the later build's copy of the message", `
		insert into comments (id, issue_key, artifact_id, author, body)
		select id, null, null, author, body from messages where id = $1
	`, id)
	body.Free()
	answer := testwait.Receive(t, row+" to answer", served)
	if strings.Contains(answer.Body.String(), messageMarker) || answer.Code != http.StatusForbidden || apitest.RefusalCode(answer.Body.Bytes()) != "THREAD_FORBIDDEN" {
		t.Errorf("%s: status=%d body=%s, want 403 THREAD_FORBIDDEN with no text of the message", row, answer.Code, answer.Body.String())
	}
	if key != "" {
		walk.requireNoKeyRow(t, row, key, since)
	}
	var follows int
	if err := tour.Database.Pool.QueryRow(context.Background(), `select count(*) from graph_tuples where from_kind = 'comment' and from_id = $1 and kind = 'followed_by'`, id).Scan(&follows); err != nil {
		t.Fatalf("count the followers of %s: %v", id, err)
	}
	if follows != 0 {
		t.Errorf("%s: the copy holds %d followers, want none", row, follows)
	}

	twinID, twinKey, absentID, absentKey := walk.DirectMessage(t), "", uuid.NewString(), ""
	if key != "" {
		twinKey, absentKey = "ownerless-guard-twin-"+uuid.NewString(), "ownerless-guard-twin-"+uuid.NewString()
	}
	twinRow := fmt.Sprintf("%s, sent the message %s held at its body and released with no copy", name, twinID)
	twinBody, twinServed := walk.sendHeld(t, route, request.WithID(twinID), twinKey)
	testwait.UntilBeforeAnswer(t, "it read its body", twinRow, twinServed, twinBody.wasRead)
	twinBody.Free()
	twin := testwait.Receive(t, twinRow+" to answer", twinServed)
	sending := tour.Request(t, route, request.WithID(absentID), absentKey)
	sending.Header.Set("Expect", "100-continue")
	absent := tour.Serve(sending)
	if got, want := normalizedAnswer(twin, twinID, twinKey), normalizedAnswer(absent, absentID, absentKey); strings.Contains(got, messageMarker) || got != want {
		t.Errorf("%s answers otherwise than an id no row holds:\n%s\nwant\n%s", twinRow, got, want)
	}
}

func (walk *ownerlessWalk) holdScopedState(t *testing.T) {
	step := walk.steps[walk.stateWrite]
	request, key, id := step.request, "ownerless-guard-held-"+uuid.NewString(), walk.DirectMessage(t)
	request.As, request.Key = walk.scoped, ""
	row := fmt.Sprintf("%s under a session's token that names a project, with a key, sent the message %s with its body held", step.name, id)
	since := walk.tour.Statements.Mark()
	body, served := walk.sendHeld(t, step.route, request.WithID(id), key)
	answer := testwait.Until(t, row+" to answer or read its body", func() (*httptest.ResponseRecorder, bool) {
		if _, read := body.wasRead(); read {
			return nil, true
		}
		select {
		case answer := <-served:
			return answer, true
		default:
			return nil, false
		}
	})
	if answer == nil {
		t.Errorf("%s read its body before its refusal", row)
		body.Free()
		answer = testwait.Receive(t, row+" to answer", served)
	}
	if answer.Code != http.StatusForbidden || apitest.RefusalCode(answer.Body.Bytes()) != "PROJECT_SCOPE" {
		t.Errorf("%s: status=%d body=%s, want 403 PROJECT_SCOPE", row, answer.Code, answer.Body.String())
	}
	walk.requireNoKeyRow(t, row, key, since)
}

func ownerlessAnswer(route core.ApiRouteForTest) (status int, code string) {
	if route.FollowsTheCases() {
		return http.StatusNotFound, "COMMENT_NOT_FOUND"
	}
	return http.StatusForbidden, "THREAD_FORBIDDEN"
}

func (walk *ownerlessWalk) requireDocumented(t *testing.T) {
	_, v2Document := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	for _, step := range walk.steps {
		if step.route.Version != core.ApiV2ForTest {
			continue
		}
		operation, documented := v2Document.Paths[step.route.Pattern][strings.ToLower(step.route.Method)]
		_, code := ownerlessAnswer(step.route)
		if _, listed := operation.RefusalCodes[code]; !documented || !listed {
			t.Errorf("%s answers %s, which the /api/v2 document does not list on %s %s", step.name, code, step.route.Method, step.route.Pattern)
		}
	}
}

func (walk *ownerlessWalk) markThreads(t *testing.T) {
	tour, alice, control := walk.tour, testserver.TourPerson("alice"), walk.thread.controls[0]
	mounted := testserver.ServedRoutes(tour.Served)
	threadReadIndex := slices.IndexFunc(mounted, func(route core.ApiRouteForTest) bool {
		return route.Method+" "+route.Pattern == "PUT /api/v1/me/threads/{id}/read"
	})
	if threadReadIndex < 0 {
		t.Fatal("the server mounts no PUT /api/v1/me/threads/{id}/read")
	}
	readThrough := time.Now().UTC().Format(time.RFC3339)
	for _, row := range []struct {
		name    string
		route   core.ApiRouteForTest
		status  int
		request func(id string) testserver.TourRequest
	}{
		{"PUT /api/v1/me/threads/{id}/read", mounted[threadReadIndex], http.StatusNoContent, func(id string) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"id": id}, Body: map[string]any{"read_through": readThrough}, As: alice}
		}},
		{"GET /api/v2/me/marks/thread/{id}", tour.RequireMounted(t, http.MethodGet, "/me/marks/{kind}/{id}"), http.StatusOK, func(id string) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"kind": "thread", "id": id}, As: alice}
		}},
		{"PATCH /api/v2/me/marks/thread/{id}", tour.RequireMounted(t, http.MethodPatch, "/me/marks/{kind}/{id}"), http.StatusOK, func(id string) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"kind": "thread", "id": id}, Body: map[string]any{"dismissed": false}, As: alice}
		}},
	} {
		var want *httptest.ResponseRecorder
		for _, read := range walk.thread.controls {
			answered := tour.Send(t, row.route, row.request(read.id), "")
			if answered.Code != row.status {
				t.Errorf("%s of %s: status=%d body=%s, want %d", row.name, read.name, answered.Code, answered.Body.String(), row.status)
			}
			if want == nil {
				want = answered
			}
		}
		answer := tour.Send(t, row.route, row.request(walk.post), "")
		requireNoOwnerlessText(t, row.name+" of the ownerless thread", answer)
		if answer.Code != row.status || !slices.Equal(answerMembers(t, answer), answerMembers(t, want)) {
			t.Errorf("%s of the ownerless thread: status=%d body=%s, want %d with the members of %s's: status=%d body=%s",
				row.name, answer.Code, answer.Body.String(), row.status, control.name, want.Code, want.Body.String())
		}
	}
}

func (walk *ownerlessWalk) listAnswers(t *testing.T) {
	tour := walk.tour
	for _, control := range walk.thread.controls {
		testwait.Until(t, "the outbox to publish the comment.created of "+control.id, func() (apitest.CommentCreatedState, bool) {
			created := apitest.CommentCreatedRow(t, tour.Database, control.id)
			return created, created.PublishedAt != nil
		})
	}
	answers := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/agents/"+apitest.TourRecipient+"/answers", nil, "alice")
	requireNoOwnerlessText(t, "GET /api/v1/agents/"+apitest.TourRecipient+"/answers", answers)
	listed := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, answers)
	at := slices.IndexFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool {
		return item.ID == walk.post || item.ID == walk.reply
	})
	if answers.Code != http.StatusOK || at >= 0 {
		t.Errorf("GET /api/v1/agents/%s/answers: status=%d, the ownerless thread at item %d, want 200 listing neither %s nor %s: %.3000s",
			apitest.TourRecipient, answers.Code, at, walk.post, walk.reply, answers.Body.String())
	}
	for _, control := range walk.thread.controls {
		if !slices.ContainsFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool {
			encoded, err := json.Marshal(item)
			return item.ID == control.id && err == nil && strings.Contains(string(encoded), control.marker)
		}) {
			t.Errorf("GET /api/v1/agents/%s/answers lists no item of %s %s, which mentions the session: %.3000s",
				apitest.TourRecipient, control.name, control.id, answers.Body.String())
		}
	}
}

func (walk *ownerlessWalk) sendOtherRoutes(t *testing.T) {
	tour, other := walk.tour, walk.tour.Issue(t).Key
	tour.ServeBeside(testserver.OnlyACaseOf(t, tour.Served, http.MethodGet, "/asks/{id}"))
	const planted = "GET /api/v2/_test/asks/{id}"
	answers := map[string]string{}
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(tour.Served).TestHooks.Enabled, func(route core.ApiRouteForTest) bool {
		return strings.Contains(route.Pattern, "{id}") && (route.IDs == nil || route.IDs.Kind != "comment")
	})
	for _, route := range core.RoutesAndEntries(tour.Table()) {
		name := route.Method + " " + route.Pattern
		if _, kinded := walk.kinded[name]; kinded || !strings.Contains(route.Pattern, "{id}") {
			continue
		}
		var body any
		if route.Method != http.MethodGet {
			body = map[string]any{}
		}
		for _, id := range []string{walk.post, walk.reply} {
			path := map[string]string{}
			for _, name := range core.PatternWildcards(route.Pattern) {
				switch name {
				case "id":
					path[name] = id
				case "key":
					path[name] = other
				case "session_id":
					path[name] = apitest.TourRecipient
				case "kind":
					path[name] = "thread"
				case "block_id":
					path[name] = walk.thread.tailBlock
				default:
					path[name] = "x"
				}
			}
			answer := tour.Send(t, route, testserver.TourRequest{Path: path, Body: body, As: walk.person(route)}, "")
			requireNoOwnerlessText(t, name+" of "+id, answer)
			answers[name] = fmt.Sprint(answer.Code, " ", apitest.RefusalCode(answer.Body.Bytes()))
		}
		if name != planted {
			visits.Add(route)
		}
	}
	if got, want := answers[planted], answers["GET /api/v2/asks/{id}"]; got == "" || got != want {
		t.Errorf("the read of an ask that only a case serves is answered %q, want what it is at an address of its own: %q", got, want)
	}
}

func (walk *ownerlessWalk) refuseRepeat(t *testing.T) {
	tour, step := walk.tour, walk.steps[walk.keyed]
	repeated := "ownerless-guard-repeated-" + uuid.NewString()
	for attempt := range 2 {
		answer := tour.Send(t, step.route, step.request.WithID(walk.post), repeated)
		requireOwnerlessRefused(t, "the keyed edit of the ownerless comment", answer, http.StatusForbidden, "THREAD_FORBIDDEN")
		if replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
			t.Errorf("the keyed edit of the ownerless comment, sent %d times, is answered %s %q: a replay of a refusal", attempt+1, contracts.IdempotencyReplayedHeader, replayed)
		}
	}
	var stored int
	if err := tour.Database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, repeated).Scan(&stored); err != nil {
		t.Fatalf("count the request keys under %s: %v", repeated, err)
	}
	if stored != 0 {
		t.Errorf("request_keys holds %d rows under the key the keyed edit of the ownerless comment was sent twice under, want none", stored)
	}
	since := tour.Statements.Mark()
	if answer := tour.Send(t, step.route, step.setup(t, tour), repeated); answer.Code != http.StatusOK || answer.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Errorf("the keyed edit of a comment on an issue under the key the ownerless comment's was refused under: status=%d %s=%q body=%s, want 200, no replay",
			answer.Code, contracts.IdempotencyReplayedHeader, answer.Header().Get(contracts.IdempotencyReplayedHeader), answer.Body.String())
	}
	if !claimedSince(tour.Statements, since, repeated) {
		t.Errorf("the keyed edit of a comment on an issue under %s: the tour's statements show no claim of its key", repeated)
	}
}

func normalizedAnswer(answer *httptest.ResponseRecorder, id, key string) string {
	var headers []string
	for name, values := range answer.Header() {
		headers = append(headers, name+": "+strings.Join(values, ", "))
	}
	slices.Sort(headers)
	whole := strings.ReplaceAll(fmt.Sprintf("%d\n%s\n%s", answer.Code, strings.Join(headers, "\n"), answer.Body.String()), id, "<id>")
	if key == "" {
		return whole
	}
	return strings.ReplaceAll(whole, key, "<key>")
}

func brokerSession(t *testing.T, tour *testserver.RouteTour, token string, projects []string) testserver.TourCaller {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Projects = apitest.TourRecipient, projects
	tour.BrokerTokens.Says(token, answer)
	return testserver.TourCaller{Token: token, Broker: caller}
}

func inactiveBrokerSession(t *testing.T, tour *testserver.RouteTour, token string) testserver.TourCaller {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	tour.BrokerTokens.Says(token, ciphertoken.Introspection{Active: false})
	return testserver.TourCaller{Token: token, Broker: caller}
}

func ownerlessV1Requests() map[string]func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
	alice := testserver.TourPerson("alice")
	on := func(object func(*testing.T, *testserver.RouteTour) string, body any, as testserver.TourCaller) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"id": object(t, tour), "session_id": apitest.TourRecipient}, Body: body, As: as}
		}
	}
	comment := func(t *testing.T, tour *testserver.RouteTour) string { return tour.Comment(t, tour.CommentIssue(t)) }
	mentioned := func(t *testing.T, tour *testserver.RouteTour) string {
		return tour.MentionedComment(t, tour.CommentIssue(t))
	}
	return map[string]func(*testing.T, *testserver.RouteTour) testserver.TourRequest{
		"GET /api/v1/comments/{id}":    on(comment, nil, alice),
		"PATCH /api/v1/comments/{id}":  on(comment, map[string]any{"body": "A toured comment, edited."}, alice),
		"DELETE /api/v1/comments/{id}": on(comment, nil, alice),
		"POST /api/v1/comments/{id}/accept": on(func(t *testing.T, tour *testserver.RouteTour) string {
			return tour.Suggestion(t, tour.Issue(t), true)
		}, map[string]any{}, alice),
		"POST /api/v1/comments/{id}/reject": on(func(t *testing.T, tour *testserver.RouteTour) string {
			return tour.Suggestion(t, tour.Issue(t), false)
		}, map[string]any{}, alice),
		"POST /api/v1/comments/{id}/reopen": on(func(t *testing.T, tour *testserver.RouteTour) string {
			return tour.ResolvedComment(t, tour.CommentIssue(t))
		}, map[string]any{}, alice),
		"POST /api/v1/comments/{id}/resolve": on(comment, map[string]any{}, alice),
		"GET /api/v1/comments/{id}/blocks":   on(comment, nil, alice),
		"GET /api/v1/comments/{id}/history": on(func(t *testing.T, tour *testserver.RouteTour) string {
			return tour.EditedComment(t, tour.CommentIssue(t))
		}, nil, alice),
		"POST /api/v1/comments/{id}/deliveries":               on(mentioned, map[string]any{"delivery": "btw"}, alice),
		"PUT /api/v1/comments/{id}/followers/{session_id}":    on(comment, nil, alice),
		"DELETE /api/v1/comments/{id}/followers/{session_id}": on(comment, nil, alice),
		"POST /api/v1/comments/{id}/reply": on(mentioned, map[string]any{
			"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}, "attempt": 1, "body": "The tour can ship.",
		}, testserver.TourBearer("agent-token")),
	}
}

type ownerlessWalkStep struct {
	route   core.ApiRouteForTest
	name    string
	setup   func(*testing.T, *testserver.RouteTour) testserver.TourRequest
	request testserver.TourRequest
}

func rootedAtAComment(pattern string) bool {
	return pattern == "/comments/{id}" || strings.HasPrefix(pattern, "/comments/{id}/")
}

func addressesAComment(route core.ApiRouteForTest) bool {
	return route.IDs != nil && route.IDs.Kind == "comment" ||
		rootedAtAComment(strings.TrimPrefix(route.Pattern, core.VersionPrefixForTest(route.Version)))
}

func notFoundOf(route core.ApiRouteForTest) (int, string) {
	if route.IDs == nil {
		return 0, ""
	}
	return answerOn(route, route.IDs.NotFound)
}

func answerMembers(t *testing.T, answer *httptest.ResponseRecorder) []string {
	t.Helper()
	if answer.Body.Len() == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(apitest.DecodeBody[map[string]json.RawMessage](t, answer)))
}

func claimedSince(statements *apitest.StatementCounter, since int, key string) bool {
	statements.Mu.Lock()
	defer statements.Mu.Unlock()
	return slices.ContainsFunc(statements.Sent[since:], func(statement apitest.SentStatement) bool {
		return strings.Contains(statement.Sql, "insert into request_keys") && slices.Contains(statement.Args, any(key))
	})
}
