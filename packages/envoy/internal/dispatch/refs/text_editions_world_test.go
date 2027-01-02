package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/tablecopytest"
)

var longWord = strings.Repeat("é", 9000)

var editionsBegan = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

type editionsWorld struct {
	spent    string
	t        testing.TB
	database *store.Store
	steps    *tablecopytest.Steps
	copied   store.TableCopier
	document string
	owner    store.Owner
	saves    int
	events   int
	// writes is whether the next save writes text_editions itself, as this release does. The saves of the
	// release before write the old tables.
	writes bool
}

func newEditionsWorld(t testing.TB) *editionsWorld {
	t.Helper()
	return editionsWorldOn(t, storetest.Open(t))
}

func editionsWorldOn(t testing.TB, database *store.Store) *editionsWorld {
	t.Helper()
	w := &editionsWorld{t: t, database: database, owner: store.IssueOwner("EDN-1")}
	w.steps = tablecopytest.Of(t, w.database.Pool, TextEditionsCopy, func() tablecopytest.Job { return w.job(w.copied) })
	w.exec(`insert into projects (key, name, default_assignee) values ('EDN', 'Editions', 'alice'), ('EDP', 'Papers', 'alice')`)
	w.exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('EDN-1', 'EDN', 1, 'Editions', '{"kind":"user","id":"alice"}', 'U')`)
	w.document = w.read(`insert into artifacts (project_key, slug, name, kind, created_by) values ('EDN', 'paper', 'Paper', 'doc', '{"kind":"user","id":"alice"}') returning id::text`)[0]
	return w
}

func (w *editionsWorld) exec(statement string, args ...any) {
	w.t.Helper()
	if _, err := w.database.Pool.Exec(w.t.Context(), statement, args...); err != nil {
		w.t.Fatalf("%s: %v", statement, err)
	}
}

func (w *editionsWorld) read(statement string, args ...any) []string {
	w.t.Helper()
	rows, err := w.database.Pool.Query(w.t.Context(), statement, args...)
	if err != nil {
		w.t.Fatalf("%s: %v", statement, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatalf("%s: %v", statement, err)
	}
	return read
}

const readClockLater = time.Millisecond

type editionsSave struct {
	w  *editionsWorld
	tx pgx.Tx
	at time.Time
}

const timeToFollowEachText = "-100000"

func (w *editionsWorld) save(write func(s *editionsSave)) {
	w.t.Helper()
	w.commit(func(s *editionsSave) {
		s.spend(cmp.Or(w.spent, timeToFollowEachText))
		write(s)
	})
}

func (w *editionsWorld) commit(write func(s *editionsSave)) {
	w.t.Helper()
	w.saves++
	s := &editionsSave{w: w, at: editionsBegan.Add(time.Duration(w.saves) * time.Second)}
	if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		s.tx = tx
		if _, err := store.HoldOwner(w.t.Context(), tx, w.owner); err != nil {
			return err
		}
		write(s)
		return nil
	}); err != nil {
		w.t.Fatalf("save %d: %v", w.saves, err)
	}
}

var editionTriggerTables = []string{"comment_block_state", "ask_block_state", "post_body_history", "comment_block_texts"}

func (w *editionsWorld) before(write func()) {
	w.t.Helper()
	for _, table := range editionTriggerTables {
		w.exec(`alter table ` + table + ` disable trigger text_editions_follow_once`)
	}
	write()
	for _, table := range editionTriggerTables {
		w.exec(`alter table ` + table + ` enable always trigger text_editions_follow_once`)
	}
}

// newTableAlone stops the trigger that brings each write of text_editions to the old tables, for a test that
// makes the two differ.
func (w *editionsWorld) newTableAlone() {
	w.t.Helper()
	w.exec(`alter table text_editions disable trigger text_editions_to_old`)
}

var editionTables = []string{
	"comments", "asks", "events", "comment_block_state", "ask_block_state", "comment_blocks", "ask_blocks",
	"comment_block_texts", "ask_block_texts", "post_body_history", "text_editions",
}

func (w *editionsWorld) multiply(copies int) {
	w.t.Helper()
	newID := func(column string) string {
		return `'` + column + `', md5(n::text || t.` + column + `::text)::uuid`
	}
	nodeID := func(kind string) string {
		return `, 'node_id', '` + kind + `/' || md5(n::text || t.` + kind + `_id::text)::uuid || '#' || t.block_id`
	}
	changes := map[string]string{
		"comments": newID("id"), "asks": newID("id"),
		"events":              `'id', t.id + n * 1000000, 'seq', t.seq + n * 1000000, 'payload', t.payload || jsonb_build_object('id', md5(n::text || (t.payload ->> 'id'))::uuid)`,
		"comment_block_state": newID("comment_id"), "ask_block_state": newID("ask_id"),
		"comment_blocks": newID("comment_id") + nodeID("comment"), "ask_blocks": newID("ask_id") + nodeID("ask"),
		"comment_block_texts": newID("comment_id"), "ask_block_texts": newID("ask_id"),
		"post_body_history": newID("comment_id") + `, 'id', t.id + n * 1000000`,
		"text_editions":     newID("comment_id") + `, ` + newID("ask_id") + `, 'words_event', t.words_event + n * 1000000, 'correction_id', t.correction_id + n * 1000000`,
	}
	if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		for _, setting := range []string{`set local session_replication_role = replica`, `set local dispatch.copy_mirrors = 'on'`} {
			if _, err := tx.Exec(w.t.Context(), setting); err != nil {
				return err
			}
		}
		for _, table := range editionTables {
			if _, err := tx.Exec(w.t.Context(), `insert into `+table+` overriding system value
				select (jsonb_populate_record(t, jsonb_build_object(`+changes[table]+`))).* from `+table+` t cross join generate_series(1, $1::integer) n`, copies); err != nil {
				return fmt.Errorf("copy %s: %w", table, err)
			}
		}
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
}

func (s *editionsSave) exec(statement string, args ...any) {
	s.w.t.Helper()
	if _, err := s.tx.Exec(s.w.t.Context(), statement, args...); err != nil {
		s.w.t.Fatalf("%s: %v", statement, err)
	}
}

func (s *editionsSave) spend(milliseconds string) {
	s.w.t.Helper()
	s.exec(`select set_config('dispatch.table_copies_spent', $1, true)`, milliseconds)
}

func (s *editionsSave) event(kind string, payload any) {
	s.w.t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		s.w.t.Fatal(err)
	}
	s.w.events++
	s.exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values ('EDN-1', $1, $2, '{"kind":"user","id":"alice"}', $3, false, $4)`,
		s.w.events, kind, string(encoded), s.at)
}

