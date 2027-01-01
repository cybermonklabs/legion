package onesource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

type besideServer struct {
	t     *testing.T
	db    *pgx.Conn
	mu    sync.Mutex
	busy  int
	most  int
	asked []string
	rows  map[string]int
}

func (s *besideServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.busy++
	s.most = max(s.most, s.busy)
	s.asked = append(s.asked, r.Method+" "+r.URL.Path)
	rows := s.rows[r.URL.Path]
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.busy--
	}()
	raw, _ := io.ReadAll(r.Body)
	var sent struct {
		Name   string `json:"name"`
		Anchor *struct {
			Artifact string `json:"artifact"`
		} `json:"anchor"`
	}
	_ = json.Unmarshal(raw, &sent)
	id := uuid.NewString()
	add := func(sql string, args ...any) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, err := s.db.Exec(context.Background(), sql, args...); err != nil {
			s.t.Error(err)
		}
	}
	answer := any(map[string]any{"id": id, "key": "PROBEA-7", "token": "a token", "ask": map[string]any{"id": id}, "artifact": map[string]any{"id": id}})
	switch {
	case strings.HasPrefix(r.URL.Path, "/rows/"):
		answer = make([]int, rows)
	case strings.HasSuffix(r.URL.Path, "/answers"):
		answer = map[string]any{"items": make([]int, rows)}
	case strings.HasSuffix(r.URL.Path, "/artifacts"):
		add(`insert into artifacts values ($1, 'projects/PROBEA/' || $2)`, id, sent.Name)
		if sent.Name == "choices.md" {
			add(`insert into asks values (gen_random_uuid(), $1, null)`, id)
		}
	case sent.Anchor != nil:
		add(`insert into asks values ($1, null, jsonb_build_object('artifact_id', $2::text))`, id, sent.Anchor.Artifact)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func (s *besideServer) times(is func(asked string) bool) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, one := range s.asked {
		if is(one) {
			n++
		}
	}
	return n
}

func besideAMigration(t *testing.T) (*besideServer, *onesource.Station, *onesource.Client, *bytes.Buffer) {
	t.Helper()
	db := connected(t)
	mustExec(t, db, `alter schema public rename to aside; create schema public;
		create table projects (key text, visibility text); insert into projects values ('BUSY', 'public'), ('PROBEA', 'public'), ('HIDDEN', 'private');
		create table issues (project_key text); insert into issues select 'BUSY' from generate_series(1, 9);
		create table artifacts (id uuid, ref_key text); create table asks (id uuid, block_artifact_id uuid, anchor jsonb);
		create table search_items_queue (id int); insert into search_items_queue values (1);
		create table schema_migrations (version bigint); insert into schema_migrations values (1)`)
	s := &besideServer{t: t, db: db, rows: map[string]int{"/rows/one": 3, "/rows/two": 3}}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	log := &bytes.Buffer{}
	station := &onesource.Station{Log: onesource.NewLog(log, time.Now), Database: db.Config().Copy(), Now: time.Now}
	list := func(name onesource.Word) onesource.Asked {
		return onesource.Asked{List: onesource.List{Name: name, Request: func(onesource.Target, onesource.Times) onesource.Call {
			return onesource.Call{Method: http.MethodGet, Path: "/rows/" + string(name), Person: "reader@example.invalid"}
		}}, Target: onesource.Target{Place: "#1", ID: "PROBEA-1"}}
	}
	onesource.Choose(station, "reader@example.invalid", []onesource.Asked{list("one"), list("two")})
	return s, station, onesource.NewClient(server.URL, "a token", &signin.People{}), log
}

func TestTheAnswersOfEachSessionAreCountedWhileTheServerTakesTheirStart(t *testing.T) {
	t.Parallel()
	s, station, client, _ := besideAMigration(t)
	s.rows["/api/v1/agents/first/answers"], s.rows["/api/v1/agents/third/answers"] = 5, 2
	now := time.Now()
	for name, c := range map[string]struct {
		since time.Duration
		want  []int64
	}{"a start of this week": {100 * time.Hour, []int64{5, 0, 2}}, "a start that the server refuses": {168 * time.Hour, nil}} {
		onesource.AnswersOf(station, onesource.Times{Newest: now.Add(-time.Hour), Since: now.Add(-c.since)}, "first", "second", "third")
		if held, err := station.Held(t.Context(), client); err != nil || !slices.Equal(held.Answers, c.want) {
			t.Errorf("%s: %d, %v; want %d", name, held.Answers, err, c.want)
		}
	}
	if n := s.times(func(one string) bool { return strings.HasSuffix(one, "/answers") }); n != 3 {
		t.Errorf("%d requests for answers; want one for each session", n)
	}
}

