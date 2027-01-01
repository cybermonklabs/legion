//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	theReadersRights = "VisibleProjectsSQL */"
	theListOfAnswers = "from decline_ids x"
)

func TestSessionAnswersAtACutAreThoseOfOneReaderWhenAProjectTurnsPrivateMeanwhile(t *testing.T) {
	t.Parallel()
	eachAnswersAtACut(t, func(t *testing.T, w *answersAtACut, read cutRead) {
		whole, left := w.steady(t, read)
		for when, statement := range map[string]string{"the reader's rights were read": theReadersRights, "the answers were listed": theListOfAnswers} {
			if got := w.readWith(t, "bob", read, statement, w.close); got != whole && got != left {
				t.Errorf("ANS turned private once %s, and the nonmember's answer is\n%s\nwant the one while ANS is public\n%s\nor the one while it is private\n%s", when, got, whole, left)
			}
			if next := w.read(t, w.Handler, "bob", read); next != left {
				t.Errorf("the nonmember's next answer is\n%s\nwant\n%s", next, left)
			}
			w.open(t)
			if got := w.readWith(t, "alice", read, statement, w.close); got != whole {
				t.Errorf("ANS turned private once %s, and the member's answer is\n%s\nwant\n%s", when, got, whole)
			}
			w.open(t)
		}
	})
}

func TestSessionAnswersAtACutStayAsListedWhenAProjectTurnsPrivateAfterwards(t *testing.T) {
	t.Parallel()
	eachAnswersAtACut(t, func(t *testing.T, w *answersAtACut, read cutRead) {
		whole, _ := w.steady(t, read)
		for _, login := range []string{"bob", "alice"} {
			if got := w.readWith(t, login, read, theListOfAnswers, w.close); got != whole {
				t.Errorf("ANS turned private once %s's answers were listed, and the answer is\n%s\nwant\n%s", login, got, whole)
			}
			w.open(t)
		}
	})
}

func TestSessionAnswersAtACutAreWholeOrLackAProjectThatTurnsPublic(t *testing.T) {
	t.Parallel()
	eachAnswersAtACut(t, func(t *testing.T, w *answersAtACut, read cutRead) {
		whole, left := w.steady(t, read)
		statements := map[string]string{"the reader's rights were read": theReadersRights}
		if agentIsSeen := read.left > 0; agentIsSeen {
			statements["the answers were listed"] = theListOfAnswers
		}
		for when, statement := range statements {
			w.close(t)
			if got := w.readWith(t, "bob", read, statement, w.open); got != left {
				requireAnswers(t, "the nonmember, for whom ANS turned public once "+when+",", got, read.items, read.words...)
			}
			w.close(t)
			if got := w.readWith(t, "alice", read, statement, w.open); got != whole {
				t.Errorf("ANS turned public once %s, and the member's answer is\n%s\nwant\n%s", when, got, whole)
			}
		}
	})
}

func TestSessionAnswersAtACutOfAPrivateTimeAreListedOnceTheProjectIsPublic(t *testing.T) {
	t.Parallel()
	eachAnswersAtACut(t, func(t *testing.T, w *answersAtACut, read cutRead) {
		w.close(t)
		w.cut = apitest.DatabaseCut(t, w.Database)
		whole, _ := w.steady(t, read)
		if member := w.read(t, w.Handler, "alice", read); member != whole {
			t.Errorf("the nonmember reads\n%s\nand the member\n%s\nwant the same", whole, member)
		}
	})
}

