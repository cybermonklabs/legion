package onesource

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// Saver reads every row of a kind through a server, and keeps the marks of its fields.
type Saver struct {
	Client         *Client
	Database       *pgx.ConnConfig
	Marks          *Marks
	Log            *Log
	Reader         string
	Tokens         map[string]string
	Workers, Batch int
	Later          []string
}

// Saving is what one pass over the rows of a kind found.
type Saving struct {
	Rows    Rows
	Read    int
	Refused map[string]int
	Failed  []Difference
	Differ  []Difference
	Owed    int
}

var hides = []Status{http.StatusForbidden, http.StatusNotFound, http.StatusGone}

type row struct{ id, login, token, session string }

const refusedField = "(refused)"

func (s *Saver) rows(ctx context.Context, db *pgx.Conn, kind Word) ([]row, error) {
	statement := map[Word]string{
		aComment:     `select id::text, '', '', coalesce(direct_session_id, '') from public.comments order by id`,
		aQuestion:    `select id::text, '', '', '' from public.asks order by id`,
		aQueuedRun:   `select id::text, author_login, '', '' from public.going_runs order by id`,
		aShortAnswer: `select id::text, case when author->>'kind' = 'user' then author->>'id' else '' end, coalesce(author->>'owner', ''), '' from public.going_requests order by id`,
	}[kind]
	asked, err := db.Query(ctx, statement)
	if err != nil {
		return nil, Fail("the ids of each "+kind, err)
	}
	rows, err := pgx.CollectRows(asked, func(from pgx.CollectableRow) (one row, err error) {
		return one, from.Scan(&one.id, &one.login, &one.token, &one.session)
	})
	if err != nil {
		return nil, Fail("the ids of each "+kind, err)
	}
	for i := range rows {
		if kind == aComment || kind == aQuestion {
			rows[i].login = s.Reader
		} else if rows[i].token != "" {
			rows[i].token = s.Tokens[rows[i].token]
		}
	}
	return rows, nil
}

func (r row) call(kind Word) Call {
	path := map[Word]string{aComment: "/api/v1/comments/", aQuestion: "/api/v1/asks/", aQueuedRun: "/api/v2/going-runs/", aShortAnswer: "/api/v2/going-requests/"}[kind] + r.id
	if kind == aShortAnswer {
		path += "/stream"
	}
	if r.session != "" {
		path += "?session=" + url.QueryEscape(r.session)
	}
	call := get(r.login, path)
	call.Token = r.token
	return call
}

type saved struct {
	marks []mark
	facts facts
	held  map[string]any
	code  string
	fault bool
}

// Save reads each row of the kind. It keeps the marks of those that keep names, or of all where it
// is nil, and compares the facts of every row that the server shows with the graph.
func (s *Saver) Save(ctx context.Context, kind Word, keep Rows) (_ *Saving, err error) {
	db, err := connect(ctx, s.Database)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	rows, err := s.rows(ctx, db, kind)
	if err != nil {
		return nil, err
	}
	out := &Saving{Rows: make(Rows, len(rows)), Refused: map[string]int{}}
	done := 0
	for batch := range slices.Chunk(rows, s.Batch) {
		read, err := s.fetch(ctx, kind, batch)
		if err != nil {
			return nil, err
		}
		if err := s.compare(ctx, db, kind, batch, read, out); err != nil {
			return nil, err
		}
		for i, one := range read {
			if one.code == "" {
				out.Read++
			} else {
				out.Refused[one.code]++
			}
			if one.fault {
				out.Failed = append(out.Failed, Difference{kind, batch[i].id, []string{refusedField}})
			}
			if _, wanted := keep[batch[i].id]; keep == nil || wanted {
				out.Rows[batch[i].id] = one.marks
			}
		}
		if before := done / progressEvery; (done+len(batch))/progressEvery > before {
			s.Log.Say("rows are saved", Name("kind", kind), Count("rows", done+len(batch)), Count("of", len(rows)), Count("failed", len(out.Failed)))
		}
		done += len(batch)
	}
	return out, nil
}

const progressEvery = 100_000

