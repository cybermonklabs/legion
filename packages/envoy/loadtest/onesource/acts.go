package onesource

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Acts does what R5 of the spec lists, in a project of its own: a comment, a question, an answer, a
// follow, a closed and a reopened issue, and the command bar.
type Acts struct {
	Client             *Client
	Project            string
	Issue, Moved, Long string
	LongBytes          int
	Person, Token      string
	Quotes, InBlock    string

	Changed [2]string

	shorts int
	every  time.Duration
	next   time.Time
	opened []Call

	mu     sync.Mutex
	done   []Act
	given  map[string]Given
	broken []error
}

// Given is the last answer that a question got: what the program sent, and the time and the act that the
// server gave it.
type Given struct {
	Selected, Text, Person, Session string
	At, Act                         string
}

// Act is one request of these.
type Act struct {
	Name  Word
	Began time.Time
	Took  time.Duration
	Err   error
}

const (
	longestAddress = 512
	named          = "named"
	placedWithin   = time.Minute
	choices        = plainWords + "\n\n:::ask{#choice urgency=\"med\" multiple=\"false\"}\nWhich one?\n\n- First: The first of two.\n- Second: The second of two.\n:::\n"
)

// OpenActs makes the project with its issues and its document.
func OpenActs(ctx context.Context, db *pgx.Conn, client *Client, domain string) (*Acts, error) {
	letters := make([]byte, 6)
	for i := range letters {
		letters[i] = byte('A' + rand.IntN(26))
	}
	a := &Acts{Client: client, Project: "KEPT" + string(letters), Person: "values-kept-10253@" + domain}
	if _, err := client.Do(ctx, post(a.Person, "/api/v1/projects", map[string]string{"key": a.Project, "name": "INFRA-10253 keeps values"})); err != nil {
		return nil, Fail("the project for the writes", err)
	}
	return a, a.open(ctx, db)
}

func (a *Acts) open(ctx context.Context, db *pgx.Conn) error {
	client := a.Client
	for _, person := range []string{a.Person, a.someone(named)} {
		if _, err := client.Do(ctx, get(person, "/api/v1/whoami")); err != nil {
			return Fail("a person of the writes", err)
		}
	}
	for _, to := range []*string{&a.Issue, &a.Moved} {
		answer, err := client.Do(ctx, post(a.Person, "/api/v1/issues", map[string]any{"project": a.Project, "title": plainWords, "spec": plainWords, "force": true}))
		if err != nil {
			return Fail("an issue for the writes", err)
		}
		if *to = inside(answer.Body, "key"); *to == "" {
			return Refuse("the answer to a new issue names no key")
		}
	}
	answer, err := client.Do(ctx, post(a.Person, "/api/v1/me/agent-tokens", map[string]any{"name": "values-kept", "scopes": []string{"person"}}))
	if err != nil {
		return Fail("the token of an agent that acts for a person", err)
	}
	if a.Token = inside(answer.Body, "token"); a.Token == "" {
		return Refuse("the answer to a new token names no token")
	}
	if err := a.long(ctx, db); err != nil {
		return Fail("the document with a long address", err)
	}
	if err := a.places(ctx, db); err != nil {
		return Fail("the questions that stand at a document in two other ways", err)
	}
	return nil
}

func inside(raw []byte, keys ...string) string {
	held := object(raw)
	for _, key := range keys[:len(keys)-1] {
		held, _ = held[key].(map[string]any)
	}
	text, _ := held[keys[len(keys)-1]].(string)
	return text
}

func (a *Acts) long(ctx context.Context, db *pgx.Conn) error {
	name := "a.md"
	for range 2 {
		answer, err := a.Client.Do(ctx, post(a.Person, "/api/v1/projects/"+a.Project+"/artifacts", map[string]string{"name": name, "content": plainWords}))
		if err != nil {
			return err
		}
		a.Long = inside(answer.Body, "artifact", "id")
		if err := db.QueryRow(ctx, `select octet_length(ref_key) from public.artifacts where id::text = $1`, a.Long).Scan(&a.LongBytes); err != nil {
			return Fail("its address", err)
		}
		name = strings.Repeat("b", max(1, longestAddress-a.LongBytes+1)) + ".md"
	}
	if a.LongBytes != longestAddress {
		return Refuse("its address has another length than wanted")
	}
	return nil
}