func TestOneClientWritesInTurnBesideAMigrationAndClosesWhatItOpened(t *testing.T) {
	t.Parallel()
	s, station, client, log := besideAMigration(t)
	const every = 10 * time.Millisecond
	var atStart, atEnd int
	var long time.Duration
	every1 := func(string) bool { return true }
	more := func() {
		for was, end := s.times(every1), time.Now().Add(time.Minute); s.times(every1) < was+75 && time.Now().Before(end); {
			time.Sleep(every)
		}
	}
	waits, err := station.WriteBeside(context.Background(), client, every, nil, func() error {
		began := time.Now()
		atStart = s.times(every1)
		more()
		if _, err := s.db.Exec(context.Background(), `insert into schema_migrations values (2)`); err != nil {
			return err
		}
		more()
		atEnd, long = s.times(every1), time.Since(began)
		_, err := s.db.Exec(context.Background(), `insert into schema_migrations values (3)`)
		return err
	})
	if err != nil {
		t.Fatal(err, log.String())
	}
	if met := waits.Migrations; len(met) != 2 || met[0].Version != 2 || met[1].Version != 3 || met[0].Acts < 5 || met[1].Acts < 5 || met[0].Longest <= 0 || met[0].Acts+met[1].Acts > waits.Writes+1 || !strings.Contains(log.String(), "writes beside one migration") {
		t.Errorf("beside the two migrations %+v of %d writes", met, waits.Writes)
	}
	if s.most != 1 {
		t.Errorf("%d requests at one time; want one after the other", s.most)
	}
	if sent := atEnd - atStart; sent < 20 || sent > int(long/every)+2 {
		t.Errorf("%d requests in %s; want at most one each %s", sent, long, every)
	}
	if waits.Writes < 20 || waits.Failed != 0 || waits.Longest <= 0 || waits.Kind == "" || len(waits.Changed) != 0 {
		t.Errorf("the waits are %+v", waits)
	}
	if n := s.times(func(one string) bool { return one == "POST /api/v2/going-requests" }); n != 5 {
		t.Errorf("%d short answers; want 5", n)
	}
	if n := s.times(func(one string) bool {
		return one == "POST /api/v1/projects" || strings.Contains(one, "/projects/") && !strings.Contains(one, "/projects/PROBEA/")
	}); n != 0 {
		t.Errorf("%d requests make a project or write in another one", n)
	}
	questions := s.times(func(one string) bool { return strings.HasPrefix(one, "POST") && strings.HasSuffix(one, "/asks") })
	if closed := s.times(func(one string) bool { return strings.HasSuffix(one, "/resolve") }); questions < 3 || closed != questions+1 {
		t.Errorf("%d questions are closed of %d that were asked and the one in a block", closed, questions)
	}
	if runs, stopped := s.times(func(one string) bool { return one == "POST /api/v2/going-runs" }), s.times(func(one string) bool { return strings.HasPrefix(one, "PUT /api/v2/going-runs/") }); runs == 0 || stopped < runs {
		t.Errorf("%d of %d queued runs are stopped", stopped, runs)
	}
}

func TestAnItemWhoseRowsChangeBesideAMigrationIsNamed(t *testing.T) {
	t.Parallel()
	s, station, client, log := besideAMigration(t)
	held, err := station.Held(t.Context(), client)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.rows["/rows/two"] = 4
	s.mu.Unlock()
	changed, err := station.Changed(t.Context(), client, held)
	if err != nil {
		t.Fatal(err)
	}
	if want := []onesource.ItemOf{{Subject: "two", Item: "#1 PROBEA-1"}}; !slices.Equal(changed, want) || !strings.Contains(log.String(), `"subject":"two","item":"#1 PROBEA-1","before":3,"after":4`) {
		t.Errorf("the changed items are %+v; want %+v\n%s", changed, want, log.String())
	}
}

