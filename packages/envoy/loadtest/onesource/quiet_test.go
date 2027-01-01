package onesource_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

const planted = "a-planted-word"

func TestAFailedInsertPrintsNoWordOfItsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connection(t)
	mustExec(t, conn, `create temp table held (id int primary key, login text not null constraint held_login_short check (length(login) < 5), other text unique)`)
	mustExec(t, conn, `create temp table counted (id int)`)
	mustExec(t, conn, `insert into held values (1, 'ok', $1)`, planted)
	mustExec(t, conn, `create function pg_temp.refuse() returns trigger language plpgsql as $$ begin raise exception 'no room for %', new.login using detail = new.other; end $$`)

	for _, tc := range []struct {
		name, statement string
		args            []any
		want            []string
	}{
		{"a check", `insert into held values (2, $1, 'x')`, []any{planted}, []string{"SQLSTATE 23514", "table held", "constraint held_login_short"}},
		{"a repeated value", `insert into held values (3, 'ok', $1)`, []any{planted}, []string{"SQLSTATE 23505", "table held", "constraint held_other_key"}},
		{"a missing value", `insert into held values (4, null, $1)`, []any{planted}, []string{"SQLSTATE 23502", "table held", "column login"}},
		{"a cast", `insert into counted select ($1::text)::int`, []any{planted}, []string{"SQLSTATE 22P02"}},
		{"a trigger's own words", `do $$ begin raise exception using message = 'refused a-planted-word', detail = 'a-planted-word', table = 'a-planted-word is no name'; end $$`, nil, []string{"SQLSTATE P0001"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := conn.Exec(ctx, tc.statement, tc.args...)
			if err == nil {
				t.Fatal("the statement did not fail")
			}
			var server *pgconn.PgError
			if !errors.As(err, &server) || !strings.Contains(server.Message+server.Detail+server.Where, planted) {
				t.Fatalf("PostgreSQL's own error holds no planted word, so this case proves nothing: %v", err)
			}
			for _, wrapped := range []error{err, fmt.Errorf("insert %s: %w", planted, err), errors.Join(errors.New(planted), fmt.Errorf("row %s: %w", planted, err))} {
				said := onesource.Fail("insert", wrapped).Error()
				holdsNoWord(t, said)
				for _, want := range append([]string{"insert"}, tc.want...) {
					if !strings.Contains(said, want) {
						t.Errorf("the failure is %q; want %q in it", said, want)
					}
				}
			}
		})
	}
}

func TestAnErrorThatIsNoDatabaseErrorPrintsItsKindAlone(t *testing.T) {
	t.Parallel()
	exit := exec.Command("sh", "-c", "exit 7").Run()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New("open " + planted), "step: an error of kind *errors.errorString"},
		{fmt.Errorf("%s: %w", planted, context.DeadlineExceeded), "step: it ran out of time"},
		{fmt.Errorf("%s: %w", planted, context.Canceled), "step: it was stopped"},
		{fmt.Errorf("%s: %w", planted, exit), "step: a program ended with exit 7"},
		{fmt.Errorf("%s: %w", planted, onesource.Status(503)), "step: HTTP 503"},
		{onesource.Fail("inner", onesource.Status(404)), "step: inner: HTTP 404"},
		{errors.Join(exit, onesource.Refuse("it ended")), "step: a program ended with exit 7, and it ended"},
		{errors.Join(errors.New(planted), fmt.Errorf("%s: %w", planted, &exec.Error{Name: planted, Err: exec.ErrNotFound})), "step: an error of kind *errors.errorString, and an error of kind *errors.errorString"},
		{fmt.Errorf("%s: %w", planted, io.ErrUnexpectedEOF), "step: the connection failed"},
		{onesource.Refuse("the comparison after the multiply is not 0"), "step: the comparison after the multiply is not 0"},
	} {
		said := onesource.Fail("step", tc.err).Error()
		holdsNoWord(t, said)
		if said != tc.want {
			t.Errorf("the failure is %q; want %q", said, tc.want)
		}
	}
	if !errors.Is(onesource.Fail("step", context.Canceled), context.Canceled) {
		t.Error("a failure hides its cause from errors.Is")
	}
}

