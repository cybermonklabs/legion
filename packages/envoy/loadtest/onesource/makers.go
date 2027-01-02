package onesource

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Single is what a shop has for the requests that are measured alone: the largest project without an open outage, the
// person whose agents have the most to read, tokens that name a session, and the address of a server for the rooms of
// the documents, or none. Taken are the issues that others use, and Follower is the session with the most follows.
type Single struct {
	Project  string
	Reader   string
	Tokens   *Tokens
	DB       *pgx.Conn
	Rooms    string
	Taken    []string
	Follower string

	outage int64
	shut   string
}

const (
	onLargestIssue = "open issue #1"
	onLargest      = "#1"
	ofItsOwn       = "all"

	lensesOnOne = 20
	quietly     = "aside"
	askedChange = "changes_requested"
	statusTodo  = "todo"
	statusDone  = "done"
	statusGoing = "in_progress"

	eventsSeen Word = "the events for a person who does not see everything"
)

func requestsAlone() []Write {
	return []Write{
		{Name: "a direct message that is accepted", Alone: ofItsOwn, Make: rightBefore((*Shop).accepted)},
		{Name: "a reply to a message", Alone: onLargestIssue, Make: each(func(ctx context.Context, s *Shop) (Call, error) {
			id, err := s.message(ctx, map[string]string{"body": plainWords, "target": "session:" + s.Session, "delivery": quietly})
			return s.proven(post("", onMessage(id, "reply"), s.agent(map[string]any{"attempt": 1, "body": undone}))), err
		})},
		{Name: "a status that an agent writes", Alone: onLargestIssue, Make: rightBefore((*Shop).moved)},
		{Name: "a declined question", Alone: onLargestIssue, Make: onOne((*Shop).question, func(s *Shop, id string) Call {
			return post(s.Person, onAsk(id, "decline"), map[string]string{"note": undone})
		})},
		{Name: "a comment by a person, by its later address", Alone: onLargestIssue, Make: always(func(s *Shop) Call {
			return post(s.Person, "/api/v2/issues/"+s.issue()+"/comments", body())
		})},
		{Name: "a follow of a thread", Alone: onLargestIssue, Make: onOne((*Shop).comment, (*Shop).followThread)},
		{Name: "an unfollow of a thread", Alone: onLargestIssue, Make: after((*Shop).comment, (*Shop).followThread, func(s *Shop, id string) Call {
			call := s.followThread(id)
			call.Method = http.MethodDelete
			return call
		})},
		{Name: "a follow by the session with the most follows", Alone: onLargestIssue, Make: each(func(ctx context.Context, s *Shop) (Call, error) {
			_, follow, err := s.toFollow(ctx, s.issue())
			return follow, err
		})},
		{Name: "an unfollow by the session with the most follows", Alone: onLargestIssue, Make: each(func(ctx context.Context, s *Shop) (Call, error) {
			_, follow, err := s.toFollow(ctx, s.issue())
			if err == nil {
				err = s.does(ctx, follow)
			}
			follow.Method = http.MethodDelete
			return follow, err
		})},
		{Name: "a comment by the session with the most follows", Alone: onLargestIssue, Make: each(func(ctx context.Context, s *Shop) (Call, error) {
			key := s.issue()
			id, _, err := s.toFollow(ctx, key)
			said := body("ask_id", id)
			said["actor"] = map[string]string{"kind": "session", "id": s.whole().Follower}
			return post("", onIssue(key, "comments"), said), err
		})},
		{Name: "a deleted message", Alone: onLargestIssue, Make: onOne((*Shop).plainMessage, (*Shop).messageGone)},
		{Name: "a changed message", Alone: onLargestIssue, Make: onOne((*Shop).plainMessage, func(s *Shop, id string) Call {
			return either(Call{Method: http.MethodPatch, Path: onMessage(id), Person: s.Person, Body: map[string]string{"body": undone}})
		})},
		{Name: "a question that is to be written anew", Alone: onLargestIssue, Make: onOne((*Shop).question, func(s *Shop, id string) Call {
			return post(s.Person, "/api/v2/asks/"+id+"/rewrites", nil)
		})},
		{Name: "an agreement with an answer", Alone: onLargestIssue, Make: rightBefore((*Shop).agreed)},
		{Name: "a snoozed question", Alone: onLargestIssue, Make: onOne((*Shop).question, func(s *Shop, id string) Call {
			return Call{Method: http.MethodPatch, Path: "/api/v2/me/marks/ask/" + id, Person: s.Person, Body: map[string]string{"snoozed_until": time.Now().Add(tokenStands).UTC().Format(time.RFC3339)}}
		})},
		{Name: "an outage that begins", Alone: ofItsOwn, Make: rightBefore((*Shop).outageBegins)},
		{Name: "an outage that ends with an open question", Alone: ofItsOwn, Make: rightBefore((*Shop).outageEnds)},
		{Name: "an agent's replies that are marked as read", Alone: onLargest, Make: readsReplies},
		{Name: "a review of one version of a document", Alone: onLargest, Make: rightBefore(func(s *Shop, ctx context.Context) (Call, error) {
			version, err := s.approval(ctx)
			return s.review(s.Documents[0], fmt.Sprintf("versions/%d/reviews", version), askedChange), err
		})},
		{Name: "a review of a document", Alone: onLargest, Make: rightBefore(func(s *Shop, ctx context.Context) (Call, error) {
			_, err := s.approval(ctx)
			return either(s.review(s.Documents[0], "reviews", askedChange)), err
		})},
		{Name: "the items like a text", Alone: onLargest, Make: always(func(s *Shop) Call {
			call := post(s.Person, "/api/v1/projects/"+s.whole().Project+"/related", map[string]string{"title": plainWords, "text": "A comment, a question and an answer on an issue or on a document."})
			call.Renamed = "/api/v2/projects/" + s.whole().Project + "/related-searches"
			return call
		})},
		{Name: "a removed document", Alone: onLargestIssue, Make: each(func(ctx context.Context, s *Shop) (Call, error) {
			id, err := s.made(ctx, post(s.Person, onIssue(s.issue(), "artifacts"), map[string]string{"name": newName() + ".md", "content": ""}))
			return s.documentGone(id), err
		})},
		{Name: "a finding under a lens", Alone: onLargestIssue, Make: addsFindings},
		{Name: "a renamed document", Alone: onLargest, Make: renamesDocument},
		{Name: "a changed priority", Alone: ofItsOwn, Make: changesPriority},
		{Name: "an approval by the parent's architect", Alone: ofItsOwn, Make: parentApproves},
		{Name: "a plan without a task that another one waits for", Alone: ofItsOwn, Make: replacesPlan},
		{Name: "a closed issue with an open question", Alone: onLargest, Make: rightBefore((*Shop).closes)},
		{Name: "a reopened issue", Alone: onLargest, Make: rightBefore((*Shop).reopens)},
		{Name: "an edit in a room until the document has settled", Alone: onLargest, Make: rightBefore((*Shop).editSettles)},
		{Name: "a comment with its replies", Alone: onLargest, Make: readsThread},
		{Name: "the lenses on a question", Alone: onLargestIssue, Make: readsLenses},
		{Name: eventsSeen, Alone: onLargestIssue, Make: followsEvents},
	}
}