func (s *editionsSave) issue() *string {
	if s.w.owner.Kind != store.OwnerIssue {
		return nil
	}
	return &s.w.owner.Key
}

func (s *editionsSave) document() *string {
	if s.w.owner.Kind != store.OwnerArtifact {
		return nil
	}
	return &s.w.owner.Key
}

func (s *editionsSave) index(id string) {
	s.w.t.Helper()
	s.indexAfter(id, nil)
}

func (s *editionsSave) readIndex(kind ItemKind, id string) ItemIndex {
	s.w.t.Helper()
	read := ReadItemIndex
	if !s.w.writes {
		read = readIndexBefore
	}
	index, err := read(s.w.t.Context(), s.tx, kind, id)
	if err != nil {
		s.w.t.Fatal(err)
	}
	return index
}

func (s *editionsSave) write(indexing ItemIndexing) {
	s.w.t.Helper()
	if err := store.RunWrite(s.w.t.Context(), s.tx, func(b *store.WriteBatch) error {
		if s.w.writes {
			indexing.SettlingForms().Queue(b)
		} else {
			indexing.queueBefore(b)
		}
		return nil
	}); err != nil {
		s.w.t.Fatal(err)
	}
}

func (s *editionsSave) indexAfter(id string, change func()) {
	s.w.t.Helper()
	index := s.readIndex(ItemComment, id)
	var previous, body string
	read := func(body *string) {
		if err := s.tx.QueryRow(s.w.t.Context(), `select body, edited_at is not null from comments where id = $1`, id).Scan(body, &index.state.edited); err != nil {
			s.w.t.Fatal(err)
		}
	}
	read(&previous)
	if change != nil {
		change()
	}
	read(&body)
	indexing, err := PlanItemIndex(index, ItemComment, id, body, testOrigins, s.at, nil, nil)
	if err == nil && s.w.writes && change != nil {
		indexing, err = indexing.Replacing(previous, model.Actor{Kind: "user", ID: "bob"})
	}
	if err != nil {
		s.w.t.Fatalf("index %q: %v", body, err)
	}
	s.write(indexing)
	if s.w.writes && change != nil {
		s.exec(`update post_body_history h set edited_at = $2 from (select max(correction_id) as id from text_editions where comment_id = $1) last where h.id = last.id`, id, s.at.Add(readClockLater))
		s.exec(`update text_editions set replaced_at = $2 where comment_id = $1 and correction_id = (select max(correction_id) from text_editions where comment_id = $1)`, id, s.at.Add(readClockLater))
	}
}

