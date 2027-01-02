//go:build testhooks

package sight_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	authoredWord    = "zephyrine"
	authorOfNothing = "session-of-nothing"
	authorAgent     = "session-of-entries"
	authorDaemon    = contracts.LegionDaemonSessionPrefix + apitest.PrivateTestProject
	authorUnplaced  = contracts.LegionDaemonSessionPrefix + "NOPE"
)

type authored struct{ issue, ask, comment, message string }

type authorFilterRig struct {
	*testserver.PrivateProjectRig
	issue   string
	entries map[string]authored
	cut     asof.Cut
}

func newAuthorFilterRig(t *testing.T, private bool) *authorFilterRig {
	t.Helper()
	rig := &authorFilterRig{PrivateProjectRig: testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{}), entries: map[string]authored{}}
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(authorDaemon, daemon)
	rig.issue = rig.Issue(t, apitest.BrokerTestProject, "An issue that everyone reads", nil)
	for _, author := range []string{authorDaemon, authorUnplaced, authorAgent} {
		write := func(path, member string, body map[string]any) string {
			t.Helper()
			body["actor"] = map[string]any{"kind": "session", "id": author}
			response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, body)
			apitest.RequireTaken(t, author+" writes at "+path, response, http.StatusCreated)
			value, _ := apitest.DecodeBody[map[string]any](t, response)[member].(string)
			return value
		}
		on := "/api/v1/issues/" + rig.issue
		rig.entries[author] = authored{
			issue:   write("/api/v1/issues", "key", map[string]any{"project": apitest.BrokerTestProject, "title": "The " + authoredWord + " of " + author, "force": true}),
			ask:     write(on+"/asks", "id", map[string]any{"question": "Where is the " + authoredWord + "?"}),
			comment: write(on+"/comments", "id", map[string]any{"body": "A note on the " + authoredWord + "."}),
			message: write(on+"/messages", "id", map[string]any{"body": "The " + authoredWord + " arrived."}),
		}
	}
	if private {
		rig.MakePrivate(t)
	}
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	testserver.SafeHorizon(t, rig.Served)
	rig.cut = apitest.DatabaseCut(t, rig.Database)
	apitest.FillTextVersionsPast(t, rig.Database, rig.cut)
	return rig
}

type authorReader struct {
	name string
	sees bool
	read func(t *testing.T, path string) *httptest.ResponseRecorder
}

func (rig *authorFilterRig) person(login string) func(t *testing.T, path string) *httptest.ResponseRecorder {
	return func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
	}
}

func (rig *authorFilterRig) agent(token string) func(t *testing.T, path string) *httptest.ResponseRecorder {
	return func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Send(t, token, http.MethodGet, path, nil)
	}
}

type authoredList struct {
	name, path string
	holds      func(authored) string
	past       bool
}

func (list authoredList) by(author string, entries authored) string {
	return strings.Replace(list.path, "{issue}", entries.issue, 1) + url.QueryEscape(author)
}

func (rig *authorFilterRig) lists() []authoredList {
	on := func(version, list string) string { return "/api/" + version + "/issues/" + rig.issue + "/" + list }
	issue := func(entries authored) string { return `"id":"` + entries.issue + `"` }
	ask := func(entries authored) string { return entries.ask }
	comment := func(entries authored) string { return entries.comment }
	message := func(entries authored) string { return entries.message }
	search := "?limit=50&q=" + authoredWord + "&author="
	return []authoredList{
		{name: "open asks", path: "/api/v1/asks/open?since=2026-01-01T00:00:00Z&author_session=", holds: ask, past: true},
		{name: "asks", path: "/api/v2/asks?sort=created_at&author_session=", holds: ask, past: true},
		{name: "asks of every state", path: "/api/v2/asks?state=all&include=thread&author_session=", holds: ask},
		{name: "the count of asks", path: "/api/v2/asks?limit=1&offset=40&sort=created_at&author_session=", holds: func(authored) string { return `"count":1,` }, past: true},
		{name: "asks of an issue", path: on("v1", "asks?order=activity&author="), holds: ask},
		{name: "ask threads", path: on("v2", "ask-threads?author="), holds: ask},
		{name: "comments of an issue", path: on("v1", "comments?order=activity&author="), holds: comment},
		{name: "comment threads", path: on("v2", "comment-threads?author="), holds: comment},
		{name: "messages of an issue", path: on("v1", "messages?order=activity&author="), holds: message},
		{name: "message threads", path: on("v2", "message-threads?author="), holds: message},
		{name: "search", path: "/api/v1/search" + search, holds: ask, past: true},
		{name: "search results", path: "/api/v1/search/results" + search, holds: comment, past: true},
		{name: "search results on v2", path: "/api/v2/search-results" + search, holds: message},
		{name: "search by an issue's key", path: "/api/v1/search/results?q={issue}&author=", holds: issue, past: true},
	}
}

var (
	membersOfOneRead = regexp.MustCompile(`"(?:as_of|took_ms|search_id)":(?:"[^"]*"|\d+),?`)
	authorAsked      = regexp.MustCompile(`(?:^\{"session_id"|"author"):"[^"]*",?`)
)

