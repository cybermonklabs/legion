package api

// legion: tool - times the seven first thread pages of the issue holding production's largest counts and the three heaviest first pages of another, for a person who changes the thread reads and must know they stay inside R7's 200 ms and 630,000 bytes; run with DISPATCH_BENCH_DATABASE_URL=<an empty database this may migrate and seed> go test -count=1 -v -run '^$' -bench '^BenchmarkThreadPagesHoldTheirBoundOnTheLargestIssues$' -benchtime 1x ./internal/dispatch/api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// R7's measurement: the seven first pages Threads reads, on the issue that holds production's
// largest counts together, and All's three on the issue that holds production's heaviest first
// pages. The seed is api/thread_pages_bound_seed_test.go's.
const (
	boundWarmups     = 5
	boundRuns        = 30
	boundPageRows    = 20
	boundPageBound   = 200 * time.Millisecond
	boundSecondTotal = 630_000
	// boundSecondOver is the share above its weight a fitted row set may weigh: 1 %.
	boundSecondOver = 100
)

// boundView is one read of R7: the view it serves, the route, the filters past order=activity,
// and every thread the filters hold, newest first.
type boundView struct {
	view, route, filters string
	threads              []string
}

// BenchmarkThreadPagesHoldTheirBoundOnTheLargestIssues is c-bound. It times each of R7's seven
// first pages through the handler, 5 warm-up reads and then 30, holds the nearest-rank 90th
// percentile to 200 ms, and holds each page to 20 threads and to the bytes of those rows and its
// own two members. It then reads All's three first pages of the second issue and holds their sum
// to 630,000 bytes.
//
// It is a tool and not a test: it runs only on a database DISPATCH_BENCH_DATABASE_URL names, which
// it migrates and seeds itself, CI leaves that variable unset, and no go test of the package
// passes -bench, so CI never runs it. Run it once, with -benchtime 1x: each run of its body is the
// whole measurement. It opens no benchtime.Runner, which binds the subjects of a cmd/dispatch-seed
// database this one does not hold.
func BenchmarkThreadPagesHoldTheirBoundOnTheLargestIssues(b *testing.B) {
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	if databaseURL == "" {
		b.Skip(benchtime.DatabaseURLEnv + " must name a database of this measurement's own, which it migrates and seeds; CI leaves it unset")
	}
	database := openBoundDatabase(b, databaseURL)
	handler, _, _ := newTestServer(b, testServerOptions{store: database})
	shape := seedBound(b, handler, database)
	logBoundSettings(b, database)

	views := []boundView{
		{"All", "comments", "&person=in", shape.personComments},
		{"All", "messages", "&person=in", shape.personMessages},
		{"All", "asks", "&thread=1", append(slices.Clone(shape.agentAsks), shape.personAsks...)},
		{"Mine", "comments", "&person=in&author=" + boundPerson, shape.personComments},
		{"Mine", "messages", "&person=in&author=" + boundPerson, shape.personMessages},
		{"Mine", "asks", "&thread=1&author=" + boundPerson, shape.personAsks},
		{"Agents", "messages", "&person=none", shape.agentMessages},
	}
	for _, view := range views {
		target := boundTarget(shape.large, view.route, view.filters)
		for range boundWarmups {
			boundRead(b, shape, shape.large, view.route, view.filters)
		}
		taken := make([]time.Duration, 0, boundRuns)
		var last boundReading
		for range boundRuns {
			last = boundRead(b, shape, shape.large, view.route, view.filters)
			taken = append(taken, last.took)
		}
		slices.Sort(taken)
		p90 := nearestRank(taken, 0.9)
		page := readBoundPage(b, target, last.body)
		b.Logf("%s %s: p50 %.1f ms, p90 %.1f ms, max %.1f ms over %d reads; the first page is %d bytes, its %d rows %d bytes",
			view.view, view.route, msOf(nearestRank(taken, 0.5)), msOf(p90), msOf(taken[len(taken)-1]),
			boundRuns, len(last.body), len(page.rows), page.rowBytes())
		if p90 > boundPageBound {
			b.Errorf("%s: the 90th percentile of %d reads is %.1f ms, want at most %.0f ms", target, boundRuns, msOf(p90), msOf(boundPageBound))
		}
		page.requireOnly(b, target)
		if ids := page.threadIDs(b, view.route); !slices.Equal(ids, view.threads[:boundPageRows]) {
			b.Errorf("%s: the first page holds %d threads %v, want the %d newest of the seed's %d: %v",
				target, len(ids), ids, boundPageRows, len(view.threads), view.threads[:boundPageRows])
		}
		if want := len(view.threads) - boundPageRows; string(page.remaining) != strconv.Itoa(want) {
			b.Errorf("%s: remaining = %s, want %d", target, page.remaining, want)
		}
	}

	// The second issue: All's three first pages, which R7 bounds together.
	total := 0
	for _, second := range []struct {
		route, filters string
		threads, rows  int
	}{
		{"comments", "&person=in", boundSecondComments, boundSecondCommentBytes},
		{"messages", "&person=in", 0, 0},
		{"asks", "&thread=1", boundSecondAsks, boundSecondAskBytes},
	} {
		target := boundTarget(shape.second, second.route, second.filters)
		read := boundRead(b, shape, shape.second, second.route, second.filters)
		page := readBoundPage(b, target, read.body)
		total += len(read.body)
		b.Logf("%s %s: the first page is %d bytes, its %d rows %d bytes", shape.second, second.route, len(read.body), len(page.rows), page.rowBytes())
		page.requireOnly(b, target)
		if len(page.rows) != second.threads || page.rowBytes() < second.rows || page.rowBytes() > second.rows+second.rows/boundSecondOver {
			b.Errorf("%s: %d rows in %d bytes, want %d rows in %d bytes and at most 1 %% more", target, len(page.rows), page.rowBytes(), second.threads, second.rows)
		}
	}
	b.Logf("%s: All's three first pages are %d bytes together", shape.second, total)
	if total > boundSecondTotal {
		b.Errorf("%s: All's three first pages are %d bytes together, want at most %d", shape.second, total, boundSecondTotal)
	}
}