func (s *editionsSave) post(body string) string {
	s.w.t.Helper()
	var id string
	if err := s.tx.QueryRow(s.w.t.Context(), `insert into comments (issue_key, artifact_id, author, body, created_at) values ($1, $2::uuid, '{"kind":"user","id":"alice"}', $3, $4) returning id::text`,
		s.issue(), s.document(), body, s.at).Scan(&id); err != nil {
		s.w.t.Fatal(err)
	}
	s.event("comment.created", map[string]any{"id": id, "body": body, "created_at": s.at})
	return id
}

func (s *editionsSave) correct(id string) {
	s.w.t.Helper()
	s.exec(`insert into post_body_history (comment_id, body, edited_by, edited_at) select id, body, '{"kind":"user","id":"bob"}', $2 from comments where id = $1`, id, s.at.Add(readClockLater))
}

func (s *editionsSave) reword(id, body string) {
	s.w.t.Helper()
	change := func() { s.exec(`update comments set body = $2, edited_at = $3 where id = $1`, id, body, s.at) }
	if s.w.writes {
		s.indexAfter(id, change)
	} else {
		s.correct(id)
		change()
	}
	s.event("comment.edited", map[string]any{"id": id, "body": body, "edited_at": s.at})
}

func (s *editionsSave) remove(id string) {
	s.w.t.Helper()
	change := func() {
		s.exec(`update comments set body = '', deleted_at = $2, deleted_by = '{"kind":"user","id":"bob"}' where id = $1`, id, s.at)
	}
	if s.w.writes {
		s.indexAfter(id, change)
	} else {
		s.correct(id)
		change()
		s.index(id)
	}
	if err := store.RunWrite(s.w.t.Context(), s.tx, func(b *store.WriteBatch) error {
		if !s.w.writes {
			tables, _ := ItemComment.tables()
			tombstoneBefore(b, tables, id)
		}
		return TombstoneItem(b, ItemComment, id)
	}); err != nil {
		s.w.t.Fatal(err)
	}
}

// indexAsk indexes the question against index, which this release reads before it changes the question.
func (s *editionsSave) indexAsk(ask *model.Ask, index ItemIndex) {
	s.w.t.Helper()
	ctx := context.Background()
	indexing, err := PlanAskParts(index, NewReader(ctx, s.tx, ask.Author, "ask", ask.ID, testOrigins), *ask, AskIndexedText(*ask, false), s.at)
	if err != nil {
		s.w.t.Fatal(err)
	}
	s.write(indexing)
}

func askLabels(labels ...string) []model.AskOption {
	options := make([]model.AskOption, len(labels))
	for index, label := range labels {
		options[index].Label, options[index].Description, _ = strings.Cut(label, askOptionJoin)
	}
	return options
}

