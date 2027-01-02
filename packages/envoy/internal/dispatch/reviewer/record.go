package reviewer

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	return versions.Stored{SchemaVersion: d.SchemaVersion, Text: d.Markdown}.Admit()
}

type Record struct {
	Text                 Text
	Asked                Text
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
	Text           Text
	ID             string
	IssueKey       string
	DocumentID     string
	BlockID, Quote string
	AskID          string
	Writer         string
	Reader         string
	Viewer         model.Viewer
	At             time.Time
}

const (
	threadLimit      = 60
	writerTextsLimit = 30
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

// NowTexts reads the text of documents as they stand now (docs.API).
type NowTexts interface {
	TextsNow(ctx context.Context, artifactIDs []string) (map[string]versions.Stored, error)
}

func BuildRecord(ctx context.Context, database *store.Store, now NowTexts, subject Subject) (Record, error) {
	q := database.Pool
	record := Record{Text: subject.Text, Asked: subject.Text, Reader: subject.Reader}
	at := timeBound(subject.At)

	if subject.AskID != "" {
		var err error
		if record.Thread, err = askThread(ctx, q, subject, at); err != nil {
			return Record{}, err
		}
	}

	issueKey, projectKey := subject.IssueKey, ""
	var documents recordDocuments
	if subject.DocumentID != "" {
		document, row, err := readDocument(ctx, q, subject.DocumentID)
		if err != nil {
			return Record{}, err
		}
		if row.kind == "doc" {
			documents.document = row.id
		}
		document.Holds, document.BlockID, document.Quote = true, subject.BlockID, subject.Quote
		record.Document = &document
		if issueKey == "" {
			issueKey, projectKey = row.issueKey, row.projectKey
		}
	}
	if issueKey != "" {
		var err error
		if projectKey, err = readIssue(ctx, q, issueKey, &record, &documents); err != nil {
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
	var ids []string
	for _, id := range append([]string{documents.document}, documents.decisions...) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	texts, err := recordTexts(ctx, q, now, subject, ids)
	if err != nil {
		return Record{}, fmt.Errorf("reviewer: read the documents' text: %w", err)
	}
	if record.Document != nil {
		stored := texts[documents.document]
		record.Document.Markdown, record.Document.SchemaVersion = stored.Text, stored.SchemaVersion
	}
	for _, id := range documents.decisions {
		if record.Decisions = texts[id].Text; record.Decisions != "" {
			break
		}
	}
	record.askAsTheBlockStands()

	if subject.Reader != "" {
		words, err := database.ReaderWords(ctx, model.CanonicalLogin(subject.Reader), subject.At, projectKey)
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
		select author, body, created_at from comments
		where ask_id = $1::uuid and ($2::timestamptz is null or created_at < $2)
		order by created_at desc limit $3`, subject.AskID, at, threadLimit)
	if err != nil {
		return nil, fmt.Errorf("reviewer: read the thread of ask %s: %w", subject.AskID, err)
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		entry := Entry{Kind: KindComment}
		var author []byte
		if err := rows.Scan(&author, &entry.Text, &entry.At); err != nil {
			return nil, fmt.Errorf("reviewer: read a thread: %w", err)
		}
		var actor model.Actor
		if err := json.Unmarshal(author, &actor); err != nil {
			return nil, fmt.Errorf("reviewer: read the author of a thread's text: %w", err)
		}
		entry.Text = refs.ShownCommentBody(subject.Viewer, actor, entry.Text)
		entry.Author = Author(actor, subject.Writer)
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reviewer: read a thread: %w", err)
	}
	slices.Reverse(entries)
	return entries, nil
}

type documentRow struct{ id, kind, issueKey, projectKey string }

type recordDocuments struct {
	document  string
	decisions []string
}

func recordTexts(ctx context.Context, q store.Queryer, now NowTexts, subject Subject, ids []string) (map[string]versions.Stored, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if !subject.At.IsZero() || subject.Text.Kind == KindDocument {
		return textsAt(ctx, q, ids, timeBound(subject.At))
	}
	texts, err := now.TextsNow(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, answered := texts[id]; !answered {
			return nil, fmt.Errorf("document %s has no text to read as it stands now", id)
		}
	}
	return texts, nil
}

func textsAt(ctx context.Context, q store.Queryer, ids []string, at *time.Time) (map[string]versions.Stored, error) {
	rows, err := q.Query(ctx, `
		select a.id::text, newest.number, coalesce(newest.text, ''), coalesce(newest.declared, 0)
		from unnest($1::uuid[]) a(id)
		cross join lateral (
			select v.number, `+versions.TextOf("v")+` as text, `+versions.SchemaVersionOf("v")+` as declared
			from artifact_versions v
			where v.artifact_id = a.id and ($2::timestamptz is null or v.created_at <= $2)
			order by v.number desc limit 1
		) newest`, ids, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	texts := make(map[string]versions.Stored, len(ids))
	for rows.Next() {
		var id string
		var stored versions.Stored
		if err := rows.Scan(&id, &stored.Number, &stored.Text, &stored.SchemaVersion); err != nil {
			return nil, err
		}
		texts[id] = stored
	}
	return texts, rows.Err()
}

func (r *Record) askAsTheBlockStands() {
	if r.Document == nil || r.Text.Kind != KindDecisionBlock || r.Document.BlockID == "" {
		return
	}
	if r.Document.admit() != nil {
		return
	}
	words, err := docs.AskBlockWording(r.Document.Markdown, r.Document.BlockID)
	if err != nil {
		return
	}
	r.Text.Body, r.Text.Options, r.Text.Multiple = words.Markdown, words.Options, words.Multiple
	r.Asked.Body, r.Asked.Options, r.Asked.Multiple = words.Question, words.Options, words.Multiple
}

func readDocument(ctx context.Context, q store.Queryer, id string) (Document, documentRow, error) {
	var (
		document Document
		row      documentRow
	)
	err := q.QueryRow(ctx, `select a.name, a.id::text, a.kind, coalesce(a.issue_key, ''), coalesce(a.project_key, '')
		from artifacts a where a.id = $1::uuid`, id).Scan(&document.Name, &row.id, &row.kind, &row.issueKey, &row.projectKey)
	if err != nil {
		return Document{}, documentRow{}, fmt.Errorf("reviewer: read document %s: %w", id, err)
	}
	return document, row, nil
}

func readIssue(ctx context.Context, q store.Queryer, key string, record *Record, documents *recordDocuments) (string, error) {
	var projectKey string
	if err := q.QueryRow(ctx, `select title, project_key from issues where key = $1`, key).Scan(&record.IssueTitle, &projectKey); err != nil {
		return "", fmt.Errorf("reviewer: read issue %s: %w", key, err)
	}
	record.IssueKey = key
	rows, err := q.Query(ctx, `select a.id::text, a.is_primary, a.name
		from artifacts a where a.issue_key = $1 and (a.is_primary or a.role = 'decisions')
		order by a.is_primary desc, a.created_at`, key)
	if err != nil {
		return "", fmt.Errorf("reviewer: read the documents of issue %s: %w", key, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		var primary bool
		if err := rows.Scan(&id, &primary, &name); err != nil {
			return "", fmt.Errorf("reviewer: read the documents of issue %s: %w", key, err)
		}
		switch {
		case primary && record.Document == nil:
			record.Document = &Document{Name: name}
			documents.document = id
		case !primary:
			documents.decisions = append(documents.decisions, id)
		}
	}
	return projectKey, rows.Err()
}

func writerTexts(ctx context.Context, q store.Queryer, key string, subject Subject, at *time.Time) ([]Entry, error) {
	if subject.Writer == "" {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select c.body, c.created_at from comments c
		where (c.issue_key = $1 or c.artifact_id in (select id from artifacts where issue_key = $1))
			and ((c.author->>'kind' = 'session' and c.author->>'id' = $2) or
			     (c.author->>'kind' = 'user' and c.author->'act'->>'session' = $2))
			and c.id::text <> $3 and ($4::timestamptz is null or c.created_at < $4)
		order by c.created_at desc limit $5`, key, subject.Writer, subject.ID, at, writerTextsLimit)
	if err != nil {
		return nil, fmt.Errorf("reviewer: read what the writer wrote on issue %s: %w", key, err)
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		entry := Entry{Kind: KindComment, Author: authorWriter}
		if err := rows.Scan(&entry.Text, &entry.At); err != nil {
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