func rightBefore(one func(s *Shop, ctx context.Context) (Call, error)) func(context.Context, *Shop, int) ([]Call, error) {
	return always(func(s *Shop) Call { return Call{Ready: func(ctx context.Context) (Call, error) { return one(s, ctx) }} })
}

func either(call Call) Call {
	call.Renamed = strings.Replace(call.Path, "/api/v1/", "/api/v2/", 1)
	return call
}

func newName() string { return ownSession + "-" + uuid.NewString()[:8] }

func onMessage(id string, more ...string) string {
	return "/api/v1/messages/" + id + strings.Join(append([]string{""}, more...), "/")
}

func idOf(raw []byte) (string, error) {
	id, err := idIn(raw)
	if err == nil {
		return id, nil
	}
	var parts map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) == nil {
		for _, one := range []string{"artifact", "ask", "message", "comment"} {
			if id, inside := idIn(parts[one]); inside == nil {
				return id, nil
			}
		}
	}
	return "", err
}

func (s *Shop) told(ctx context.Context, call Call, into any) error {
	answer, err := s.Client.Do(ctx, call)
	if err != nil {
		return err
	}
	if json.Unmarshal(answer.Body, into) != nil {
		return Refuse("the answer to a request is not as the program knows it")
	}
	return nil
}