func (s *editionsSave) open(question string, labels ...string) *model.Ask {
	s.w.t.Helper()
	ask := &model.Ask{IssueKey: s.issue(), ArtifactID: s.document(), Author: model.Actor{Kind: "user", ID: "alice"}, Question: question, Options: askLabels(labels...), State: "open", CreatedAt: s.at}
	encoded, err := json.Marshal(ask.Options)
	if err != nil {
		s.w.t.Fatal(err)
	}
	if err := s.tx.QueryRow(s.w.t.Context(), `insert into asks (issue_key, artifact_id, author, question, options, created_at) values ($1, $2::uuid, '{"kind":"user","id":"alice"}', $3, $4, $5) returning id::text`,
		ask.IssueKey, ask.ArtifactID, question, encoded, s.at).Scan(&ask.ID); err != nil {
		s.w.t.Fatal(err)
	}
	s.indexAsk(ask, s.readIndex(ItemAsk, ask.ID))
	s.event("ask.opened", model.NewAskEventPayload(*ask, model.ReferenceChanges{}, ""))
	return ask
}

func (s *editionsSave) rewordAsk(ask *model.Ask, question string, labels ...string) {
	s.w.t.Helper()
	index := s.readIndex(ItemAsk, ask.ID)
	edited := s.at.Format(time.RFC3339Nano)
	ask.Question, ask.Options, ask.EditedAt = question, askLabels(labels...), &edited
	encoded, err := json.Marshal(ask.Options)
	if err != nil {
		s.w.t.Fatal(err)
	}
	s.exec(`update asks set question = $2, options = $3, edited_at = $4 where id = $1`, ask.ID, question, encoded, s.at)
	s.indexAsk(ask, index)
	s.event("ask.edited", model.NewAskEditEventPayload(*ask, model.AskEditPrevious{}, model.Actor{Kind: "user", ID: "alice"}, model.ReferenceChanges{}, ""))
}

func (s *editionsSave) answer(ask *model.Ask, user, text string, selected ...string) {
	s.w.t.Helper()
	index := s.readIndex(ItemAsk, ask.ID)
	ask.Answer, ask.State = &model.AskAnswer{User: user, Selected: selected, Text: &text, At: s.at}, "answered"
	encoded, err := json.Marshal(ask.Answer)
	if err != nil {
		s.w.t.Fatal(err)
	}
	s.exec(`select by_hand.settle($1::uuid, 'answered', $2)`, ask.ID, encoded)
	s.indexAsk(ask, index)
	s.event("ask.answered", model.NewAskEventPayload(*ask, model.ReferenceChanges{}, ""))
}

