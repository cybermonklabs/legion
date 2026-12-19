package wordrecords

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck"
)

// Text selection and the bounded reply walk read the stored event and its references.
// Truncated bodies and referenced posts use their current rows, not an immutable archive.

// mostReplySteps bounds the walk up a text's replies.
const mostReplySteps = 32

func actSession(actor model.Actor) string {
	if actor.Act == nil {
		return ""
	}
	return actor.Act.Session
}

// isAgent is whether the writing check reads the actor's writes: an agent session that is not a
// project's daemon, or a person's credential acting for one (writingcheck.Exemption).
func isAgent(actor model.Actor) bool {
	return writingcheck.Exemption(actor.Kind, actor.ID, actSession(actor)) == ""
}

// writtenBy follows the shared actor-to-person rule, never the current reader. typed is whether
// the person came from the client's person-typed mark - a session's write, or a person's credential
// acting for a session, that a person typed - rather than from a person's own credential.
func writtenBy(actor model.Actor, personTyped bool) (person string, written, typed bool) {
	own := actor.Kind == "user" && actSession(actor) == ""
	typed = !own && personTyped && (actor.Kind == "user" || actor.Kind == "session")
	if own || typed {
		return model.ActorPerson(actor), true, typed
	}
	return "", false, false
}

// writer is the person whose text an event of eventType holds. An ask.opened holds its author's
// question whoever appended it, since a reopen appends each restored ask under the reopener, and
// its typed mark is the author's only where the author made the write.
func (p payload) writer(eventType string, actor model.Actor) (person string, written, typed bool) {
	if eventType != "ask.opened" {
		return writtenBy(actor, p.PersonTyped)
	}
	return writtenBy(p.Author, p.PersonTyped && actor.SameAs(p.Author))
}

// payload is the part of a text event's payload the job reads: a comment's, a message's, an ask's
// (model.Ask) and a review's (model.ArtifactReviewEventPayload).
type payload struct {
	ID            string  `json:"id"`
	Kind          string  `json:"kind"`
	Body          string  `json:"body"`
	BodyTruncated bool    `json:"body_truncated"`
	IssueKey      *string `json:"issue_key"`
	ReplyTo       *string `json:"reply_to"`
	Answers       *string `json:"answers"`
	AskID         *string `json:"ask_id"`
	Anchor        *anchor `json:"anchor"`
	InReplyTo     *string `json:"in_reply_to"`
	Target        *string `json:"target"`
	BroadcastID   *string `json:"broadcast_id"`
	Question      string  `json:"question"`
	Options       []struct {
		Label       string `json:"label"`
		Description string `json:"description"`
	} `json:"options"`
	Answer *struct {
		Text *string `json:"text"`
	} `json:"answer"`
	Resolution *struct {
		Kind   string `json:"kind"`
		Reason string `json:"reason"`
	} `json:"resolution"`
	ArtifactID     string      `json:"artifact_id"`
	Version        int         `json:"version"`
	Reason         *string     `json:"reason"`
	Author         model.Actor `json:"author"`
	PersonTyped    bool        `json:"person_typed"`
	Restored       bool        `json:"restored"`
	CarriesVersion *int        `json:"carries_version"`
}

// anchor is the part of a document a comment points to.
type anchor struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	Quote      string `json:"quote"`
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// askText is an ask's question with its options, one line each.
func (p payload) askText() string {
	var b strings.Builder
	b.WriteString(p.Question)
	for _, o := range p.Options {
		b.WriteString("\n- " + o.Label)
		if o.Description != "" {
			b.WriteString(": " + o.Description)
		}
	}
	return b.String()
}