func TestSessionAnswersV2AtACutHideAFilePostOfASessionPlacedLater(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served}
	for _, login := range []string{"alice", "bob"} {
		testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
	}
	apitest.SeedExec(t, f.Database, "record the session that reads its answers", `insert into agent_sessions (id) values ($1)`, apitest.AnswersSession)
	apitest.SeedExec(t, f.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	comment := apitest.SeedConversationFileComment(t, f.Database)
	apitest.SeedExec(t, f.Database, "a comment on one session's file, delivered to another session", `
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'comment.created', author, to_jsonb(c), true, now(), array[$2::text]
		from comments c where id = $1`, comment, contracts.LegacyAgentSubject(apitest.AnswersSession))
	f.PublishedRecipient(t, "comment.created", comment, apitest.AnswersSession)
	rig.Settle(t)
	w := &answersAtACut{AnswersFixture: f, cut: apitest.DatabaseCut(t, f.Database)}
	requireListed := func(when, login string, want int) {
		t.Helper()
		requireAnswers(t, login+" "+when, w.read(t, w.Handler, login, cutRead{version: "v2", session: apitest.AnswersSession}), want)
	}
	requireListed("before the file's session is placed", "bob", 1)
	apitest.CreateInteractionIssue(t, f.Handler, "LATER", "A project made after the cut", "The issue's spec.")
	makeProjectPrivate(t, f, "LATER")
	requireListed("once the later project is private", "bob", 1)
	apitest.SeedExec(t, f.Database, "place the file's session in the later project",
		`insert into session_projects (session_id, project_key) values ($1, 'LATER')`, apitest.ConversationSession)
	requireListed("once the file's session works in a later private project", "bob", 0)
	requireListed("once the file's session works in a later private project", "alice", 1)
}

type answersAtACut struct {
	*testserver.AnswersFixture
	hook *apitest.StatementHook
	cut  asof.Cut
}

type cutRead struct {
	version, session string
	items, left      int
	words, agent     []string
}

func eachAnswersAtACut(t *testing.T, check func(*testing.T, *answersAtACut, cutRead)) {
	t.Helper()
	for world, another := range map[string]bool{"no other project is private": false, "another project is private": true} {
		t.Run(world, func(t *testing.T) {
			t.Parallel()
			w := newAnswersAtACut(t, another)
			for _, version := range []string{"v1", "v2"} {
				for placed, read := range map[string]cutRead{
					"an agent of a public project": {session: apitest.AnswersSession, items: 4, left: 1, words: []string{
						"ANS", "Private publication", "Which database backs the private queue?", "Postgres", "The private queue needs an index.",
						"The private queue needs a vacuum.",
					}, agent: []string{originTitles[agentOfBoth], readersPlace}},
					"an agent of the project": {session: apitest.AnswersOther, items: 1, words: []string{
						"ANS", "Private publication", "Which database backs the private queue?", "Postgres",
					}},
				} {
					read.version = version
					t.Run(version+" "+placed, func(t *testing.T) { check(t, w, read) })
				}
			}
		})
	}
}

func newAnswersAtACut(t *testing.T, anotherIsPrivate bool) *answersAtACut {
	t.Helper()
	hook := &apitest.StatementHook{Request: "the read of the answers"}
	rig := testserver.NewTracedAsOfRig(t, testserver.TestServerOptions{RecipientsAtCommit: true, Tracer: hook})
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served}
	testserver.SeedMember(t, f.Database, f.Deps, "bob", "full", "")
	apitest.SeedExec(t, f.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	if anotherIsPrivate {
		apitest.CreateInteractionIssue(t, f.Handler, "SHUT", "Another private matter", "The issue's spec.")
		makeProjectPrivate(t, f, "SHUT")
	}
	f.Issue = apitest.CreateInteractionIssue(t, f.Handler, "OPEN", "Public handbook", "The issue's spec.").Key
	f.Route(t, "session:"+apitest.AnswersSession)
	remark := f.Comment(t, map[string]any{"body": "The quay is dry."}, "alice")
	f.Issue = apitest.CreateInteractionIssue(t, f.Handler, "ANS", "Private publication", "The issue's spec.").Key
	f.Route(t, "session:"+apitest.AnswersSession)
	f.Answer(t, f.Ask(t, apitest.AnswersOther, "Which database backs the private queue?"), []string{"Postgres"}, "Postgres", nil)
	f.Comment(t, map[string]any{"body": "The private queue needs an index."}, "alice")
	f.Message(t, map[string]any{"body": "The private queue needs a vacuum."}, "alice")
	apitest.SeedExec(t, f.Database, "the agent through which alice made the public remark", `
		update comments set author = author || jsonb_build_object('act', jsonb_build_object('session', $2::text),
			'origin', jsonb_build_object('session_title', $3::text, 'cwd', $4::text)) where id = $1::uuid`,
		remark, agentOfBoth, originTitles[agentOfBoth], readersPlace)
	apitest.SeedExec(t, f.Database, "the projects that the agents work in",
		`insert into session_projects (session_id, project_key) values ($1, 'OPEN'), ($2, 'OPEN'), ($2, 'ANS') on conflict do nothing`,
		apitest.AnswersSession, agentOfBoth)
	rig.Settle(t)
	return &answersAtACut{AnswersFixture: f, hook: hook, cut: apitest.DatabaseCut(t, f.Database)}
}