func (s *Saver) fetch(ctx context.Context, kind Word, batch []row) ([]saved, error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	read := make([]saved, len(batch))
	next := make(chan int)
	var reading sync.WaitGroup
	for range s.Workers {
		reading.Go(func() {
			for i := range next {
				var err error
				if read[i], err = s.one(ctx, kind, batch[i]); err != nil {
					stop(err)
				}
			}
		})
	}
	for i := range batch {
		select {
		case next <- i:
		case <-ctx.Done():
		}
	}
	close(next)
	reading.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, Fail("saving each "+kind, err)
	}
	return read, nil
}

func (s *Saver) one(ctx context.Context, kind Word, one row) (out saved, err error) {
	answer, err := s.Client.Again(ctx, one.call(kind))
	var no refused
	if errors.As(err, &no) {
		out.code, out.fault = no.Error(), !slices.Contains(hides, no.Status)
		one, err := s.Marks.of(refusedField, out.code)
		out.marks = []mark{one}
		return out, err
	}
	if err != nil {
		return out, err
	}
	if kind == aShortAnswer {
		parts := frames(answer.Body)
		out.held = map[string]any{"parts": parts}
		answer.Body = []byte(canonical(out.held))
	} else {
		out.held = object(answer.Body)
	}
	if len(out.held) == 0 {
		return out, Refuse("an answer is no object")
	}
	out.marks, err = s.Marks.Fields(answer.Body)
	return out, err
}

func (s *Saver) compare(ctx context.Context, db *pgx.Conn, kind Word, batch []row, read []saved, out *Saving) error {
	var ids []string
	documents := map[string]string{}
	for i, one := range read {
		if one.code == "" {
			ids = append(ids, batch[i].id)
			documentsIn(kind, one.held, documents)
		}
	}
	if err := addresses(ctx, db, documents); err != nil {
		return err
	}
	items, err := fromGraph(ctx, db, nodeOf[kind], ids)
	if err != nil {
		return err
	}
	var bare []string
	for i, one := range read {
		if one.code != "" {
			continue
		}
		item := items[batch[i].id]
		if item == nil {
			bare = append(bare, batch[i].id)
			continue
		}
		if !item.stands(kind) {
			out.Differ = append(out.Differ, Difference{kind, batch[i].id, []string{factNode}})
			continue
		}
		if fields := apart(shown(kind, one.held, documents), item.stated(kind), s.Later); len(fields) > 0 {
			out.Differ = append(out.Differ, Difference{kind, batch[i].id, fields})
		}
	}
	faults, owed, err := nodeless(ctx, db, kind, bare)
	out.Differ, out.Owed = append(out.Differ, faults...), out.Owed+owed
	return err
}

func apart(a, b facts, without []string) (fields []string) {
	for name := range a {
		if a[name] != b[name] && !slices.Contains(without, name) {
			fields = append(fields, name)
		}
	}
	for name := range b {
		if _, there := a[name]; !there && !slices.Contains(without, name) {
			fields = append(fields, name)
		}
	}
	slices.Sort(fields)
	return fields
}

func documentsIn(kind Word, held map[string]any, documents map[string]string) {
	row, _ := held[map[Word]string{aComment: "comment", aQuestion: "ask"}[kind]].(map[string]any)
	anchor, _ := row["anchor"].(map[string]any)
	block, _ := row["block_artifact"].(map[string]any)
	for _, id := range []any{row["artifact_id"], anchor["artifact_id"], block["id"]} {
		if id, is := id.(string); is && id != "" {
			documents[id] = "(no document " + id + ")"
		}
	}
}

func addresses(ctx context.Context, db *pgx.Conn, documents map[string]string) error {
	var ids []string
	for id := range documents {
		ids = append(ids, id)
	}
	rows, err := db.Query(ctx, `select id::text, ref_key from public.artifacts where id = any($1::uuid[])`, ids)
	if err != nil {
		return Fail("the addresses of the documents", err)
	}
	var id, address string
	if _, err := pgx.ForEachRow(rows, []any{&id, &address}, func() error {
		documents[strings.Clone(id)] = strings.Clone(address)
		return nil
	}); err != nil {
		return Fail("the addresses of the documents", err)
	}
	return nil
}