func (s *Shop) does(ctx context.Context, calls ...Call) error {
	for _, call := range calls {
		if _, err := s.Client.Do(ctx, call); err != nil {
			return err
		}
	}
	return nil
}

func (s *Shop) stored(ctx context.Context, sql string, into []any, args ...any) error {
	err := s.whole().DB.QueryRow(ctx, sql, args...).Scan(into...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Refuse("the copy has no row for it")
	}
	return err
}

func (s *Shop) proven(call Call) Call {
	tokens := s.whole().Tokens
	call.By, call.Token = tokens, tokens.Session(s.Session)
	return call
}

func (s *Shop) asDaemon(call Call) Call {
	tokens := s.whole().Tokens
	call.By, call.Token = tokens, tokens.Daemon(s.whole().Project)
	return call
}

func (s *Shop) accepted(ctx context.Context) (Call, error) {
	id, err := s.made(ctx, either(post(s.Person, "/api/v1/agents/"+url.PathEscape(s.Session)+"/messages", map[string]string{"body": plainWords, "delivery": quietly})))
	return s.proven(post("", onMessage(id, "deliveries", "1", "accept"), s.agent(map[string]any{}))), err
}

func (s *Shop) message(ctx context.Context, body map[string]string) (string, error) {
	id, err := s.made(ctx, either(post(s.Person, onIssue(s.issue(), "messages"), body)))
	if err == nil {
		s.later(s.messageGone(id))
	}
	return id, err
}

func (s *Shop) plainMessage(ctx context.Context) (string, error) {
	return s.message(ctx, map[string]string{"body": plainWords})
}

func (s *Shop) messageGone(id string) Call {
	return either(Call{Method: http.MethodDelete, Path: onMessage(id), Person: s.Person})
}

func (s *Shop) moved(ctx context.Context) (Call, error) {
	key := s.issue()
	var status string
	var last int64
	err := s.stored(ctx, `select status, last_seq from issues where key = $1`, []any{&status, &last}, key)
	next := statusGoing
	if status == next {
		next = statusTodo
	}
	return post("", "/api/v2/issues/"+key+"/status-writes", s.agent(map[string]any{"status": next, "expected_sequence": last, "write_id": uuid.NewString()})), err
}

func (s *Shop) followThread(comment string) Call {
	return Call{Method: http.MethodPut, Path: onComment(comment, "followers", url.PathEscape(s.Session+"-follows")), Person: s.Person}
}

// Follower is the session that the facts say has followed the most questions, and how many facts say so.
type Follower struct {
	Session string `json:"session"`
	Facts   int64  `json:"facts"`
}

func mostFollows(ctx context.Context, db *pgx.Conn) (one Follower, err error) {
	err = db.QueryRow(ctx, `select f.to_id, count(*) from asks a
		cross join lateral (select t.to_id from graph_tuples t where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'followed_by' and t.to_kind = 'session' offset 0) f
		where f.to_id not like '`+ownSession+`%' group by 1 order by 2 desc, 1 limit 1`).Scan(&one.Session, &one.Facts)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return one, Fail("the session with the most follows", err)
	}
	return one, nil
}

