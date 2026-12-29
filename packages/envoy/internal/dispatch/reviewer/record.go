package reviewer

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type Kind string

const (
	KindAsk           Kind = "ask"
	KindIssue         Kind = "issue"
	KindComment       Kind = "comment"
	KindMessage       Kind = "message"
	KindDocument      Kind = "document"
	KindDecisionBlock Kind = "decision_block"
)

var Kinds = []Kind{KindAsk, KindIssue, KindComment, KindMessage, KindDocument, KindDecisionBlock}

func (k Kind) asks() bool { return k == KindAsk || k == KindDecisionBlock }

type Text struct {
	Kind     Kind              `json:"kind"`
	Title    string            `json:"title,omitempty"`
	Body     string            `json:"body"`
	Options  []model.AskOption `json:"options,omitempty"`
	Multiple bool              `json:"multiple,omitempty"`
}

type Entry struct {
	Kind   Kind
	Author string
	At     time.Time
	Text   string
}

type Document struct {
	Name           string
	Markdown       string
	SchemaVersion  int
	Holds          bool
	BlockID, Quote string
}

func (d Document) admit() error {
	return versions.Stored{SchemaVersion: d.SchemaVersion}.Admit()
}

type Record struct {
	Text                 Text
	Thread               []Entry
	Document             *Document
	IssueKey, IssueTitle string
	Decisions            string
	WriterTexts          []Entry
	Project              string
	Reader               string
	ReaderWords          []string
}

var readerStopWords = func() map[string]bool {
	words := map[string]bool{}
	for _, word := range strings.Fields(`
		a an the
		i me my you your we us our he him his she her it its they them their
		this that these those there here what which who
		am is are was were be been do does did have has had
		and or but if so not no of to in on at for with by from as about`) {
		words[word] = true
	}
	return words
}()

func (r Record) ShownReaderWords() []string {
	var shown []string
	for _, word := range r.ReaderWords {
		if !readerStopWords[strings.ToLower(strings.TrimSpace(word))] {
			shown = append(shown, word)
		}
	}
	return shown
}

type Subject struct {
	Text                      Text
	ID                        string
	IssueKey                  string
	DocumentID                string
	BlockID, Quote            string
	AskID, ReplyTo, InReplyTo string
	Writer                    string
	Reader                    string
	At                        time.Time
}

const (
	threadLimit      = 60
	writerTextsLimit = 30
	threadDepth      = 100
)

const (
	authorWriter   = "the writer agent"
	authorAgent    = "another agent"
	authorDispatch = "Dispatch"
)

func Author(actor model.Actor, writer string) string {
	switch {
	case writer != "" && writerOf(actor) == writer:
		return authorWriter
	case actor.Kind == "user" && actor.Act == nil:
		return "person " + actor.ID
	case actor.Kind == "user", actor.Kind == "session":
		return authorAgent
	case actor.Kind == "system":
		return authorDispatch
	}
	return actor.Kind
}

func BuildRecord(ctx context.Context, database *store.Store, subject Subject) (Record, error) {
	q := database.Pool
	record := Record{Text: subject.Text, Reader: subject.Reader}
	at := timeBound(subject.At)

	documentID, quote := subject.DocumentID, subject.Quote
	var err error
	switch {
	case subject.AskID != "":
		record.Thread, err = askThread(ctx, q, subject, at)
	case subject.ReplyTo != "":
		var anchor commentAnchor
		record.Thread, anchor, err = commentThread(ctx, q, subject, at)
		if documentID == "" && anchor.documentID != "" {
			documentID, quote = anchor.documentID, anchor.quote
		}
	case subject.InReplyTo != "":
		record.Thread, err = messageThread(ctx, q, subject, at)
	}
	if err != nil {
		return Record{}, err
	}

	issueKey, projectKey := subject.IssueKey, ""
	if documentID != "" {
		document, owner, err := readDocument(ctx, q, documentID, at)
		if err != nil {
			return Record{}, err
		}
		document.Holds, document.BlockID, document.Quote = true, subject.BlockID, quote
		record.Document = &document
		if issueKey == "" {
			issueKey, projectKey = owner.issueKey, owner.projectKey
		}
		blockQuestion(&record.Text, document)
	}
	if issueKey != "" {
		if err := readIssue(ctx, q, issueKey, at, &record); err != nil {
			return Record{}, err
		}
		if record.WriterTexts, err = writerTexts(ctx, q, issueKey, subject, at); err != nil {
			return Record{}, err
		}
	} else if projectKey != "" {
		if err := q.QueryRow(ctx, `select name from projects where key = $1`, projectKey).Scan(&record.Project); err != nil {
			return Record{}, fmt.Errorf("reviewer: read the name of project %s: %w", projectKey, err)
		}
	}

	if subject.Reader != "" {
		words, err := database.ReaderWords(ctx, model.CanonicalLogin(subject.Reader), subject.At)
		if err != nil {
			return Record{}, fmt.Errorf("reviewer: %w", err)
		}
		for _, word := range words {
			record.ReaderWords = append(record.ReaderWords, word.Word)
		}
	}
	return record, nil
}

