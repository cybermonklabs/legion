package onesource

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	shortAnswersBeside = 5
	queuesWithin       = 10 * time.Minute
	queuesEvery        = 5 * time.Second
	queuesStill        = 2 * time.Minute
)

var errEnough = errors.New("no more short answers in this step")

// WriteBeside has one client write while migrate runs: one act after the other, every so often, in a
// project that is there already, by people and sessions of its own. Afterwards it closes what it left
// open. ready is told once the client can write, so that whoever migrates begins no earlier.
func (s *Station) WriteBeside(ctx context.Context, client *Client, every time.Duration, ready func() error, migrate func() error) (Waits, error) {
	db, err := pgx.ConnectConfig(ctx, s.Database)
	if err != nil {
		return Waits{}, Fail("connecting to the database", err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	domain := "measures.invalid"
	if s.chosen != nil {
		if _, of, signsIn := strings.Cut(s.chosen.Reader, "@"); signsIn {
			domain = of
		}
	}
	acts, err := actsWithin(ctx, db, client, domain)
	if err != nil {
		return Waits{}, err
	}
	if ready != nil {
		if err := ready(); err != nil {
			return Waits{}, err
		}
	}
	watched, watching := WatchVersions(ctx, s.Database)
	began := time.Now()
	failed := acts.inTurn(ctx, every, migrate)
	waits := Waits{}
	done := acts.Done()
	if watching == nil {
		var seen Watched
		seen, watching = watched()
		waits.Migrations = AlongsideEach(done, began, seen.Versions)
	}
	if watching != nil {
		s.Log.Say("nobody watched the migrations to their end, so the wait beside each one is not known", Failure("why", watching))
	}
	for _, one := range waits.Migrations {
		s.Log.Say("writes beside one migration", Count("version", one.Version), Count("writes", one.Acts), Count("longest_ms", one.Longest), Name("kind", Word(one.Kind)))
	}
	for _, one := range WaitedFor(done, began, time.Now()) {
		waits.Writes, waits.Failed = waits.Writes+one.Inside, waits.Failed+one.Failed
		if took := milliseconds(one.LongestIn); took > waits.Longest {
			waits.Longest, waits.Kind = took, string(one.Name)
		}
		if one.Failed > 0 {
			s.Log.Say("a write beside the migration failed", Name("write", one.Name), Count("times", one.Failed), Failure("why", one.Why))
		}
	}
	if failed != nil {
		return waits, failed
	}
	if left, err := acts.close(ctx); err != nil {
		s.Log.Say("some of what the writes made is left", Failure("why", err), Count("left", left))
	}
	return waits, nil
}

// Held gives the rows of each item, the answers of each session and the lengths of the queues of the
// search.
func (s *Station) Held(ctx context.Context, client *Client) (held Before, err error) {
	if held.Rows, err = s.rowsOfItems(ctx, client); err != nil {
		return Before{}, err
	}
	if held.Answers, err = s.answersOfSessions(ctx, client); err != nil {
		return Before{}, err
	}
	err = onDatabase(ctx, s.Database, func(db *pgx.Conn) error {
		held.Queues, err = queued(ctx, db)
		return err
	})
	return held, err
}

// Changed waits until the queues of the search are as long as before, and names the items whose rows
// are then other ones: the next build would be measured on other rows than the last.
func (s *Station) Changed(ctx context.Context, client *Client, before Before) (changed []ItemOf, err error) {
	if err := onDatabase(ctx, s.Database, func(db *pgx.Conn) error { return drained(ctx, s.Log, db, before.Queues) }); err != nil {
		return nil, err
	}
	after, err := s.rowsOfItems(ctx, client)
	if err != nil {
		return nil, err
	}
	now := map[ItemOf]int64{}
	_, without := s.comparable()
	for _, one := range after {
		now[one.ItemOf] = one.Rows
	}
	for _, one := range before.Rows {
		if slices.ContainsFunc(without, func(list Item) bool { return list.Subject == one.Subject }) {
			continue
		}
		if rows, known := now[one.ItemOf]; !known || rows != one.Rows {
			changed = append(changed, one.ItemOf)
			s.Log.Say("the rows of an item changed beside a migration, so it is left out for both builds", Name("subject", Word(one.Subject)), Placed("item", one.Item), Count("before", one.Rows), Count("after", rows))
		}
	}
	return changed, nil
}

func actsWithin(ctx context.Context, db *pgx.Conn, client *Client, domain string) (*Acts, error) {
	projects, err := column(ctx, db, `select p.key from projects p where p.visibility = 'public' order by p.key <> $1, (select count(*) from issues i where i.project_key = p.key) desc limit 1`, probed)
	if err != nil {
		return nil, Fail("a project for the writes beside a migration", err)
	}
	if len(projects) == 0 {
		return nil, Refuse("no public project for the writes beside a migration")
	}
	a := &Acts{Client: client, Project: projects[0], Person: ownSession + "@" + domain, shorts: shortAnswersBeside}
	if err := a.open(ctx, db); err != nil {
		return nil, err
	}
	a.Changed[0] = a.Quotes
	return a, nil
}

func (a *Acts) inTurn(ctx context.Context, every time.Duration, do func() error) error {
	over := make(chan struct{})
	ended := make(chan struct{})
	a.every = every
	go func() {
		defer close(ended)
		turns := append(a.streams()[:1], a.loops()[streamsAtOnce:]...)
		for turn := 0; ; turn++ {
			select {
			case <-over:
				return
			case <-ctx.Done():
				return
			default:
			}
			if err := turns[turn%len(turns)](ctx); err != nil && !errors.Is(err, errEnough) {
				a.broke(err)
			}
		}
	}()
	err := do()
	close(over)
	<-ended
	return err
}

func (a *Acts) close(ctx context.Context) (left int, err error) {
	a.every = 0
	for _, call := range a.opened {
		call.Wants = []int{http.StatusOK, http.StatusNoContent, http.StatusNotFound, http.StatusConflict, http.StatusGone}
		if _, err = a.Client.Do(ctx, call); err != nil {
			left++
		}
	}
	if left > 0 {
		return left, Fail("closing what the writes left open", err)
	}
	return 0, nil
}

// ItemOf names an item of a list.
type ItemOf struct {
	Subject string `json:"subject"`
	Item    string `json:"item"`
}

func (s *Station) rowsOfItems(ctx context.Context, client *Client) (rows []RowsOf, err error) {
	if s.chosen == nil && s.stored != nil {
		if err := onDatabase(ctx, s.Database, func(db *pgx.Conn) error { return s.choice(ctx, db, client) }); err != nil {
			return nil, err
		}
	}
	if s.chosen == nil {
		return nil, nil
	}
	asked, _ := s.comparable()
	for _, one := range asked {
		if one.List.Ranked == ofRuns || one.List.Ranked == ofUnseen || one.List.Statement != "" {
			continue
		}
		answer, err := client.Do(ctx, one.List.Request(one.Target, s.chosen.Times))
		if err != nil {
			return nil, Fail("the number of rows of "+one.List.Name, err)
		}
		many, err := one.List.RowsIn(answer.Body)
		if err != nil {
			return nil, err
		}
		rows = append(rows, RowsOf{ItemOf{string(one.List.Name), one.Target.name()}, many})
	}
	return rows, nil
}

func (s *Station) answersOfSessions(ctx context.Context, client *Client) (rows []int64, err error) {
	if s.chosen == nil {
		return nil, nil
	}
	lists := Lists(s.chosen.Reader)
	list := lists[slices.IndexFunc(lists, func(l List) bool { return l.Ranked == delivered })]
	if list.Without(s.chosen.Times, s.Now()) != "" {
		return nil, nil
	}
	for _, session := range s.chosen.Sessions {
		answer, err := client.Do(ctx, list.Request(Target{ID: session}, s.chosen.Times))
		if err != nil {
			return nil, Fail("the answers of a session", err)
		}
		many, err := list.RowsIn(answer.Body)
		if err != nil {
			return nil, err
		}
		rows = append(rows, many)
	}
	return rows, nil
}

var queues = []string{"search_items_queue", "search_term_queue", "embedding_queue"}

func queued(ctx context.Context, db *pgx.Conn) (map[string]int64, error) {
	rows := map[string]int64{}
	for _, queue := range queues {
		there, err := column(ctx, db, `select 'yes' where to_regclass('public.`+queue+`') is not null`)
		if err != nil {
			return nil, Fail("the queues of the search", err)
		}
		if len(there) == 0 {
			continue
		}
		var n int64
		if err := db.QueryRow(ctx, `select count(*) from public.`+queue).Scan(&n); err != nil {
			return nil, Fail("the queues of the search", err)
		}
		rows[queue] = n
	}
	return rows, nil
}

func drained(ctx context.Context, log *Log, db *pgx.Conn, before map[string]int64) error {
	return drainedWithin(ctx, log, db, before, queuesWithin, queuesStill, queuesEvery)
}

func drainedWithin(ctx context.Context, log *Log, db *pgx.Conn, before map[string]int64, within, still, every time.Duration) error {
	began := time.Now()
	least, fell := map[string]int64{}, began
	for {
		now, err := queued(ctx, db)
		if err != nil {
			return err
		}
		var more int64
		for queue, rows := range now {
			if was, known := least[queue]; !known || rows < was {
				least[queue], fell = rows, time.Now()
			}
			more += max(0, rows-before[queue])
		}
		if more == 0 || time.Since(began) >= within || time.Since(fell) >= still {
			for _, queue := range queues {
				if rows, known := now[queue]; known {
					log.Say("a queue of the search after the writes beside a migration", Name("table", Word(queue)), Count("before", before[queue]), Count("rows", rows), Yes("as_short_as_before", rows <= before[queue]))
				}
			}
			return nil
		}
		if err := pause(ctx, every); err != nil {
			return err
		}
	}
}