func (s *Shop) toFollow(ctx context.Context, issue string) (ask string, follow Call, err error) {
	who := s.whole().Follower
	if who == "" {
		return "", follow, Refuse("no fact says that a session follows a question")
	}
	if ask, err = s.made(ctx, post("", onIssue(issue, "asks"), s.agent(map[string]any{"question": plainWords}))); err != nil {
		return "", follow, Fail("a question to follow", err)
	}
	follow = Call{Method: http.MethodPut, Path: onAsk(ask, "followers", url.PathEscape(who)), Person: s.Person}
	left := follow
	left.Method = http.MethodDelete
	s.later(left)
	s.later(s.closing(ask))
	return ask, follow, nil
}

func (s *Shop) agreed(ctx context.Context) (Call, error) {
	id, err := s.question(ctx)
	if err == nil {
		err = s.does(ctx, post(s.Person, onAsk(id, "answer"), map[string]any{"text": plainWords, "expected_edited_at": nil}))
	}
	if err != nil {
		return Call{}, err
	}
	type row struct {
		Ask    string `json:"ask_id"`
		Event  int64  `json:"event_id"`
		Answer int64  `json:"answer_event_id"`
	}
	var mine struct {
		Rows  []row `json:"rows"`
		Items []row `json:"items"`
	}
	if err := s.told(ctx, either(get(s.Person, "/api/v1/me/answers", "limit", "5")), &mine); err != nil {
		return Call{}, err
	}
	for _, one := range append(mine.Rows, mine.Items...) {
		if one.Ask == id {
			return Call{Method: http.MethodPut, Path: onAsk(id, "agreement"), Person: s.Person, Body: map[string]any{"answer_event_id": max(one.Event, one.Answer), "agreed": true}}, nil
		}
	}
	return Call{}, Refuse("the person's own answers do not hold the last one")
}

func (s *Shop) onOutage(action string, item int64, more map[string]any) Call {
	body := map[string]any{"action": action, "item": item, "effect": time.Now().UnixMicro() + int64(s.next())}
	for key, value := range more {
		body[key] = value
	}
	return s.asDaemon(post("", "/api/v2/projects/"+s.whole().Project+"/legion-outages", body))
}

func (s *Shop) endsOutage(ctx context.Context) (Answer, error) {
	all := s.whole()
	if all.outage == 0 {
		return Answer{}, nil
	}
	end := s.onOutage("end", all.outage, nil)
	end.Wants = []int{http.StatusOK, http.StatusNotFound, http.StatusConflict}
	all.outage = 0
	return s.Client.Do(ctx, end)
}

func (s *Shop) outageBegins(ctx context.Context) (Call, error) {
	if _, err := s.endsOutage(ctx); err != nil {
		return Call{}, err
	}
	all := s.whole()
	all.outage = time.Now().UnixMicro()
	return s.onOutage("join", all.outage, map[string]any{"kind": "start", "subject": all.Project, "episode": 1, "last_error": undone}), nil
}

func (s *Shop) outageEnds(ctx context.Context) (Call, error) {
	join, err := s.outageBegins(ctx)
	if err != nil {
		return Call{}, err
	}
	var begun struct {
		Issue string `json:"issue"`
	}
	if err := s.told(ctx, join, &begun); err != nil {
		return Call{}, err
	}
	if _, err := s.made(ctx, post("", onIssue(begun.Issue, "asks"), s.agent(map[string]any{"question": plainWords}))); err != nil {
		return Call{}, err
	}
	end := s.onOutage("end", s.whole().outage, nil)
	s.whole().outage = 0
	return end, nil
}