// AskDocumentIDSQL is the document an ask's model record reads, with the ask
// relation named a. A decision block takes precedence over an anchor.
const AskDocumentIDSQL = `(case when a.block_id <> '' and a.block_artifact_id is not null
	then a.block_artifact_id::text else coalesce(nullif(a.anchor->>'artifact_id', ''), a.artifact_id::text) end)`

func AskSubject(ctx context.Context, database *store.Store, id string) (Subject, error) {
	var (
		subject                 = Subject{ID: id, AskID: id}
		issueKey, blockID       string
		blockDocument, anchored bool
		options                 []byte
		author                  []byte
	)
	err := database.Pool.QueryRow(ctx, `
		select coalesce(issue_key, ''), question, options, multiple, author,
			coalesce(block_id, ''), block_artifact_id is not null,
			coalesce(anchor->>'artifact_id', '') <> '', coalesce(anchor->>'quote', ''),
			coalesce(`+AskDocumentIDSQL+`, '')
		from `+askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor,
		askrows.Author, askrows.Question, askrows.Options, askrows.Multiple)+` a where a.id = $1::uuid`, id).Scan(&issueKey, &subject.Text.Body, &options, &subject.Text.Multiple, &author,
		&blockID, &blockDocument, &anchored, &subject.Quote, &subject.DocumentID)
	if err != nil {
		return Subject{}, fmt.Errorf("reviewer: read ask %s: %w", id, err)
	}
	if err := json.Unmarshal(options, &subject.Text.Options); err != nil {
		return Subject{}, fmt.Errorf("reviewer: read the options of ask %s: %w", id, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(author, &actor); err != nil {
		return Subject{}, fmt.Errorf("reviewer: read the author of ask %s: %w", id, err)
	}
	subject.Writer = writerOf(actor)
	subject.IssueKey = issueKey
	subject.Text.Kind = KindAsk
	switch {
	case blockID != "" && blockDocument:
		subject.Text.Kind, subject.BlockID, subject.Quote = KindDecisionBlock, blockID, ""
	case !anchored:
		subject.Quote = ""
	}
	return subject, nil
}

func writerOf(actor model.Actor) string {
	if actor.Kind == "session" {
		return actor.ID
	}
	if actor.Kind == "user" && actor.Act != nil {
		return actor.Act.Session
	}
	return ""
}

func timeBound(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	return &at
}

func askThread(ctx context.Context, q store.Queryer, subject Subject, at *time.Time) ([]Entry, error) {
	rows, err := q.Query(ctx, `
		select * from (
			select 'ask' as kind, author, question as text, options, created_at
			from `+askrows.Judged(askrows.ID, askrows.Author, askrows.Question, askrows.Options, askrows.CreatedAt)+` a
			where $5::boolean and id = $1::uuid and ($3::timestamptz is null or created_at < $3)
			union all
			select 'comment', author, body, '[]'::jsonb, created_at from comments
			where ask_id = $1::uuid and id::text <> $2 and ($3::timestamptz is null or created_at < $3)
		) thread order by created_at desc limit $4`, subject.AskID, subject.ID, at, threadLimit, subject.ID != subject.AskID)
	if err != nil {
		return nil, fmt.Errorf("reviewer: read the thread of ask %s: %w", subject.AskID, err)
	}
	return threadEntries(rows, subject.Writer, func(row pgx.Rows) (Entry, []byte, error) {
		var (
			entry           Entry
			author, options []byte
		)
		if err := row.Scan(&entry.Kind, &author, &entry.Text, &options, &entry.At); err != nil {
			return Entry{}, nil, err
		}
		if entry.Kind == KindAsk {
			var opts []model.AskOption
			if err := json.Unmarshal(options, &opts); err != nil {
				return Entry{}, nil, err
			}
			entry.Text = askText(entry.Text, opts)
		}
		return entry, author, nil
	})
}

type commentAnchor struct{ documentID, quote string }

func commentThread(ctx context.Context, q store.Queryer, subject Subject, at *time.Time) ([]Entry, commentAnchor, error) {
	var anchor commentAnchor
	rows, err := q.Query(ctx, `
		with recursive up as (
			select id, reply_to, 0 as depth from comments where id = $1::uuid
			union all
			select c.id, c.reply_to, up.depth + 1 from comments c join up on c.id = up.reply_to
			where up.depth < $5
		), root as (
			select id from up order by depth desc limit 1
		), down as (
			select id, 0 as depth from root
			union all
			select c.id, down.depth + 1 from comments c join down on c.reply_to = down.id
			where down.depth < $5
		)
		select c.author, c.body, c.created_at, c.id in (select id from root),
			coalesce(c.anchor->>'artifact_id', c.artifact_id::text, ''), coalesce(c.anchor->>'quote', '')
		from comments c
		where c.id in (select id from down) and c.id::text <> $2
			and ($3::timestamptz is null or c.created_at < $3)
		order by c.created_at desc limit $4`, subject.ReplyTo, subject.ID, at, threadLimit, threadDepth)
	if err != nil {
		return nil, anchor, fmt.Errorf("reviewer: read the thread of comment %s: %w", subject.ReplyTo, err)
	}
	entries, err := threadEntries(rows, subject.Writer, func(row pgx.Rows) (Entry, []byte, error) {
		var (
			entry         Entry
			author        []byte
			root          bool
			document, quo string
		)
		if err := row.Scan(&author, &entry.Text, &entry.At, &root, &document, &quo); err != nil {
			return Entry{}, nil, err
		}
		if root {
			anchor = commentAnchor{documentID: document, quote: quo}
		}
		entry.Kind = KindComment
		return entry, author, nil
	})
	return entries, anchor, err
}

func messageThread(ctx context.Context, q store.Queryer, subject Subject, at *time.Time) ([]Entry, error) {
	rows, err := q.Query(ctx, `
		with recursive up as (
			select id, in_reply_to, 0 as depth from messages where id = $1::uuid
			union all
			select m.id, m.in_reply_to, up.depth + 1 from messages m join up on m.id = up.in_reply_to
			where up.depth < $5
		), root as (
			select id from up order by depth desc limit 1
		), down as (
			select id, 0 as depth from root
			union all
			select m.id, down.depth + 1 from messages m join down on m.in_reply_to = down.id
			where down.depth < $5
		)
		select m.author, m.body, m.created_at from messages m
		where m.id in (select id from down) and m.id::text <> $2
			and ($3::timestamptz is null or m.created_at < $3)
		order by m.created_at desc limit $4`, subject.InReplyTo, subject.ID, at, threadLimit, threadDepth)
	if err != nil {
		return nil, fmt.Errorf("reviewer: read the thread of message %s: %w", subject.InReplyTo, err)
	}
	return threadEntries(rows, subject.Writer, func(row pgx.Rows) (Entry, []byte, error) {
		var (
			entry  Entry
			author []byte
		)
		if err := row.Scan(&author, &entry.Text, &entry.At); err != nil {
			return Entry{}, nil, err
		}
		entry.Kind = KindMessage
		return entry, author, nil
	})
}

func threadEntries(rows pgx.Rows, writer string, scan func(pgx.Rows) (Entry, []byte, error)) ([]Entry, error) {
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		entry, author, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("reviewer: read a thread: %w", err)
		}
		var actor model.Actor
		if err := json.Unmarshal(author, &actor); err != nil {
			return nil, fmt.Errorf("reviewer: read the author of a thread's text: %w", err)
		}
		entry.Author = Author(actor, writer)
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewer: read a thread: %w", err)
	}
	slices.Reverse(entries)
	return entries, nil
}