// textOf is the kind and the words of the text an event of eventType holds, "" for an event that
// holds none: a comment, a message, a question ask (an approval's question is Dispatch's), an
// answer with words, a note that declines, retracts or resolves an ask, and a review's reason
// (not the one Dispatch writes when it carries an approval forward). A message that is a command
// line holds none, since the command's own write holds its text. An approval request's answer
// and resolution hold none: a review's events hold the person's reason, and a carry's or a
// refused restore's words are Dispatch's.
func (p payload) textOf(eventType string) (kind, text string) {
	if p.Restored || p.CarriesVersion != nil {
		return "", ""
	}
	switch eventType {
	case "comment.created", "comment.answered":
		return "comment", p.Body
	case "message.created", "message.answered":
		if model.IsCommandLine(p.Body) {
			return "", ""
		}
		return "message", p.Body
	case "ask.opened":
		if p.Kind == "approval" {
			return "", ""
		}
		return "ask", p.askText()
	case "ask.answered":
		if p.Kind == "approval" {
			return "", ""
		}
		if p.Answer != nil {
			return "answer", deref(p.Answer.Text)
		}
	case "ask.resolved":
		if p.Kind == "approval" {
			return "", ""
		}
		if p.Resolution != nil {
			switch p.Resolution.Kind {
			case "declined", "retracted", "resolved":
				return "resolution", p.Resolution.Reason
			}
		}
	case "artifact.approved", "artifact.changes_requested":
		return "review", deref(p.Reason)
	}
	return "", ""
}

// decodeEvent is shared by intake and every retry, so a corrected parser can recover a failed row.
func decodeEvent(event store.WordRecordsEvent) (model.Actor, payload, error) {
	var actor model.Actor
	var p payload
	if err := json.Unmarshal(event.Actor, &actor); err != nil || !bytes.HasPrefix(bytes.TrimSpace(event.Actor), []byte{'{'}) {
		return actor, p, fmt.Errorf("read event %d's actor: invalid actor object: %v", event.ID, err)
	}
	if err := json.Unmarshal(event.Payload, &p); err != nil || !bytes.HasPrefix(bytes.TrimSpace(event.Payload), []byte{'{'}) {
		return actor, p, fmt.Errorf("read event %d's payload: invalid payload object: %v", event.ID, err)
	}
	return actor, p, nil
}

// PersonTexts preserves a recognized decode failure, even when its person is unknown.
// Copies of one text share one key: a broadcast's copies, each ask.opened of one ask, and the
// reviews one answer to an approval request writes on each document it names.
func PersonTexts(event store.WordRecordsEvent) []store.WordRecordsText {
	if !slices.Contains(store.WordRecordsEventTypes, event.Type) {
		return nil
	}
	key := "event:" + strconv.FormatInt(event.ID, 10)
	actor, p, err := decodeEvent(event)
	if err != nil {
		person := ""
		if actor.Kind == "user" && actSession(actor) == "" {
			person = model.ActorPerson(actor)
		}
		return []store.WordRecordsText{{Key: key, Person: person, DecodeError: err.Error()}}
	}
	person, written, typed := p.writer(event.Type, actor)
	if !written || event.Carried {
		return nil
	}
	kind, text := p.textOf(event.Type)
	if kind == "" || strings.TrimSpace(text) == "" {
		return nil
	}
	if broadcast := deref(p.BroadcastID); kind == "message" && broadcast != "" {
		key = "broadcast:" + broadcast
	} else if event.Type == "ask.opened" {
		key = "ask:" + p.ID
	} else if kind == "review" && deref(p.AskID) != "" {
		key = "review:" + *p.AskID
	}
	return []store.WordRecordsText{{Key: key, Person: person, Kind: kind, PersonTyped: typed}}
}

// reader reads what the job classifies from the database.
type reader struct {
	pool *store.Pool
}