func readsReplies(ctx context.Context, s *Shop, n int) ([]Call, error) {
	reader := s.whole().Reader
	var states map[string]struct {
		Unread int64 `json:"unread_replies"`
	}
	if err := s.told(ctx, get(reader, "/api/v1/me/agents/state"), &states); err != nil {
		return nil, err
	}
	if len(states) == 0 {
		return nil, Refuse("the person has no conversation with an agent")
	}
	session := slices.MinFunc(slices.Collect(maps.Keys(states)), func(a, b string) int {
		return cmp.Or(cmp.Compare(states[b].Unread, states[a].Unread), cmp.Compare(a, b))
	})
	var reply string
	if err := s.stored(ctx, `select id::text from comments where author->>'kind' = 'session' and author->>'id' = $1 order by direct_session_id is not null, created_at, id limit 1`, []any{&reply}, session); err != nil {
		return nil, err
	}
	body := map[string]any{"read_through": time.Unix(0, 0).UTC().Format(time.RFC3339), "read_replies": []string{reply}}
	return slices.Repeat([]Call{{Method: http.MethodPut, Path: "/api/v1/me/agents/" + url.PathEscape(session) + "/state", Person: reader, Body: body}}, n), nil
}

func (s *Shop) review(document, route, state string) Call {
	return post(s.Person, onDocument(document, route), map[string]string{"state": state, "reason": undone})
}

func (s *Shop) approval(ctx context.Context) (version int, err error) {
	return s.approvalOf(ctx, s.whole().Documents[0])
}