func TestAPlanPrintsNoWordOfItsConditions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connection(t)
	mustExec(t, conn, `create table public.notes (id int primary key, author jsonb, kind text)`)
	mustExec(t, conn, `insert into notes select n, jsonb_build_object('id', 'person-' || n % 50), 'k' || n % 7 from generate_series(1, 5000) n`)
	mustExec(t, conn, `create index notes_author on notes ((author->>'id')) where kind <> 'a-planted-word'`)
	mustExec(t, conn, `create table public.marks (note int primary key, word text)`)
	mustExec(t, conn, `insert into marks select n, 'a-planted-word' from generate_series(1, 5000) n`)
	mustExec(t, conn, `analyze notes, marks`)
	var raw []byte
	if err := conn.QueryRow(ctx, `explain (analyze, buffers, verbose, format json)
		with chosen as (select 'a-planted-word' as word)
		select n.id, c.word from notes n join marks m on m.note = n.id cross join chosen c
		where n.author->>'id' = 'person-7' and n.kind <> 'a-planted-word' and m.word = 'a-planted-word' order by n.author->>'id', n.id limit 20`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(planted)) {
		t.Fatal("PostgreSQL's plan holds no planted word, so this test proves nothing")
	}
	plan, err := onesource.ReadPlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	said, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	holdsNoWord(t, string(said))
	holdsNoWord(t, plan.Shape())
	for _, want := range []string{"notes_author", "marks", "Limit"} {
		if !strings.Contains(plan.Shape(), want) {
			t.Errorf("the plan's shape %q does not name %s", plan.Shape(), want)
		}
	}
	if !plan.Uses("notes_author") || plan.Uses("notes_kind") {
		t.Error("the plan does not say which indexes it uses")
	}
	if plan.Pages() <= 0 || plan.Rows != 20 || plan.ExecutionMs <= 0 {
		t.Errorf("the plan reads pages %v, rows %v, %v ms", plan.Pages(), plan.Rows, plan.ExecutionMs)
	}
}

func TestAPlanKeepsTheIDByWhichPostgresCountsItsStatement(t *testing.T) {
	t.Parallel()
	plan, err := onesource.ReadPlan([]byte(`[{"Plan": {"Node Type": "Result", "Shared I/O Read Time": 2.5}, "Query Identifier": -7725301553455751231, "Execution Time": 3.5}]`))
	if err != nil {
		t.Fatal(err)
	}
	if plan.QueryID != -7725301553455751231 || plan.ReadMs != 2.5 || plan.ExecutionMs != 3.5 {
		t.Errorf("the plan reads id %d, %v ms from disk, %v ms", plan.QueryID, plan.ReadMs, plan.ExecutionMs)
	}
}

func TestAFailedPlanSaysNothingOfItsText(t *testing.T) {
	t.Parallel()
	_, err := onesource.ReadPlan([]byte(`[{"Plan": a-planted-word}]`))
	if err == nil {
		t.Fatal("no error for a plan that is no JSON")
	}
	holdsNoWord(t, err.Error())
}

func TestTheLogHoldsBackEveryTextThatIsNoName(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	at := time.Date(2027, 1, 13, 17, 0, 0, 0, time.UTC)
	log := onesource.NewLog(&out, func() time.Time { return at })
	log.Say("list",
		onesource.Name("route", "GET /api/v1/issues/{key}/comments"),
		onesource.ID("item", "0197c5a4-1111-7abc-8def-0123456789ab"), onesource.ID("issue", "INFRA-12"), onesource.ID("project", "INFRA"),
		onesource.ID("held", planted), onesource.ID("path", "docs/"+planted+".md"), onesource.ID("mail", planted+"@example.com"),
		onesource.Count("rows", 12), onesource.Millis("median", 1500*time.Microsecond), onesource.At("from", at), onesource.Yes("largest", true))
	got := out.String()
	holdsNoWord(t, got)
	var line map[string]any
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatalf("the line %q is no JSON: %v", got, err)
	}
	for key, want := range map[string]any{
		"at": "2027-01-13T17:00:00Z", "what": "list", "route": "GET /api/v1/issues/{key}/comments", "item": "0197c5a4-1111-7abc-8def-0123456789ab",
		"issue": "INFRA-12", "project": "INFRA", "held": "(held back)", "path": "(held back)", "mail": "(held back)", "rows": 12.0, "median": 1.5, "from": "2027-01-13T17:00:00Z", "largest": true,
	} {
		if line[key] != want {
			t.Errorf("%s is %v; want %v", key, line[key], want)
		}
	}
}

func TestAnItemIsNamedByItsPlaceAndItsID(t *testing.T) {
	t.Parallel()
	const id = "0197c5a4-1111-7abc-8def-0123456789ab"
	for name, want := range map[string]string{
		"all": "all", "#3": "#3", "#3 " + id: "#3 " + id, "#12 INFRA-12": "#12 INFRA-12", "open issue #1 INFRA-12": "open issue #1 INFRA-12",
		"7 of 100 seen nowhere else": "7 of 100 seen nowhere else",
		"#3 " + planted:              "#3 (held back)", "#3 " + planted + "@example.com": "#3 (held back)",
		"#3 INFRA-12 " + planted: "(held back)", planted: "(held back)", "open issue " + planted: "(held back)", planted + " #3 INFRA-12": "(held back)", "": "(held back)",
	} {
		var out bytes.Buffer
		onesource.NewLog(&out, time.Now).Say("alone", onesource.Placed("item", name))
		var line struct{ Item string }
		if err := json.Unmarshal(out.Bytes(), &line); err != nil || line.Item != want {
			t.Errorf("%q is printed as %q, %v; want %q", name, line.Item, err, want)
		}
	}
}