// input is the user message of one record's call (Input) and the agent text it answers ("" for
// none found): the person's text read from its event, its whole body read from its row where the
// event cut it.
func (r reader) input(ctx context.Context, q store.WordQuestion) (string, string, error) {
	var eventType string
	var carriesRecorded bool
	var actorJSON, payloadJSON []byte
	var issue *string
	var createdAt time.Time
	if err := r.pool.QueryRow(ctx, `select type, actor, payload, issue_key, created_at, payload ? 'carries_version' from events where id = $1`, q.EventID).
		Scan(&eventType, &actorJSON, &payloadJSON, &issue, &createdAt, &carriesRecorded); err != nil {
		return "", "", fmt.Errorf("read event %d: %w", q.EventID, err)
	}
	actor, p, err := decodeEvent(store.WordRecordsEvent{ID: q.EventID, Type: eventType, Actor: actorJSON, Payload: payloadJSON})
	if err != nil {
		return "", "", err
	}
	person, written, _ := p.writer(eventType, actor)
	if !written {
		return "", "", nil
	}
	// Earlier events lack the carry member. Reuse the database's historical compatibility
	// rule, including its matching approval and actor, rather than testing an English prefix.
	if eventType == "artifact.approved" && !carriesRecorded && uuid.Validate(p.ArtifactID) == nil {
		var carried *int
		if err := r.pool.QueryRow(ctx, `select artifact_review_carried_version($1::uuid, $2, 'approved', $3::jsonb, $4)`,
			p.ArtifactID, p.Version, actorJSON, p.Reason).Scan(&carried); err != nil {
			return "", "", fmt.Errorf("read event %d's historical approval: %w", q.EventID, err)
		}
		p.CarriesVersion = carried
	}
	kind, text := p.textOf(eventType)
	if kind == "" || strings.TrimSpace(text) == "" {
		return "", "", nil
	}
	if p.BodyTruncated {
		whole, err := r.wholeBody(ctx, kind, p.ID)
		if err != nil {
			return "", "", err
		}
		text = cmp.Or(whole, text)
	}
	quote := ""
	if p.Anchor != nil {
		quote = p.Anchor.Quote
	}
	agent, answers, err := r.answered(ctx, eventType, p, deref(issue), person, q.EventID, createdAt)
	if err != nil {
		return "", "", err
	}
	return Input(agent, quote, Text{Kind: kind, Text: text}), answers, nil
}

// wholeBody is the stored body of a comment or a message an event cut, "" where its row is gone.
func (r reader) wholeBody(ctx context.Context, kind, id string) (string, error) {
	var table string
	switch kind {
	case "comment":
		table = "comments"
	case "message":
		table = "messages"
	}
	if table == "" || uuid.Validate(id) != nil {
		return "", nil
	}
	var body string
	err := r.pool.QueryRow(ctx, `select body from `+table+` where id = $1::uuid`, id).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the whole body of %s %s: %w", kind, id, err)
	}
	return body, nil
}

// parentOf is the text an event's text replies to, "" for none: the comment it answers or the
// thread it replies in, the ask it replies on or answers, the document version it points to or
// reviews, the message it replies to.
func parentOf(eventType string, p payload) string {
	switch eventType {
	case "comment.created", "comment.answered":
		return commentParent(deref(p.Answers), deref(p.ReplyTo), deref(p.AskID), p.Anchor)
	case "message.created", "message.answered":
		if reply := deref(p.InReplyTo); reply != "" {
			return "message:" + reply
		}
	case "ask.answered", "ask.resolved":
		return "ask:" + p.ID
	case "artifact.approved", "artifact.changes_requested":
		return versionRef(p.ArtifactID, p.Version)
	}
	return ""
}

func commentParent(answers, replyTo, askID string, at *anchor) string {
	switch {
	case answers != "" || replyTo != "":
		return "comment:" + cmp.Or(answers, replyTo)
	case askID != "":
		return "ask:" + askID
	case at != nil:
		return versionRef(at.ArtifactID, at.Version)
	}
	return ""
}

func versionRef(artifactID string, number int) string {
	if artifactID == "" || number <= 0 {
		return ""
	}
	return "version:" + artifactID + ":" + strconv.Itoa(number)
}

// answered is the agent text an event's text answers, and its reference: up the text's replies to
// the first agent text with words; else, for a message on no issue, the agent's last message to
// its conversation before it; else the last agent text on its issue before it.
func (r reader) answered(ctx context.Context, eventType string, p payload, issue, person string, eventID int64, at time.Time) (Text, string, error) {
	ref := parentOf(eventType, p)
	seen := map[string]bool{}
	for steps := 0; ref != "" && !seen[ref] && steps < mostReplySteps; steps++ {
		seen[ref] = true
		text, agent, next, err := r.readRef(ctx, ref)
		if err != nil {
			return Text{}, "", err
		}
		if agent && strings.TrimSpace(text.Text) != "" {
			return text, ref, nil
		}
		ref = next
	}
	if session, ok := strings.CutPrefix(deref(p.Target), "session:"); ok && issue == "" && person != "" && strings.HasPrefix(eventType, "message.") {
		return r.lastInConversation(ctx, session, person, at)
	}
	if issue == "" {
		return Text{}, "", nil
	}
	return r.lastOnIssue(ctx, issue, eventID)
}