func (a *Acts) places(ctx context.Context, db *pgx.Conn) error {
	answer, err := a.Client.Do(ctx, post(a.Person, "/api/v1/projects/"+a.Project+"/artifacts", map[string]string{"name": "choices.md", "content": choices}))
	if err != nil {
		return err
	}
	document := inside(answer.Body, "artifact", "id")
	if a.Quotes, err = a.made(ctx, doAsk, post("", onDocument(document, "asks"), by("asks", map[string]any{
		"question": a.words(), "options": []map[string]string{{"label": "First"}, {"label": "Second"}},
		"anchor": map[string]string{"artifact": document, "quote": plainWords},
	}))); err != nil {
		return err
	}
	for end := time.Now().Add(placedWithin); ; {
		var quotes bool
		if err := db.QueryRow(ctx, `select coalesce((select id::text from public.asks where block_artifact_id::text = $1), ''),
			exists(select 1 from public.asks where id::text = $2 and anchor ->> 'artifact_id' = $1)`, document, a.Quotes).Scan(&a.InBlock, &quotes); err != nil {
			return Fail("their rows", err)
		}
		if quotes && a.InBlock != "" {
			a.later(a.closing(a.Quotes), post(a.Person, onAsk(a.InBlock, "resolve"), map[string]string{"kind": "retracted", "reason": undone}))
			return nil
		}
		if time.Now().After(end) {
			return Refuse("no question quotes a passage, or none stands in a block")
		}
		if err := pause(ctx, time.Second); err != nil {
			return err
		}
	}
}

func (a *Acts) do(ctx context.Context, name Word, call Call) (Answer, error) {
	if a.every > 0 {
		if err := pause(ctx, time.Until(a.next)); err != nil {
			return Answer{}, err
		}
		a.next = time.Now().Add(a.every)
	}
	began := time.Now()
	answer, err := a.Client.Do(ctx, call)
	took := time.Since(began)
	if name == doStream && err == nil {
		took = answer.First
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.done = append(a.done, Act{name, began, took, err})
	return answer, err
}

// Done are the requests so far. A stream counts until it opens: it stays open for as long as a model answers.
func (a *Acts) Done() []Act {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.done
}

func (a *Acts) made(ctx context.Context, name Word, call Call) (string, error) {
	answer, err := a.do(ctx, name, call)
	if err != nil {
		return "", err
	}
	return idIn(answer.Body)
}

func by(session string, body map[string]any) map[string]any {
	body["actor"] = map[string]string{"kind": "session", "id": "values-kept-" + session}
	return body
}

const (
	doComment, doReply                Word = "write a comment", "reply to a comment as an agent"
	doAsk, doRead                     Word = "ask", "read a question"
	doAnswer, doAnswerFor             Word = "answer as a person", "answer as an agent for a person"
	doFollow, doUnfollow              Word = "follow", "unfollow"
	doClose, doReopen                 Word = "close an issue with a question", "reopen it"
	doShort, doStream, doCancel       Word = "ask for a short answer", "open its stream", "cancel a short answer"
	doQueue, doQueueNext, doStopQueue Word = "queue a run", "queue a run that continues one", "stop a queued run"
)

var besideActs = []Word{
	doComment, doReply, doAsk, doRead, doAnswer, doAnswerFor, doFollow, doUnfollow, doClose, doReopen, doShort, doStream, doCancel, doQueue, doStopQueue,
}

func (a *Acts) words() string {
	return plainWords + " for [@Named](dispatch://person/" + a.someone(named) + ")"
}

func (a *Acts) ask(ctx context.Context, on string) (string, error) {
	id, err := a.made(ctx, doAsk, post("", on, by("asks", map[string]any{
		"question": a.words(), "options": []map[string]string{{"label": "First"}, {"label": "Second"}},
	})))
	if err == nil {
		a.later(a.closing(id))
	}
	return id, err
}

func (a *Acts) closing(ask string) Call {
	return post("", onAsk(ask, "resolve"), by("asks", map[string]any{"kind": "retracted", "reason": undone}))
}

func (a *Acts) later(closing ...Call) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.opened = append(a.opened, closing...)
}