// openBoundDatabase opens and migrates the database the measurement seeds. One that already holds
// any project is refused: the seed writes fixed keys, so a second run would fail halfway, and its
// counts hold the whole database to the seed, so any other row would fail them or skew a plan.
func openBoundDatabase(t testing.TB, databaseURL string) *store.Store {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the measurement database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the measurement database: %v", err)
	}
	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from projects)`).Scan(&held); err != nil {
		t.Fatalf("read the measurement database's projects: %v", err)
	}
	if held {
		t.Fatalf("the database %s names already holds a project: the test seeds the database it names and needs an empty one. "+
			"Create one with createdb, point %s at it and drop it after, as c-bound's run does", benchtime.DatabaseURLEnv, benchtime.DatabaseURLEnv)
	}
	return database
}

// logBoundSettings prints the server settings every reading is taken beside, as cmd/dispatch's
// README asks of a measurement ("A large test database").
func logBoundSettings(t testing.TB, database *store.Store) {
	t.Helper()
	settings := []string{}
	for _, name := range []string{"fsync", "synchronous_commit", "full_page_writes", "shared_buffers"} {
		var value string
		if err := database.Pool.QueryRow(context.Background(), "show "+name).Scan(&value); err != nil {
			t.Fatalf("show %s: %v", name, err)
		}
		settings = append(settings, name+"="+value)
	}
	t.Logf("measurement server: %s", strings.Join(settings, " "))
}

// boundTarget is a first page of one of the issue's thread routes, under the filters given.
func boundTarget(issue, route, filters string) string {
	return "/api/v1/issues/" + issue + "/" + route + "?order=activity" + filters
}

// boundReading is one read's time at the handler and the bytes it answered.
type boundReading struct {
	took time.Duration
	body []byte
}

// boundRead reads a first page as the person with display trees, timing the handler alone. A
// comment page first moves the issue's comment watermark, as any comment write moves it, so the
// page is built rather than handed back from the answer the server kept (list_answers.go): a
// kept answer would time a copy, not the read R7 bounds.
func boundRead(t testing.TB, shape *boundShape, issue, route, filters string) boundReading {
	t.Helper()
	target := boundTarget(issue, route, filters)
	if route == "comments" {
		if _, err := shape.database.Pool.Exec(context.Background(), `select comment_watermark_bump($1, null)`, issue); err != nil {
			t.Fatalf("move the comment watermark of %s: %v", issue, err)
		}
	}
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", boundPerson)
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	started := time.Now()
	shape.handler.ServeHTTP(response, request)
	took := time.Since(started)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.240s", target, response.Code, response.Body.String())
	}
	return boundReading{took: took, body: response.Body.Bytes()}
}

// boundPage is one first page as it went on the wire: the whole answer, each row's own bytes, and
// its two members.
type boundPage struct {
	body              []byte
	members           int
	rows              []json.RawMessage
	before, remaining json.RawMessage
}

func readBoundPage(t testing.TB, target string, body []byte) boundPage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		t.Fatalf("GET %s: %v: %.240s", target, err, body)
	}
	page := boundPage{body: body, members: len(members), before: members["before"], remaining: members["remaining"]}
	if err := json.Unmarshal(members["threads"], &page.rows); err != nil {
		t.Fatalf("GET %s: threads: %v: %.240s", target, err, body)
	}
	return page
}

func (p boundPage) rowBytes() int {
	sum := 0
	for _, row := range p.rows {
		sum += len(row)
	}
	return sum
}

// requireOnly holds the answer to its rows and its own two members: rebuilt from them as the
// encoder writes the page, it must be the answer byte for byte, so anything more is bytes the
// reader receives that are not its page.
func (p boundPage) requireOnly(t testing.TB, target string) {
	t.Helper()
	var rebuilt bytes.Buffer
	rebuilt.WriteString(`{"threads":[`)
	for i, row := range p.rows {
		if i > 0 {
			rebuilt.WriteByte(',')
		}
		rebuilt.Write(row)
	}
	rebuilt.WriteString(`],"before":`)
	rebuilt.Write(p.before)
	rebuilt.WriteString(`,"remaining":`)
	rebuilt.Write(p.remaining)
	rebuilt.WriteString("}\n")
	if p.members != 3 || !bytes.Equal(rebuilt.Bytes(), p.body) {
		t.Errorf("%s: the answer is %d bytes in %d members, and its %d rows with before and remaining are %d: want the rows and those two members and no more",
			target, len(p.body), p.members, len(p.rows), rebuilt.Len())
	}
}

// threadIDs are the page's threads in order, each by its root's or its ask's id.
func (p boundPage) threadIDs(t testing.TB, route string) []string {
	t.Helper()
	ids := make([]string, 0, len(p.rows))
	for _, raw := range p.rows {
		var row map[string]any
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatalf("a %s row: %v", route, err)
		}
		ids = append(ids, pageThreadID(route, row))
	}
	return ids
}