func (w *editionsWorld) editions(kind, id string) []string {
	w.t.Helper()
	rows, err := w.database.Pool.Query(w.t.Context(), `
		select e.place, e.number, e.words_in, e.at, e.part_ids, e.part_types, e.part_made, e.part_changed, e.part_from, e.part_to,
			coalesce(e.part_words, '{}'), coalesce(e.answered_by, v.payload -> 'answer' ->> 'user', ''), coalesce(e.replaced_by ->> 'id', ''),
			coalesce(case e.words_in when 'here' then e.words when 'event' then coalesce(v.payload ->> 'body', v.type)
				when 'item' then (select c.body from comments c where c.id = e.comment_id) end, '')
		from text_editions e left join events v on v.id = e.words_event
		where case $1 when 'comment' then e.comment_id else e.ask_id end = $2::uuid order by e.place desc`, kind, id)
	if err != nil {
		w.t.Fatal(err)
	}
	var lines []string
	var words, line, wordsIn, answeredBy, replacedBy string
	var place, number *int
	var at *time.Time
	var ids, types, partWords []string
	var made, changed []int
	var from, to []*int
	following := ""
	if _, err := pgx.ForEachRow(rows, []any{&place, &number, &wordsIn, &at, &ids, &types, &made, &changed, &from, &to, &partWords, &answeredBy, &replacedBy, &words}, func() error {
		if wordsIn == wordsInNext {
			words = following
		}
		following = words
		line = strconv.Itoa(*place) + " "
		if number == nil {
			line += "- " + wordsIn
			if kind == "comment" {
				line += fmt.Sprintf(" %q", words)
			}
		} else {
			line += fmt.Sprintf("e%d %s", *number, wordsIn)
			if kind == "ask" && words != "" {
				line += " " + words
			}
		}
		for index, part := range ids {
			line += fmt.Sprintf(" %s:%d/%d", part, made[index], changed[index])
			if types[index] != "paragraph" && kind == "comment" {
				line += ":" + types[index]
			}
			switch {
			case kind == "ask" && len(partWords) > 0:
				line += fmt.Sprintf("=%q", partWords[index])
			case kind == "comment" && from[index] != nil:
				line += fmt.Sprintf("=%q", string([]rune(words)[*from[index]:*to[index]]))
			case kind == "comment":
				line += "=?"
			}
		}
		if answeredBy != "" {
			line += " by " + answeredBy
		}
		if replacedBy != "" {
			line += " until " + replacedBy
		}
		if at != nil {
			line += " @" + strconv.Itoa(int(at.Sub(editionsBegan)/time.Second))
		}
		lines = append(lines, strings.ReplaceAll(line, longWord, "é…"))
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
	slices.Reverse(lines)
	return append(lines, w.read(`select why || ' ' || detail from table_copy_open where copy = 'text_editions' and kind = $1 and id = $2`, kind, id)...)
}

func (w *editionsWorld) expect(what, kind, id string, want ...string) {
	w.t.Helper()
	if got := w.editions(kind, id); !slices.Equal(got, want) {
		w.t.Fatalf("%s: the editions are\n\t%s\nwant\n\t%s", what, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

func (w *editionsWorld) step(run func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		if _, err := store.HoldTableCopy(w.t.Context(), tx, TextEditionsCopy); err != nil {
			return err
		}
		return run(tx)
	})
}

func (w *editionsWorld) job(copied store.TableCopier) *store.TableCopyJob {
	return w.database.NewTableCopyJob(TextEditionsCopy, copied, slog.New(slog.DiscardHandler), clock.Real(), 0)
}

func (w *editionsWorld) run(copied store.TableCopier) error {
	w.copied = copied
	return w.steps.Run(w.t.Context())
}

type withoutAgain struct{ *TextEditions }

func (withoutAgain) Again(context.Context, pgx.Tx, store.OpenTableCopyItem) (bool, error) {
	return false, nil
}

func (w *editionsWorld) fill() error {
	if _, err := w.database.Pool.Exec(w.t.Context(), `update table_copies set place = '{}', copied_at = null where copy = $1`, TextEditionsCopy); err != nil {
		return err
	}
	w.copied = withoutAgain{&TextEditions{}}
	for copied := false; !copied; {
		if _, err := w.steps.Take(w.t.Context()); err != nil {
			return err
		}
		if err := w.database.Pool.QueryRow(w.t.Context(), `select copied_at is not null from table_copies where copy = $1`, TextEditionsCopy).Scan(&copied); err != nil {
			return err
		}
	}
	return nil
}

func (w *editionsWorld) again() {
	w.t.Helper()
	w.exec(`update table_copies set copied_at = coalesce(copied_at, now()), place = place || jsonb_build_object('compare_ended_at', now()) where copy = $1`, TextEditionsCopy)
	if err := w.run(&TextEditions{}); err != nil {
		w.t.Fatalf("copy the open texts again: %v", err)
	}
}

func (w *editionsWorld) compare() (equal bool, counts map[string]int64) {
	w.t.Helper()
	w.exec(`update table_copies set copied_at = coalesce(copied_at, now()), place = place - 'compare_ended_at' where copy = $1`, TextEditionsCopy)
	if err := w.run(withoutAgain{&TextEditions{}}); err != nil {
		w.t.Fatalf("compare text_editions: %v", err)
	}
	if err := w.database.Pool.QueryRow(w.t.Context(), `select compared_at is not null, counts from table_copies where copy = $1`, TextEditionsCopy).Scan(&equal, &counts); err != nil {
		w.t.Fatal(err)
	}
	return equal, counts
}

func (w *editionsWorld) requireEqual(what string) map[string]int64 {
	w.t.Helper()
	equal, counts := w.compare()
	if open := w.read(`select concat_ws(' ', kind, id, why, detail) from table_copy_open order by 1 limit 5`); !equal || len(open) > 0 {
		for index, mark := range open {
			of := strings.Fields(mark)
			open[index] += "\n\t" + strings.Join(w.editions(of[0], of[1]), "\n\t")
		}
		w.t.Fatalf("%s the two places are not the same, and the comparison counted %v:\n%s", what, counts, strings.Join(open, "\n"))
	}
	return counts
}