type full struct{ lines int }

func (f *full) Write(p []byte) (int, error) {
	if f.lines--; f.lines < 0 {
		return 0, errors.New("a-planted-word")
	}
	return len(p), nil
}

func TestALogThatLostALineIsNoResult(t *testing.T) {
	t.Parallel()
	for lines, good := range map[int]bool{3: true, 2: false, 1: false, 0: false} {
		log := onesource.NewLog(&full{lines}, time.Now)
		log.Say("a line")
		log.Step("i10253-1", onesource.Ended, time.Second, 0)
		for _, was := range []error{nil, onesource.Unmet{Status: onesource.PartFailed}} {
			err := log.Whole(was)
			if good && !errors.Is(err, was) || !good && (err == nil || errors.As(err, new(onesource.Unmet)) || strings.Contains(err.Error(), "planted")) {
				t.Errorf("with room for %d of 3 lines a run that ended with %v ends with %v", lines, was, err)
			}
		}
	}
	lists := func(w io.Writer) error {
		return onesource.RunLists(t.Context(), flag.NewFlagSet("a", flag.ContinueOnError), (*flag.FlagSet).Parse, onesource.Also{}, listsThatEnded(t), w)
	}
	if err := lists(io.Discard); err != nil {
		t.Errorf("a half that has ended: %v", err)
	}
	if err := lists(&full{}); err == nil || !strings.HasPrefix(err.Error(), "writing the log") {
		t.Errorf("the same with a log that nobody can write to: %v", err)
	}
}

func listsThatEnded(t *testing.T) []string {
	t.Helper()
	dir, ended := t.TempDir(), time.Now()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	record, program := filepath.Join(dir, "record"), file("program", "a server")
	sum := sha256.Sum256([]byte("a server"))
	one := hex.EncodeToString(sum[:])[:40]
	builds := onesource.Builds{onesource.Original: one, onesource.BeforeThem: one, onesource.Fill: one}
	half := onesource.Record{&onesource.Half{Ended: &ended, Builds: builds, Wanted: []string{"-head fill"}}, &onesource.Half{Ended: &ended, Builds: builds, Head: onesource.Fill, Wanted: []string{"-head fill", "no part 3"}, Result: &onesource.Result{}}}
	if err := onesource.InFile(record).Write(t.Context(), half); err != nil {
		t.Fatal(err)
	}
	return []string{"-clone-file", file("clone", "postgres://127.0.0.1:1/nowhere"), "-environment-file", file("environment", "DISPATCH_AGENT_TOKEN=a\nDISPATCH_FILE_SEARCH=all"), "-dir", dir,
		"-head", "fill", "-skip-deletion", "-server", "original=" + program, "-server", "before=" + program, "-server", "fill=" + program, "-record", record}
}

func TestAStepLineHoldsItsFixedFieldsAlone(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	log := onesource.NewLog(&out, time.Now)
	log.Step("i10253-1", onesource.Started, 0, 0)
	log.Step("i10253-1", onesource.Ended, 90*time.Minute, 0)
	log.Step("i10253-12", onesource.Failed, 1500*time.Millisecond, 0)
	log.Step("i10253-2", onesource.Ended, time.Second, 3)
	const want = "loadtest-step/1 run=i10253-1 step=lists state=started\n" +
		"loadtest-step/1 run=i10253-1 step=lists state=ended\n" +
		"loadtest-step/1 run=i10253-12 step=lists state=failed\n" +
		"loadtest-step/1 run=i10253-2 step=lists state=ended\n"
	var steps, others strings.Builder
	for line := range strings.Lines(out.String()) {
		if strings.HasPrefix(line, "loadtest-step/1") {
			steps.WriteString(line)
		} else {
			others.WriteString(line)
		}
	}
	if steps.String() != want {
		t.Errorf("the lines are\n%swant\n%s", steps.String(), want)
	}
	for _, more := range []string{`"run":"i10253-1","state":"ended","exit":0,"seconds":5400}`, `"run":"i10253-12","state":"failed","exit":0,"seconds":2}`, `"run":"i10253-2","state":"ended","exit":3,"seconds":1}`} {
		if !strings.Contains(others.String(), more) {
			t.Errorf("no line beside them says %s:\n%s", more, others.String())
		}
	}
}

func holdsNoWord(t *testing.T, said string) {
	t.Helper()
	if strings.Contains(said, "planted") {
		t.Errorf("the output holds a row's word: %q", said)
	}
}

func connection(t *testing.T) *pgx.Conn {
	t.Helper()
	database := storetest.Open(t)
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func mustExec(t *testing.T, conn *pgx.Conn, statement string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), statement, args...); err != nil {
		t.Fatal(err)
	}
}