func TestAListWhoseStartGetsTooOldIsNotReadAnyMore(t *testing.T) {
	t.Parallel()
	s, station, client, log := besideAMigration(t)
	now := time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC)
	station.Now = func() time.Time { return now }
	old := answersList(t)
	old.Request = func(onesource.Target, onesource.Times) onesource.Call {
		return onesource.Call{Method: http.MethodGet, Path: "/rows/one", Person: "reader@example.invalid"}
	}
	asked := []onesource.Asked{{List: old, Target: onesource.Target{Place: "#1", ID: "one"}}}
	old.Rows, asked[0].List.Rows = "", ""
	onesource.ChooseAt(station, "reader@example.invalid", onesource.Times{Newest: now.Add(-30 * time.Hour), Since: now.Add(-102 * time.Hour)}, asked)
	reads := func() int { return s.times(func(one string) bool { return one == "GET /rows/one" }) }
	held, err := station.Held(t.Context(), client)
	if err != nil || len(held.Rows) != 1 || reads() != 1 {
		t.Fatalf("held %+v, %v, after %d reads; want the rows of the one item", held.Rows, err, reads())
	}
	pace := func() error {
		_, err := onesource.PaceOf(station, old.Name, client).Ready(t.Context())
		return err
	}
	if err := pace(); err != nil {
		t.Errorf("the hour asks for the list with %v", err)
	}
	now = now.Add(66 * time.Hour)
	changed, err := station.Changed(t.Context(), client, held)
	if err != nil || len(changed) != 0 || reads() != 1 {
		t.Errorf("changed %+v, %v, after %d reads; want no read and no changed item\n%s", changed, err, reads(), log.String())
	}
	if err := pace(); !errors.Is(err, onesource.ErrLeftOut) {
		t.Errorf("the hour asks for a list that the server refuses: %v", err)
	}
	now = now.Add(-66 * time.Hour)
	onesource.ChooseAt(station, "reader@example.invalid", onesource.Times{Newest: now.Add(-30 * time.Hour), Since: now.Add(-102 * time.Hour)}, nil)
	if err := pace(); !errors.Is(err, onesource.ErrLeftOut) {
		t.Errorf("the hour asks for a list without an item: %v", err)
	}
}

func TestAMigrationThatFailsEndsTheWritesBesideIt(t *testing.T) {
	t.Parallel()
	_, station, client, _ := besideAMigration(t)
	broken := onesource.Refuse("the migration broke")
	if _, err := station.WriteBeside(context.Background(), client, time.Millisecond, nil, func() error { return broken }); !errors.Is(err, broken) {
		t.Errorf("the end of the migration is lost: %v", err)
	}
	began := false
	_, err := station.WriteBeside(context.Background(), client, time.Millisecond, func() error { return broken }, func() error { began = true; return nil })
	if !errors.Is(err, broken) || began {
		t.Errorf("where nobody could say that the writes begin: %v, and the migration began: %v", err, began)
	}
}

func TestTheQueuesOfTheSearchAreWaitedForUntilTheyAreAsShortAsBefore(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	writer, err := pgx.ConnectConfig(context.Background(), conn.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close(context.Background()) })
	mustExec(t, conn, `alter schema public rename to aside; create schema public; create table search_items_queue (id int); create table embedding_queue (id int);
		insert into search_items_queue select generate_series(1, 6)`)
	before := map[string]int64{"search_items_queue": 2, "embedding_queue": 0}
	wait := func(within, still time.Duration) (time.Duration, string) {
		t.Helper()
		var log bytes.Buffer
		began := time.Now()
		if err := onesource.DrainedWithin(context.Background(), onesource.NewLog(&log, time.Now), conn, before, within, still, 5*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		return time.Since(began), log.String()
	}
	emptied := make(chan error, 1)
	go func() {
		for n := 6; n > 2; n-- {
			time.Sleep(100 * time.Millisecond)
			if _, err := writer.Exec(context.Background(), `delete from search_items_queue where id = $1`, n); err != nil {
				emptied <- err
				return
			}
		}
		emptied <- nil
	}()
	took, said := wait(time.Minute, 30*time.Second)
	if err := <-emptied; err != nil {
		t.Fatal(err)
	}
	if took < 350*time.Millisecond || took > 20*time.Second || !strings.Contains(said, `"table":"search_items_queue","before":2,"rows":2,"as_short_as_before":true`) || !strings.Contains(said, `"table":"embedding_queue"`) {
		t.Errorf("after %s: %s", took, said)
	}
	mustExec(t, conn, `insert into embedding_queue values (1)`)
	for name, c := range map[string]struct{ within, still time.Duration }{"no longer falls": {time.Minute, 100 * time.Millisecond}, "takes too long": {100 * time.Millisecond, time.Minute}} {
		if took, said := wait(c.within, c.still); took > 20*time.Second || !strings.Contains(said, `"table":"embedding_queue","before":0,"rows":1,"as_short_as_before":false`) {
			t.Errorf("a queue that %s: after %s: %s", name, took, fmt.Sprint(said))
		}
	}
}