type authoredAnswer struct {
	status int
	header http.Header
	body   string
}

func answerBesideItsTime(response *httptest.ResponseRecorder) authoredAnswer {
	header := maps.Clone(response.Header())
	for _, name := range []string{"ETag", "Content-Length", contracts.DispatchAsOfHeader} {
		header.Del(name)
	}
	return authoredAnswer{response.Code, header, membersOfOneRead.ReplaceAllString(response.Body.String(), "")}
}

func (answer authoredAnswer) besideItsAuthor() authoredAnswer {
	answer.body = authorAsked.ReplaceAllString(answer.body, "")
	return answer
}

func (answer authoredAnswer) String() string {
	return fmt.Sprintf("%d %v %s", answer.status, answer.header, answer.body)
}

func TestAnAuthorFilterFollowsTheAuthorShown(t *testing.T) {
	t.Parallel()
	rig := newAuthorFilterRig(t, true)
	readers := []authorReader{
		{"a person outside the project", false, rig.person(apitest.UnlistedPerson)},
		{"an agent whose token names another project", false, rig.agent(apitest.ScopedToken)},
		{"a person of the project", true, rig.person(apitest.ListedPerson)},
		{"an agent whose token names the project", true, rig.agent(apitest.NamingToken)},
		{"the project's daemon", true, rig.agent(authorDaemon)},
	}
	for _, list := range rig.lists() {
		for _, past := range []bool{false, true} {
			if past && !list.past {
				continue
			}
			for _, reader := range readers {
				t.Run(fmt.Sprintf("%s by %s, at a past time %t", list.name, reader.name, past), func(t *testing.T) {
					t.Parallel()
					read := func(author, of string) authoredAnswer {
						path := list.by(author, rig.entries[of])
						if past {
							path = testserver.WithAsOf(t, path, rig.cut)
						}
						return answerBesideItsTime(reader.read(t, path))
					}
					for author, finds := range map[string]bool{authorAgent: true, authorDaemon: reader.sees, authorUnplaced: false} {
						answer, nothing := read(author, author), read(authorOfNothing, author)
						if nothing.status != http.StatusOK {
							t.Fatalf("the list of an id that wrote nothing: %s", nothing)
						}
						if want := list.holds(rig.entries[author]); finds && (answer.status != http.StatusOK || !strings.Contains(answer.body, want)) {
							t.Errorf("the list of %s: %s, want %s in it", author, answer, want)
						}
						if !finds && !reflect.DeepEqual(answer.besideItsAuthor(), nothing.besideItsAuthor()) {
							t.Errorf("the list of %s:\n%s\nand of an id that wrote nothing:\n%s", author, answer, nothing)
						}
					}
					if reader.sees {
						return
					}
					if answer, none := read(authorDaemon, authorDaemon), read(authorUnplaced, authorDaemon); !reflect.DeepEqual(answer, none) {
						t.Errorf("the list of the daemon of another project:\n%s\nand of one that does not exist:\n%s", answer, none)
					}
				})
			}
		}
	}
}

// TestAnAuthorFilterFindsTheDaemonOfNoProjectWhereNoneIsPrivate: a reader who sees every row is shown each author by its id.
func TestAnAuthorFilterFindsTheDaemonOfNoProjectWhereNoneIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newAuthorFilterRig(t, false)
	read, entries := rig.person(apitest.UnlistedPerson), rig.entries[authorUnplaced]
	for _, list := range rig.lists() {
		t.Run(list.name, func(t *testing.T) {
			answer, want := read(t, list.by(authorUnplaced, entries)), list.holds(entries)
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), want) {
				t.Errorf("the list of %s: %d %s, want %s in it", authorUnplaced, answer.Code, answer.Body, want)
			}
		})
	}
}

func TestTheAuthorOfAFilterIsOneRuleInGoAndInSQL(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for reader, viewer := range map[string]model.Viewer{
		"the server":               *model.ServerViewer,
		"a reader of every row":    {Open: true},
		"an open reader":           {Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}},
		"a restricted reader":      {Restricted: true, AnyPrivate: true},
		"a reader of the project":  {Open: true, AnyPrivate: true, Sees: []string{apitest.PrivateTestProject}},
		"the daemon of no project": {Session: authorUnplaced, AnyPrivate: true},
	} {
		for _, author := range []string{authorAgent, authorDaemon, authorUnplaced} {
			var passes bool
			if err := database.Pool.QueryRow(t.Context(), `select `+access.NamedAuthorClause("$2::text", "$1"), access.VisibilityArgument(viewer), author).Scan(&passes); err != nil {
				t.Fatalf("the clause for %s and %s: %v", reader, author, err)
			}
			if asked := core.AuthorAsked(viewer, author); passes != (asked == author) {
				t.Errorf("for %s the clause passes %s: %t, and the filter in Go is %q", reader, author, passes, asked)
			}
		}
	}
}