func (a *Acts) answer(ctx context.Context, id string, selected string, agent bool) error {
	held, err := a.do(ctx, doRead, get(a.Person, onAsk(id)))
	if err != nil {
		return err
	}
	var now struct {
		Ask struct {
			EditedAt any `json:"edited_at"`
			Answer   *struct {
				At any `json:"at"`
			} `json:"answer"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(held.Body, &now); err != nil {
		return Refuse("a question is no object")
	}
	given := Given{Selected: selected, Text: a.words(), Person: a.Person}
	body := map[string]any{"selected": []string{selected}, "text": given.Text, "expected_edited_at": now.Ask.EditedAt}
	if now.Ask.Answer != nil {
		body["expected_answer_at"] = now.Ask.Answer.At
	}
	call, name := post(a.Person, onAsk(id, "answer"), body), doAnswer
	if agent {
		given.Session = "values-kept-answers"
		call.Token, call.Body, name = a.Token, by("answers", body), doAnswerFor
	}
	made, err := a.do(ctx, name, call)
	if err != nil {
		return err
	}
	said := shown(aQuestion, map[string]any{"ask": object(made.Body)}, nil)
	given.At, given.Act = said[factAnswered], said[factAct]
	if session, _ := object([]byte(given.Act))["session"].(string); session != given.Session || given.At == nothing || given.At == canonical("") {
		return Refuse("the server names another act or no time for an answer")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.given == nil {
		a.given = map[string]Given{}
	}
	a.given[id] = given
	return nil
}

// Answered are the questions that got an answer, each with the last one.
func (a *Acts) Answered() map[string]Given {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.given)
}

func (a *Acts) follow(ctx context.Context, id, session string, on bool) error {
	call, name := Call{Method: http.MethodPut, Path: onAsk(id, "followers", url.PathEscape("values-kept-"+session)), Body: by(session, map[string]any{})}, doFollow
	if !on {
		call.Method, name = http.MethodDelete, doUnfollow
	}
	_, err := a.do(ctx, name, call)
	return err
}

func (a *Acts) move(ctx context.Context, name Word, status string) error {
	_, err := a.do(ctx, name, Call{Method: http.MethodPatch, Path: "/api/v1/issues/" + a.Moved, Person: a.Person, Body: map[string]string{"status": status}})
	return err
}

func (a *Acts) someone(who string) string { return who + "-" + a.Person }

func (a *Acts) queue(ctx context.Context, who string, more ...string) (string, error) {
	body, name := map[string]any{"words": plainWords, "context": map[string]string{"project": a.Project}}, doQueue
	if len(more) > 0 {
		body["continues"], name = more[0], doQueueNext
	}
	id, err := a.made(ctx, name, post(who, "/api/v2/going-runs", body))
	if err == nil {
		a.later(stopped(who, id))
	}
	return id, err
}

func (a *Acts) short(ctx context.Context, who string) (string, error) {
	if a.every > 0 {
		if a.shorts == 0 {
			return "", errEnough
		}
		a.shorts--
	}
	return a.made(ctx, doShort, post(who, "/api/v2/going-requests", map[string]string{"words": plainWords, "project": a.Project}))
}

func (a *Acts) stream(ctx context.Context, who, id string) error {
	_, err := a.do(ctx, doStream, get(who, "/api/v2/going-requests/"+id+"/stream"))
	return err
}

func (a *Acts) cancel(ctx context.Context, who, id string) error {
	_, err := a.do(ctx, doCancel, Call{Method: http.MethodPut, Path: "/api/v2/going-requests/" + id + "/cancellation", Person: who, Body: map[string]string{"reason": "stopped"}})
	return err
}

// Seeded are the ids of what Seed wrote.
type Seeded struct {
	ByAgent, Again string
	Comment        string
}

// Seed writes the rows of the check's first step.
func (a *Acts) Seed(ctx context.Context) (out Seeded, err error) {
	on := onDocument(a.Long, "asks")
	if out.Comment, err = a.made(ctx, doComment, post(a.Person, onDocument(a.Long, "comments"), map[string]string{"body": a.words()})); err != nil {
		return out, err
	}
	if out.ByAgent, err = a.ask(ctx, on); err != nil {
		return out, err
	}
	for _, step := range []func() error{
		func() error { return a.follow(ctx, out.ByAgent, "leaves", true) },
		func() error { return a.follow(ctx, out.ByAgent, "leaves", false) },
		func() error { return a.follow(ctx, out.ByAgent, "stays", true) },
		func() error { return a.answer(ctx, out.ByAgent, "First", true) },
		func() (err error) { out.Again, err = a.ask(ctx, on); return err },
		func() error { return a.answer(ctx, out.Again, "First", true) },
		func() error { return a.answer(ctx, out.Again, "Second", false) },
		func() (err error) { a.Changed[1], err = a.ask(ctx, onIssue(a.Moved, "asks")); return err },
		func() (err error) { a.Changed[0], err = a.ask(ctx, onIssue(a.Issue, "asks")); return err },
	} {
		if err := step(); err != nil {
			return out, err
		}
	}
	first, err := a.queue(ctx, a.Person)
	if err != nil {
		return out, err
	}
	if _, err := a.do(ctx, doStopQueue, stopped(a.Person, first)); err != nil {
		return out, err
	}
	if _, err := a.queue(ctx, a.Person, first); err != nil {
		return out, err
	}
	_, err = a.queue(ctx, a.someone("one"))
	return out, err
}

// ShortAnswers asks for n of them and reads each to its end. One is cancelled, and an agent asks for
// one in the name of the person.
func (a *Acts) ShortAnswers(ctx context.Context, n int) error {
	const people = 8
	failed := make(chan error, people)
	for p := range people {
		go func() {
			failed <- func() error {
				who := a.someone(fmt.Sprintf("short%d", p))
				for range (n - 2 + people - 1 - p) / people {
					id, err := a.short(ctx, who)
					if err == nil {
						err = a.stream(ctx, who, id)
					}
					if err != nil {
						return err
					}
				}
				return nil
			}()
		}()
	}
	var first error
	for range people {
		if err := <-failed; err != nil && first == nil {
			first = err
		}
	}
	if first != nil {
		return first
	}
	who := a.someone("cancels")
	id, err := a.short(ctx, who)
	if err == nil {
		err = a.cancel(ctx, who, id)
	}
	if err != nil {
		return err
	}
	call := post("", "/api/v2/going-requests", map[string]string{"words": plainWords, "project": a.Project})
	call.Token = a.Token
	if id, err = a.made(ctx, doShort, call); err != nil {
		return err
	}
	read := get("", "/api/v2/going-requests/"+id+"/stream")
	read.Token = a.Token
	_, err = a.do(ctx, doStream, read)
	return err
}

const streamsAtOnce = 4

func (a *Acts) streams() (loops []func(ctx context.Context) error) {
	for n := range streamsAtOnce {
		who, first := a.someone(fmt.Sprintf("asks%d", n)), time.Duration(n)*betweenStreams
		loops = append(loops, func(ctx context.Context) error {
			if err := pause(ctx, first); err != nil {
				return err
			}
			first = 0
			id, err := a.short(ctx, who)
			if err != nil {
				return err
			}
			return a.stream(ctx, who, id)
		})
	}
	return loops
}

const followsOfOne = 16

func (a *Acts) followsInTurn() func(ctx context.Context) error {
	followed, rounds := a.Changed[0], 0
	return func(ctx context.Context) error {
		if rounds > 0 && rounds%followsOfOne == 0 {
			id, err := a.ask(ctx, onIssue(a.Issue, "asks"))
			if err != nil {
				return err
			}
			followed = id
		}
		session := fmt.Sprintf("follows-%d", rounds/followsOfOne)
		rounds++
		if err := a.follow(ctx, followed, session, true); err != nil {
			return err
		}
		return a.follow(ctx, followed, session, false)
	}
}

func (a *Acts) loops() []func(ctx context.Context) error {
	return append(a.streams(), []func(ctx context.Context) error{
		func(ctx context.Context) error {
			id, err := a.made(ctx, doComment, post(a.Person, onIssue(a.Issue, "comments"), map[string]string{"body": a.words()}))
			if err != nil {
				return err
			}
			reply := by("replies", map[string]any{"body": a.words(), "reply_to": id})
			_, err = a.made(ctx, doReply, post("", onIssue(a.Issue, "comments"), reply))
			return err
		},
		func(ctx context.Context) error {
			id, err := a.ask(ctx, onIssue(a.Issue, "asks"))
			if err == nil {
				err = a.answer(ctx, id, "First", false)
			}
			if err != nil {
				return err
			}
			return a.answer(ctx, id, "Second", true)
		},
		func(ctx context.Context) error {
			id, err := a.ask(ctx, onDocument(a.Long, "asks"))
			if err == nil {
				err = a.answer(ctx, id, "First", true)
			}
			if err != nil {
				return err
			}
			return a.answer(ctx, id, "Second", false)
		},
		a.followsInTurn(),
		func(ctx context.Context) error {
			who := a.someone("cancels")
			id, err := a.short(ctx, who)
			if err != nil {
				return err
			}
			return a.cancel(ctx, who, id)
		},
		func(ctx context.Context) error {
			who := a.someone("queues")
			id, err := a.queue(ctx, who)
			if err != nil {
				return err
			}
			_, err = a.do(ctx, doStopQueue, stopped(who, id))
			return err
		},
		func(ctx context.Context) error {
			if err := a.move(ctx, doClose, "done"); err != nil {
				return err
			}
			return a.move(ctx, doReopen, "todo")
		},
	}...)
}

const (
	betweenActs    = 5 * time.Millisecond
	betweenStreams = 700 * time.Millisecond
)

// Beside repeats every act for as long as do takes, and before and after it for a while, which shows
// how long the acts take by themselves. It gives the moments at which do began and ended.
func (a *Acts) Beside(ctx context.Context, before, after time.Duration, do func() error) (began, ended time.Time, err error) {
	return a.repeat(ctx, a.loops(), before, after, do)
}

func (a *Acts) repeat(ctx context.Context, loops []func(context.Context) error, before, after time.Duration, do func() error) (began, ended time.Time, err error) {
	over := make(chan struct{})
	var acting sync.WaitGroup
	for _, loop := range loops {
		acting.Go(func() {
			for {
				select {
				case <-over:
					return
				case <-ctx.Done():
					return
				case <-time.After(betweenActs):
				}
				if err := loop(ctx); err != nil {
					a.broke(err)
				}
			}
		})
	}
	defer func() { close(over); acting.Wait() }()
	if err := pause(ctx, before); err != nil {
		return began, ended, err
	}
	began = time.Now()
	err = do()
	ended = time.Now()
	if err == nil {
		err = pause(ctx, after)
	}
	return began, ended, err
}

func (a *Acts) broke(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.broken = append(a.broken, err)
}

// Broken are the failures at which the acts of Beside began again.
func (a *Acts) Broken() []error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.broken
}

// Waited is how the acts of one name went, beside something and without it.
type Waited struct {
	Name                    Word
	Outside, Inside, Failed int
	LongestOut, LongestIn   time.Duration
	Why                     error
}

// Alongside are the acts beside one migration. Two migrations that end between two looks share theirs, and
// an act that met two counts for both.
type Alongside struct {
	Version int64   `json:"version"`
	Acts    int     `json:"acts"`
	Longest float64 `json:"longest_ms"`
	Kind    string  `json:"kind,omitempty"`
}

// AlongsideEach gives the longest act beside each migration, from the end of the migration before it on.
func AlongsideEach(acts []Act, began time.Time, versions []Version) (all []Alongside) {
	for i, version := range versions {
		if i > 0 && versions[i-1].Seen.Before(version.Seen) {
			began = versions[i-1].Seen
		}
		met := Alongside{Version: version.Version}
		for _, one := range WaitedFor(acts, began, version.Seen) {
			met.Acts += one.Inside
			if took := milliseconds(one.LongestIn); took > met.Longest {
				met.Longest, met.Kind = took, string(one.Name)
			}
		}
		all = append(all, met)
	}
	return all
}

// WaitedFor sorts the acts by whether they met the time from began to ended.
func WaitedFor(acts []Act, began, ended time.Time) []Waited {
	var out []Waited
	place := map[Word]int{}
	for _, act := range acts {
		at, known := place[act.Name]
		if !known {
			at = len(out)
			place[act.Name], out = at, append(out, Waited{Name: act.Name})
		}
		one := &out[at]
		if act.Began.Before(ended) && act.Began.Add(act.Took).After(began) {
			one.Inside++
			one.LongestIn = max(one.LongestIn, act.Took)
		} else {
			one.Outside++
			one.LongestOut = max(one.LongestOut, act.Took)
		}
		if act.Err != nil {
			if one.Failed++; one.Why == nil {
				one.Why = act.Err
			}
		}
	}
	return out
}