type documentOwner struct{ issueKey, projectKey string }

const versionAtRows = `from artifact_versions v
	where v.artifact_id = a.id and ($2::timestamptz is null or v.created_at <= $2)
	order by v.number desc limit 1`

var versionAt = `coalesce((select ` + versions.TextOf("v") + ` ` + versionAtRows + `), '')`

func blockQuestion(text *Text, document Document) {
	if text.Kind != KindDecisionBlock || document.BlockID == "" {
		return
	}
	if document.admit() != nil {
		return
	}
	question, err := docs.AskBlockQuestionMarkdown(document.Markdown, document.BlockID)
	if err != nil {
		return
	}
	text.Body = question
}

func readDocument(ctx context.Context, q store.Queryer, id string, at *time.Time) (Document, documentOwner, error) {
	var (
		document Document
		owner    documentOwner
	)
	err := q.QueryRow(ctx, `select a.name, coalesce(a.issue_key, ''), coalesce(a.project_key, ''),
			coalesce(newest.text, ''), coalesce(newest.declared, 0)
		from artifacts a
		left join lateral (
			select `+versions.TextOf("v")+` as text, `+versions.SchemaVersionOf("v")+` as declared
			`+versionAtRows+`
		) newest on true
		where a.id = $1::uuid`, id, at).Scan(&document.Name, &owner.issueKey, &owner.projectKey, &document.Markdown, &document.SchemaVersion)
	if err != nil {
		return Document{}, documentOwner{}, fmt.Errorf("reviewer: read document %s: %w", id, err)
	}
	return document, owner, nil
}