func (w *answersAtACut) close(t *testing.T) {
	t.Helper()
	makeAnswersProjectPrivate(t, w.AnswersFixture)
}

func (w *answersAtACut) open(t *testing.T) {
	t.Helper()
	apitest.AccessWrite(t, w.Database, "make ANS public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.Deps.Events, "ANS", model.ProjectPublic, model.BrowserActor("alice"))
		return err
	})
}

func (w *answersAtACut) read(t *testing.T, handler http.Handler, login string, read cutRead) string {
	t.Helper()
	target := testserver.WithAsOf(t, "/api/"+read.version+"/agents/"+read.session+"/answers", w.cut)
	answer := apitest.WantStatus(t, login+"'s read", apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login), http.StatusOK)
	if absent := answer.Header().Get(contracts.DispatchAsOfAbsentHeader); absent != "" {
		t.Fatalf("%s's read says that %s is absent: %s", login, absent, answer.Body)
	}
	return answer.Body.String()
}

func (w *answersAtACut) readWith(t *testing.T, login string, read cutRead, statement string, change func(*testing.T)) string {
	t.Helper()
	sent := 0
	w.hook.SQL = statement
	w.hook.After = func() {
		if sent++; sent == 1 {
			change(t)
		}
	}
	body := w.read(t, w.hook.On(w.Handler), login, read)
	w.hook.After = nil
	if sent == 0 {
		t.Fatalf("%s's read sent no statement that holds %q, so nothing changed meanwhile: %s", login, statement, body)
	}
	return body
}

func (w *answersAtACut) steady(t *testing.T, read cutRead) (whole, left string) {
	t.Helper()
	w.close(t)
	left = w.read(t, w.Handler, "bob", read)
	requireAnswers(t, "the nonmember, while ANS is private,", left, read.left)
	words := slices.Concat(read.words, read.agent)
	requireAnswers(t, "the member, while ANS is private,", w.read(t, w.Handler, "alice", read), read.items, words...)
	w.open(t)
	whole = w.read(t, w.Handler, "bob", read)
	requireAnswers(t, "the nonmember, while ANS is public,", whole, read.items, words...)
	for _, word := range words {
		if strings.Contains(left, word) {
			t.Errorf("the nonmember reads %q while ANS is private: %s", word, left)
		}
	}
	return whole, left
}

func requireAnswers(t *testing.T, who, body string, want int, words ...string) {
	t.Helper()
	if list := apitest.DecodeAnswer[displaymodel.SessionAnswersResponse](t, []byte(body)); list.Items == nil || len(list.Items) != want || list.Total != want {
		t.Fatalf("%s reads %d items of %d, want %d: %s", who, len(list.Items), list.Total, want, body)
	}
	for _, word := range words {
		if !strings.Contains(body, word) {
			t.Fatalf("%s does not read %q: %s", who, word, body)
		}
	}
}