func (s *Shop) approvalOf(ctx context.Context, document string) (version int, err error) {
	var asked struct {
		Version int `json:"version"`
		Ask     *struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	if err := s.told(ctx, either(post("", onDocument(document, "approval-requests"), s.agent(map[string]any{}))), &asked); err != nil {
		return 0, err
	}
	if asked.Ask == nil {
		return 0, Refuse("the request for an approval opened no question")
	}
	s.later(s.closing(asked.Ask.ID))
	return asked.Version, nil
}

func (s *Shop) documentGone(id string) Call {
	return either(Call{Method: http.MethodDelete, Path: "/api/v1/artifacts/" + id, Person: s.Person})
}

func (s *Shop) lens(ctx context.Context, kind string) (issue, question, lens string, err error) {
	if question, err = s.question(ctx); err == nil {
		err = s.stored(ctx, `select issue_key from asks where id = $1::uuid`, []any{&issue}, question)
	}
	if err == nil {
		lens, err = s.lensOn(ctx, issue, question, kind)
	}
	return issue, question, lens, err
}

func (s *Shop) lensOn(ctx context.Context, issue, question, kind string) (string, error) {
	id, err := s.made(ctx, post(s.Person, "/api/v2/issues/"+issue+"/lenses", map[string]string{"on": "dispatch://" + issue + "/ask/" + question, "kind": kind}))
	if err != nil {
		return "", err
	}
	s.later(Call{Method: http.MethodPut, Path: "/api/v2/issues/" + issue + "/nodes/" + url.PathEscape("lens/"+id) + "/state", Person: s.Person, Body: map[string]string{"state": "gone"}})
	return id, nil
}

type schemaRead struct {
	Version int `json:"version"`
	Lenses  []struct {
		ID string `json:"id"`
	} `json:"lens_kinds"`
}

func (s *Shop) schema(ctx context.Context) (read schemaRead, err error) {
	if err = s.told(ctx, get(s.Person, "/api/v2/schema"), &read); err == nil && len(read.Lenses) == 0 {
		err = Refuse("the server names no kind of lens")
	}
	return read, err
}

func addsFindings(ctx context.Context, s *Shop, n int) ([]Call, error) {
	schema, err := s.schema(ctx)
	if err != nil {
		return nil, err
	}
	return each(func(ctx context.Context, s *Shop) (Call, error) {
		issue, _, lens, err := s.lens(ctx, schema.Lenses[0].ID)
		return either(post(s.Person, onIssue(issue, "nodes/"+url.PathEscape("lens/"+lens)+"/findings"), map[string]string{"text": plainWords})), err
	})(ctx, s, n)
}

func readsLenses(ctx context.Context, s *Shop, n int) ([]Call, error) {
	schema, err := s.schema(ctx)
	if err != nil {
		return nil, err
	}
	issue, question, _, err := s.lens(ctx, schema.Lenses[0].ID)
	for range lensesOnOne - 1 {
		if err == nil {
			_, err = s.lensOn(ctx, issue, question, schema.Lenses[0].ID)
		}
	}
	return slices.Repeat([]Call{either(get(s.Person, "/api/v1/lenses", "on", "dispatch://"+issue+"/ask/"+question))}, n), err
}

func readsThread(ctx context.Context, s *Shop, n int) ([]Call, error) {
	var root string
	err := s.stored(ctx, `select c.reply_to::text from comments c join issues i on i.key = c.issue_key join projects p on p.key = i.project_key
		where p.visibility = 'public' and c.reply_to is not null group by 1 order by count(*) desc, 1 limit 1`, []any{&root})
	return slices.Repeat([]Call{get(s.Person, "/api/v2/comments/"+root)}, n), err
}

func renamesDocument(ctx context.Context, s *Shop, n int) ([]Call, error) {
	document := s.whole().Documents[0]
	var name string
	if err := s.stored(ctx, `select name from artifacts where id = $1::uuid`, []any{&name}, document); err != nil {
		return nil, err
	}
	named := func(name string) Call {
		return either(Call{Method: http.MethodPatch, Path: "/api/v1/artifacts/" + document, Person: s.Person, Body: map[string]string{"name": name}})
	}
	s.later(named(name))
	return rightBefore(func(s *Shop, ctx context.Context) (Call, error) {
		_, err := s.approval(ctx)
		return named(newName() + ".md"), err
	})(ctx, s, n)
}

func changesPriority(ctx context.Context, s *Shop, n int) ([]Call, error) {
	var made struct {
		ID string `json:"id"`
	}
	if err := s.told(ctx, post(s.Person, "/api/v2/priorities", map[string]string{"title": newName()}), &made); err != nil {
		return nil, err
	}
	path := "/api/v1/priorities/" + url.PathEscape(made.ID)
	s.later(either(Call{Method: http.MethodDelete, Path: path, Person: s.Person}))
	return always(func(s *Shop) Call {
		return either(Call{Method: http.MethodPatch, Path: path, Person: s.Person, Body: map[string]string{"title": newName()}})
	})(ctx, s, n)
}

type ownIssue struct {
	Key  string `json:"key"`
	Spec string `json:"primary_artifact_id"`
}

func (s *Shop) newIssue(ctx context.Context, more map[string]any) (made ownIssue, err error) {
	body := map[string]any{"project": s.whole().Project, "title": newName(), "unassigned": true}
	maps.Copy(body, more)
	if err = s.told(ctx, either(post(s.Person, "/api/v1/issues", body)), &made); err == nil {
		s.later(s.inStatus(made.Key, statusDone))
	}
	return made, err
}

func (s *Shop) inStatus(issue, status string) Call {
	return either(Call{Method: http.MethodPatch, Path: "/api/v1/issues/" + issue, Person: s.Person, Body: map[string]string{"status": status}})
}

func parentApproves(ctx context.Context, s *Shop, n int) ([]Call, error) {
	parent, err := s.newIssue(ctx, map[string]any{"spec": ":::requirement{#read-entry}\nRead every entry.\n:::\n"})
	if err != nil {
		return nil, err
	}
	above := "dispatch://" + parent.Key + "/spec#b-read-entry"
	child, err := s.newIssue(ctx, map[string]any{"parent": parent.Key, "spec": "The other text: " + markWord + ".\n\n:::requirement{#read-title}\nRead the title of an entry. [Parent requirement](" + above + ")\n:::\n"})
	if err != nil {
		return nil, err
	}
	project, _, _ := strings.Cut(parent.Key, "-")
	holder := map[string]any{"role": "architect", "session": s.Session, "claim": strings.ToLower("legion-"+project+"-"+parent.Key) + "-architect", "works_step": true}
	if err := s.does(ctx, s.review(parent.Spec, "reviews", "approved"), s.asDaemon(Call{Method: http.MethodPut, Path: "/api/v2/issues/" + parent.Key + "/role-holder-session-set", Body: map[string]any{"holders": []any{holder}}})); err != nil {
		return nil, err
	}
	for _, state := range []string{askedChange, "approved"} {
		if _, err := s.approvalOf(ctx, child.Spec); err != nil {
			return nil, err
		}
		if err := s.does(ctx, s.review(child.Spec, "reviews", state)); err != nil {
			return nil, err
		}
	}
	from, to := markWord, otherWord
	return rightBefore(func(s *Shop, ctx context.Context) (Call, error) {
		had, err := s.version(ctx, child.Spec)
		if err == nil {
			err = s.does(ctx, post(s.Person, onDocument(child.Spec, "edits"), map[string]any{"ops": []map[string]string{{"op": "replace", "find": from, "with": to}}}))
		}
		if err != nil {
			return Call{}, err
		}
		from, to = to, from
		version, err := s.settled(ctx, child.Spec, had)
		return s.proven(post("", "/api/v2/issues/"+child.Key+"/parent-approvals", map[string]any{"spec_version": version, "divides": map[string]string{"read-title": above}})), err
	})(ctx, s, n)
}

func replacesPlan(ctx context.Context, s *Shop, n int) ([]Call, error) {
	made, err := s.newIssue(ctx, nil)
	if err != nil {
		return nil, err
	}
	generation := 0
	plan := func(s *Shop, tasks ...map[string]any) Call {
		generation++
		return s.asDaemon(either(Call{Method: http.MethodPut, Path: onIssue(made.Key, "plans/"+uuid.NewString()), Body: map[string]any{"source": "default", "generation": generation, "tasks": tasks}}))
	}
	task := func(id string, needs ...string) map[string]any {
		return map[string]any{"id": id, "role": "implementer", "needs": append([]string{}, needs...), "merges": false}
	}
	waits := task("wait", "dispatch://"+made.Key+"/tasks/default/target")
	if err := s.does(ctx, plan(s, task("target"))); err != nil {
		return nil, err
	}
	return rightBefore(func(s *Shop, ctx context.Context) (Call, error) {
		if err := s.does(ctx, plan(s, task("target"), waits)); err != nil {
			return Call{}, err
		}
		return plan(s, waits), nil
	})(ctx, s, n)
}

func (s *Shop) toShut(ctx context.Context) (issue, status string, err error) {
	all := s.whole()
	if all.shut == "" {
		if err = s.stored(ctx, `select i.key, i.status from issues i join projects p on p.key = i.project_key
			left join (select issue_key, count(*) as rows, count(*) filter (where state = 'open') as open from asks group by 1) a on a.issue_key = i.key
			left join (select issue_key, count(*) as rows from comments group by 1) c on c.issue_key = i.key
			where i.status in ('todo', 'in_progress') and p.visibility = 'public' and i.key <> all($1) and coalesce(a.open, 0) = 0
				and not exists (select 1 from issues child where child.parent_key = i.key) and not exists (select 1 from core_outage_items o where o.dispatch_issue = i.key)
			order by coalesce(a.rows, 0) + coalesce(c.rows, 0) desc, i.key limit 1`, []any{&all.shut, &status}, append([]string{""}, all.Taken...)); err != nil {
			return "", "", err
		}
		s.later(s.inStatus(all.shut, status))
		return all.shut, status, nil
	}
	err = s.stored(ctx, `select status from issues where key = $1`, []any{&status}, all.shut)
	return all.shut, status, err
}

func (s *Shop) closes(ctx context.Context) (Call, error) {
	issue, status, err := s.toShut(ctx)
	if err == nil && status == statusDone {
		err = s.does(ctx, s.inStatus(issue, statusTodo))
	}
	if err == nil {
		_, err = s.made(ctx, post("", onIssue(issue, "asks"), s.agent(map[string]any{"question": plainWords})))
	}
	return s.inStatus(issue, statusDone), err
}

func (s *Shop) reopens(ctx context.Context) (Call, error) {
	issue, status, err := s.toShut(ctx)
	if err == nil && status != statusDone {
		err = s.does(ctx, s.inStatus(issue, statusDone))
	}
	return s.inStatus(issue, statusTodo), err
}