func readIssue(ctx context.Context, q store.Queryer, key string, at *time.Time, record *Record) error {
	if err := q.QueryRow(ctx, `select title from issues where key = $1`, key).Scan(&record.IssueTitle); err != nil {
		return fmt.Errorf("reviewer: read issue %s: %w", key, err)
	}
	record.IssueKey = key
	rows, err := q.Query(ctx, `select a.is_primary, a.name, `+versionAt+`
		from artifacts a where a.issue_key = $1 and (a.is_primary or a.role = 'decisions')
		order by a.is_primary desc, a.created_at`, key, at)
	if err != nil {
		return fmt.Errorf("reviewer: read the documents of issue %s: %w", key, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			primary        bool
			name, markdown string
		)
		if err := rows.Scan(&primary, &name, &markdown); err != nil {
			return fmt.Errorf("reviewer: read the documents of issue %s: %w", key, err)
		}
		switch {
		case primary && record.Document == nil:
			record.Document = &Document{Name: name, Markdown: markdown}
		case !primary && record.Decisions == "":
			record.Decisions = markdown
		}
	}
	return rows.Err()
}

func writerTexts(ctx context.Context, q store.Queryer, key string, subject Subject, at *time.Time) ([]Entry, error) {
	if subject.Writer == "" {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select kind, body, created_at from (
			select 'comment' as kind, c.id, c.author, c.body, c.created_at from comments c
			where c.issue_key = $1 or c.artifact_id in (select id from artifacts where issue_key = $1)
			union all
			select 'message', m.id, m.author, m.body, m.created_at from messages m where m.issue_key = $1
		) texts
		where ((author->>'kind' = 'session' and author->>'id' = $2) or
		       (author->>'kind' = 'user' and author->'act'->>'session' = $2))
			and id::text <> $3 and ($4::timestamptz is null or created_at < $4)
		order by created_at desc limit $5`, key, subject.Writer, subject.ID, at, writerTextsLimit)
	if err != nil {
		return nil, fmt.Errorf("reviewer: read what the writer wrote on issue %s: %w", key, err)
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		entry := Entry{Author: authorWriter}
		if err := rows.Scan(&entry.Kind, &entry.Text, &entry.At); err != nil {
			return nil, fmt.Errorf("reviewer: read what the writer wrote on issue %s: %w", key, err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewer: read what the writer wrote on issue %s: %w", key, err)
	}
	slices.Reverse(entries)
	return entries, nil
}

func askText(question string, options []model.AskOption) string {
	var text strings.Builder
	text.WriteString(question)
	for _, option := range options {
		text.WriteString("\n- " + optionLine(option))
	}
	return text.String()
}

func optionLine(option model.AskOption) string {
	if option.Description == "" {
		return option.Label
	}
	return option.Label + ": " + option.Description
}
