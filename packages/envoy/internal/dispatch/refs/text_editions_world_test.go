package refs

import (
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
)

var longWord = strings.Repeat("é", 9000)

var editionsBegan = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

type editionsWorld struct {
	t        testing.TB
	database *store.Store
	document string
	owner    store.Owner
	saves    int
	events   int
}

func newEditionsWorld(t testing.TB) *editionsWorld {
	t.Helper()
	w := &editionsWorld{t: t, database: storetest.Open(t), owner: store.IssueOwner("EDN-1")}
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

type editionsSave struct {
	w  *editionsWorld
	tx pgx.Tx
	at time.Time
}

func (w *editionsWorld) save(write func(s *editionsSave)) {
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
		w.exec(`alter table ` + table + ` disable trigger text_editions_follow`)
	}
	write()
	for _, table := range editionTriggerTables {
		w.exec(`alter table ` + table + ` enable always trigger text_editions_follow`)
	}
}

func (s *editionsSave) exec(statement string, args ...any) {
	s.w.t.Helper()
	if _, err := s.tx.Exec(s.w.t.Context(), statement, args...); err != nil {
		s.w.t.Fatalf("%s: %v", statement, err)
	}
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
	var body string
	if err := s.tx.QueryRow(s.w.t.Context(), `select body from comments where id = $1`, id).Scan(&body); err != nil {
		s.w.t.Fatal(err)
	}
	if _, err := IndexItem(s.w.t.Context(), s.tx, ItemComment, id, body, testOrigins, s.at, nil, nil); err != nil {
		s.w.t.Fatalf("index %q: %v", body, err)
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
	s.exec(`insert into post_body_history (comment_id, body, edited_by, edited_at) select id, body, '{"kind":"user","id":"bob"}', $2 from comments where id = $1`, id, s.at)
}

func (s *editionsSave) reword(id, body string) {
	s.w.t.Helper()
	s.correct(id)
	s.exec(`update comments set body = $2, edited_at = $3 where id = $1`, id, body, s.at)
	s.event("comment.edited", map[string]any{"id": id, "body": body, "edited_at": s.at})
}

func (s *editionsSave) remove(id string) {
	s.w.t.Helper()
	s.correct(id)
	s.exec(`update comments set body = '', deleted_at = $2, deleted_by = '{"kind":"user","id":"bob"}' where id = $1`, id, s.at)
	s.index(id)
	if err := store.RunWrite(s.w.t.Context(), s.tx, func(b *store.WriteBatch) error { return TombstoneItem(b, ItemComment, id) }); err != nil {
		s.w.t.Fatal(err)
	}
}

func (s *editionsSave) indexAsk(ask *model.Ask) {
	s.w.t.Helper()
	ctx := context.Background()
	stored, err := ReadItemIndex(ctx, s.tx, ItemAsk, ask.ID)
	if err != nil {
		s.w.t.Fatal(err)
	}
	indexing, err := PlanAskParts(stored, NewReader(ctx, s.tx, ask.Author, "ask", ask.ID, testOrigins), *ask, AskIndexedText(*ask, false), s.at)
	if err != nil {
		s.w.t.Fatal(err)
	}
	if err := store.RunWrite(ctx, s.tx, func(b *store.WriteBatch) error { indexing.Queue(b); return nil }); err != nil {
		s.w.t.Fatal(err)
	}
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
	s.indexAsk(ask)
	s.event("ask.opened", model.NewAskEventPayload(*ask, model.ReferenceChanges{}, ""))
	return ask
}

func (s *editionsSave) rewordAsk(ask *model.Ask, question string, labels ...string) {
	s.w.t.Helper()
	edited := s.at.Format(time.RFC3339Nano)
	ask.Question, ask.Options, ask.EditedAt = question, askLabels(labels...), &edited
	encoded, err := json.Marshal(ask.Options)
	if err != nil {
		s.w.t.Fatal(err)
	}
	s.exec(`update asks set question = $2, options = $3, edited_at = $4 where id = $1`, ask.ID, question, encoded, s.at)
	s.indexAsk(ask)
	s.event("ask.edited", model.NewAskEditEventPayload(*ask, model.AskEditPrevious{}, model.Actor{Kind: "user", ID: "alice"}, model.ReferenceChanges{}, ""))
}

func (s *editionsSave) answer(ask *model.Ask, user, text string, selected ...string) {
	s.w.t.Helper()
	ask.Answer, ask.State = &model.AskAnswer{User: user, Selected: selected, Text: &text, At: s.at}, "answered"
	encoded, err := json.Marshal(ask.Answer)
	if err != nil {
		s.w.t.Fatal(err)
	}
	s.exec(`select by_hand.settle($1::uuid, 'answered', $2)`, ask.ID, encoded)
	s.indexAsk(ask)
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
	return w.database.NewTableCopyJob(TextEditionsCopy, copied, slog.New(slog.DiscardHandler), clock.Real(), time.Hour)
}

func (w *editionsWorld) fill() (map[string]int, error) {
	if _, err := w.database.Pool.Exec(w.t.Context(), `update table_copies set place = '{}', copied_at = null where copy = $1`, TextEditionsCopy); err != nil {
		return nil, err
	}
	for job := w.job(&TextEditions{}); ; {
		if _, err := job.Step(w.t.Context()); err != nil {
			return nil, err
		}
		var copied bool
		var counts map[string]int
		if err := w.database.Pool.QueryRow(w.t.Context(), `select copied_at is not null, place -> 'fill' -> 'counts' from table_copies where copy = $1`, TextEditionsCopy).Scan(&copied, &counts); err != nil {
			return nil, err
		}
		if copied {
			return counts, nil
		}
	}
}

func (w *editionsWorld) compare() map[string]int64 {
	w.t.Helper()
	step := func(run func(tx pgx.Tx) error) {
		w.t.Helper()
		if err := w.step(run); err != nil {
			w.t.Fatalf("compare text_editions: %v", err)
		}
	}
	var place json.RawMessage
	counts := map[string]int64{}
	for done := false; !done; {
		step(func(tx pgx.Tx) error {
			compared, err := (&TextEditions{}).Compare(w.t.Context(), tx, place)
			if err != nil {
				return err
			}
			place, done = compared.Next, compared.Done
			for name, count := range compared.Counts {
				counts[name] += count
			}
			return store.MarkTableCopyOpen(w.t.Context(), tx, TextEditionsCopy, compared.Differs)
		})
	}
	var differs []store.OpenTableCopyItem
	step(func(tx pgx.Tx) (err error) {
		differs, err = store.ReadTableCopyOpen(w.t.Context(), tx, TextEditionsCopy, []string{store.TableCopyDiffers}, store.OpenTableCopyItem{}, 1000)
		return err
	})
	for _, item := range differs {
		step(func(tx pgx.Tx) error {
			if equal, err := (&TextEditions{}).Equal(w.t.Context(), tx, item); err != nil || !equal {
				return err
			}
			return store.CloseTableCopyOpen(w.t.Context(), tx, TextEditionsCopy, item)
		})
	}
	return counts
}

func (w *editionsWorld) requireEqual(what string) map[string]int64 {
	w.t.Helper()
	counts := w.compare()
	if open := w.read(`select concat_ws(' ', kind, id, why, detail) from table_copy_open order by 1 limit 5`); len(open) > 0 {
		for index, mark := range open {
			of := strings.Fields(mark)
			open[index] += "\n\t" + strings.Join(w.editions(of[0], of[1]), "\n\t")
		}
		w.t.Fatalf("%s the two places are not the same:\n%s", what, strings.Join(open, "\n"))
	}
	return counts
}

func (w *editionsWorld) again() {
	w.t.Helper()
	after := store.OpenTableCopyItem{}
	for found := true; found; {
		if err := w.step(func(tx pgx.Tx) error {
			items, err := store.ReadTableCopyOpen(w.t.Context(), tx, TextEditionsCopy, []string{store.TableCopyFailed, store.TableCopyToBuild}, after, 1)
			if found = len(items) > 0; err != nil || !found {
				return err
			}
			after = items[0]
			return (&TextEditions{}).Again(w.t.Context(), tx, after)
		}); err != nil {
			w.t.Errorf("copy %s %s again: %v", after.Kind, after.ID, err)
		}
	}
}