// lastInConversationStatement takes the session's 50 latest issue-less messages before the text,
// newest first, and reads each one's thread root. An answer older than those 50 supplies no
// fallback. Its first read states the predicate and the key of messages_direct_session_author
// (migration 20261212194737) as the index does, so the planner reads that session's entries alone.
const lastInConversationStatement = `
	with recursive candidates as (
		select id, in_reply_to, author, target, created_at, body
		from messages
		where issue_key is null and author->>'kind' = 'session'
			and author->>'id' = $1 and created_at < $2
		order by created_at desc, id desc limit 50
	), ancestry as (
		select id as candidate, id, in_reply_to, author, target, 0 as depth
		from candidates
		union all
		select a.candidate, p.id, p.in_reply_to, p.author, p.target, a.depth + 1
		from ancestry a join messages p on p.id = a.in_reply_to
		where p.issue_key is null and a.depth < $3
	)
	select m.id::text, m.body, a.author
	from ancestry a join candidates m on m.id = a.candidate
	where a.in_reply_to is null and a.target = 'session:' || $1
	order by m.created_at desc, m.id desc`

// lastInConversation reads each candidate's actual thread root. A session can answer several
// people, so its name and a timestamp alone establish no conversation. person is the writer's
// canonical login (writtenBy). Missing or cyclic ancestry, an unknown owner or another person's
// root supplies no fallback.
func (r reader) lastInConversation(ctx context.Context, session, person string, at time.Time) (Text, string, error) {
	rows, err := r.pool.Query(ctx, lastInConversationStatement, session, at, mostReplySteps)
	if err != nil {
		return Text{}, "", fmt.Errorf("read the conversation's last agent message: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, body string
		var raw []byte
		if err := rows.Scan(&id, &body, &raw); err != nil {
			return Text{}, "", fmt.Errorf("read the conversation's last agent message: %w", err)
		}
		var owner model.Actor
		if err := json.Unmarshal(raw, &owner); err != nil {
			return Text{}, "", fmt.Errorf("read the conversation's owner: %w", err)
		}
		if model.ActorPerson(owner) == person && strings.TrimSpace(body) != "" {
			return Text{Kind: "message", Text: body}, "message:" + id, nil
		}
	}
	if err := rows.Err(); err != nil {
		return Text{}, "", fmt.Errorf("read the conversation's last agent message: %w", err)
	}
	return Text{}, "", nil
}

// lastOnIssue is the last text an agent wrote on the issue before the event: a comment, a message
// or a question ask.
func (r reader) lastOnIssue(ctx context.Context, issue string, before int64) (Text, string, error) {
	rows, err := r.pool.Query(ctx, `
		select type, actor, payload from events
		where issue_key = $1 and id < $2
			and type in ('comment.created', 'comment.answered', 'message.created', 'message.answered', 'ask.opened')
		order by seq desc limit 50`, issue, before)
	if err != nil {
		return Text{}, "", fmt.Errorf("read the issue's last agent text: %w", err)
	}
	type candidate struct {
		kind, text, id string
		truncated      bool
	}
	var found *candidate
	for rows.Next() && found == nil {
		var eventType string
		var actorJSON, payloadJSON []byte
		if err := rows.Scan(&eventType, &actorJSON, &payloadJSON); err != nil {
			rows.Close()
			return Text{}, "", fmt.Errorf("read the issue's last agent text: %w", err)
		}
		var actor model.Actor
		var p payload
		if json.Unmarshal(actorJSON, &actor) != nil || !isAgent(actor) || json.Unmarshal(payloadJSON, &p) != nil {
			continue
		}
		if kind, text := p.textOf(eventType); kind != "" && strings.TrimSpace(text) != "" {
			found = &candidate{kind: kind, text: text, id: p.ID, truncated: p.BodyTruncated}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Text{}, "", fmt.Errorf("read the issue's last agent text: %w", err)
	}
	if found == nil {
		return Text{}, "", nil
	}
	if found.truncated {
		whole, err := r.wholeBody(ctx, found.kind, found.id)
		if err != nil {
			return Text{}, "", err
		}
		found.text = cmp.Or(whole, found.text)
	}
	return Text{Kind: found.kind, Text: found.text}, found.kind + ":" + found.id, nil
}

// readRef reads the text ref names ("comment:<id>", "ask:<id>", "message:<id>",
// "version:<document id>:<number>"): its words, whether an agent wrote it, and the text it in turn
// replies to. A text whose row is gone has no words and replies to nothing. An approval request's
// question is Dispatch's own, so its text is the version it asks about.
func (r reader) readRef(ctx context.Context, ref string) (text Text, agent bool, next string, err error) {
	kind, id, _ := strings.Cut(ref, ":")
	if kind == "version" {
		return r.readVersion(ctx, ref, id)
	}
	if uuid.Validate(id) != nil {
		return Text{}, false, "", nil
	}
	var author []byte
	switch kind {
	case "comment":
		var body string
		var replyTo, answers, askID *string
		var at *anchor
		var anchorJSON []byte
		err = r.pool.QueryRow(ctx, `
			select author, body, reply_to::text, answers::text, ask_id::text, anchor
			from comments where id = $1::uuid`, id).Scan(&author, &body, &replyTo, &answers, &askID, &anchorJSON)
		if err == nil && len(anchorJSON) > 0 {
			at = &anchor{}
			if json.Unmarshal(anchorJSON, at) != nil {
				at = nil
			}
		}
		text = Text{Kind: "comment", Text: body}
		next = commentParent(deref(answers), deref(replyTo), deref(askID), at)
	case "ask":
		var p payload
		var options []byte
		var approvalArtifact *string
		var approvalVersion *int
		err = r.pool.QueryRow(ctx, `
			select author, question, options, kind, approval->>'artifact_id', (approval->>'version')::int
			from asks where id = $1::uuid`, id).Scan(&author, &p.Question, &options, &p.Kind, &approvalArtifact, &approvalVersion)
		if err == nil && json.Unmarshal(options, &p.Options) != nil {
			p.Options = nil
		}
		if p.Kind == "approval" {
			if approvalVersion != nil {
				next = versionRef(deref(approvalArtifact), *approvalVersion)
			}
			return Text{}, false, next, noRow(err, ref)
		}
		text = Text{Kind: "ask", Text: p.askText()}
	case "message":
		var body string
		var inReplyTo *string
		err = r.pool.QueryRow(ctx, `select author, body, in_reply_to::text from messages where id = $1::uuid`, id).
			Scan(&author, &body, &inReplyTo)
		text = Text{Kind: "message", Text: body}
		if reply := deref(inReplyTo); reply != "" {
			next = "message:" + reply
		}
	default:
		return Text{}, false, "", nil
	}
	if err != nil {
		return Text{}, false, "", noRow(err, ref)
	}
	var writer model.Actor
	if json.Unmarshal(author, &writer) == nil {
		agent = isAgent(writer)
	}
	return text, agent, next, nil
}

// readVersion reads a document version ("<document id>:<number>"): its Markdown, and whether an
// agent is one of its authors.
func (r reader) readVersion(ctx context.Context, ref, id string) (Text, bool, string, error) {
	artifact, numberText, _ := strings.Cut(id, ":")
	number, err := strconv.Atoi(numberText)
	if err != nil || uuid.Validate(artifact) != nil {
		return Text{}, false, "", nil
	}
	var markdown *string
	var authors []byte
	err = r.pool.QueryRow(ctx, `select markdown, authors from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifact, number).Scan(&markdown, &authors)
	if err != nil {
		return Text{}, false, "", noRow(err, ref)
	}
	var writers []model.Actor
	agent := false
	if json.Unmarshal(authors, &writers) == nil {
		for _, writer := range writers {
			agent = agent || isAgent(writer)
		}
	}
	return Text{Kind: "document", Text: deref(markdown)}, agent, "", nil
}

// noRow is err, nil where the read found no row: a text that is gone ends the walk.
func noRow(err error, ref string) error {
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return fmt.Errorf("read %s: %w", ref, err)
}
