package api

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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The two thread corpora exercise seven first pages on the issue with the largest counts and
// three first pages on the issue with the heaviest pages.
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

// RunThreadPages measures the first-page handlers on two large seeded issues and reports errors
// when their latency, shape or wire size exceeds its bound. --database-url must name an existing
// empty database, which the command migrates and seeds.
func RunThreadPages(ctx context.Context, out io.Writer, databaseURL string) (err error) {
	database, err := openEmptyCorpusDatabase(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer database.Pool.Close()

	const serverURL = "https://dispatch.example"
	origins := text.ServerOrigins(serverURL, nil, nil)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	for _, login := range []string{boundPerson, "bob"} {
		if err := people.Record(ctx, login); err != nil {
			return fmt.Errorf("seed person %q: %w", login, err)
		}
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: origins, Settle: 20 * time.Millisecond,
	})
	defer func() {
		if shutdownErr := documents.Shutdown(context.WithoutCancel(ctx)); shutdownErr != nil {
			err = errors.Join(err, fmt.Errorf("shutdown document service: %w", shutdownErr))
		}
	}()
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people}, ServerURL: serverURL,
		Docs: documents, Events: broker,
	})
	if err != nil {
		return fmt.Errorf("create the thread measurement's API dependencies: %w", err)
	}
	mux := http.NewServeMux()
	lifetime, stop := context.WithCancel(ctx)
	background := Register(mux, lifetime, deps)
	defer func() {
		stop()
		background.Wait()
	}()

	shape, err := seedBound(ctx, out, mux, database, origins)
	if err != nil {
		return err
	}
	if err := logBoundSettings(ctx, out, database); err != nil {
		return err
	}
	return measureBoundPages(ctx, out, shape)
}

func measureBoundPages(ctx context.Context, out io.Writer, shape *boundShape) (err error) {
	var violations []error
	defer func() {
		if len(violations) != 0 {
			err = errors.Join(append(violations, err)...)
		}
	}()
	milliseconds := func(took time.Duration) float64 { return float64(took.Microseconds()) / 1000 }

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
			if _, err := boundRead(ctx, shape, shape.large, view.route, target); err != nil {
				return err
			}
		}
		var taken [boundRuns]time.Duration
		var last boundReading
		for i := range taken {
			last, err = boundRead(ctx, shape, shape.large, view.route, target)
			if err != nil {
				return err
			}
			taken[i] = last.took
		}
		slices.Sort(taken[:])
		// Nearest-rank percentiles select the ceil(q*n)-th sorted reading.
		p50, p90 := taken[(50*boundRuns+99)/100-1], taken[(90*boundRuns+99)/100-1]
		page, err := readBoundPage(target, last.body)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "%s %s: p50 %.1f ms, p90 %.1f ms, max %.1f ms over %d reads; the first page is %d bytes, its %d rows %d bytes\n",
			view.view, view.route, milliseconds(p50), milliseconds(p90), milliseconds(taken[len(taken)-1]),
			boundRuns, len(last.body), len(page.rows), page.rowBytes()); err != nil {
			return err
		}
		if p90 > boundPageBound {
			violations = append(violations, fmt.Errorf("%s: the 90th percentile of %d reads is %.1f ms, want at most %.0f ms", target, boundRuns, milliseconds(p90), milliseconds(boundPageBound)))
		}
		if err := page.requireOnly(target); err != nil {
			violations = append(violations, err)
		}
		ids, err := page.threadIDs(view.route)
		if err != nil {
			return err
		}
		if !slices.Equal(ids, view.threads[:boundPageRows]) {
			violations = append(violations, fmt.Errorf("%s: the first page holds %d threads %v, want the %d newest of the seed's %d: %v",
				target, len(ids), ids, boundPageRows, len(view.threads), view.threads[:boundPageRows]))
		}
		if want := len(view.threads) - boundPageRows; string(page.remaining) != strconv.Itoa(want) {
			violations = append(violations, fmt.Errorf("%s: remaining = %s, want %d", target, page.remaining, want))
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
		read, err := boundRead(ctx, shape, shape.second, second.route, target)
		if err != nil {
			return err
		}
		page, err := readBoundPage(target, read.body)
		if err != nil {
			return err
		}
		total += len(read.body)
		rowBytes := page.rowBytes()
		if _, err := fmt.Fprintf(out, "%s %s: the first page is %d bytes, its %d rows %d bytes\n", shape.second, second.route, len(read.body), len(page.rows), rowBytes); err != nil {
			return err
		}
		if err := page.requireOnly(target); err != nil {
			violations = append(violations, err)
		}
		if len(page.rows) != second.threads || rowBytes < second.rows || rowBytes > second.rows+second.rows/boundSecondOver {
			violations = append(violations, fmt.Errorf("%s: %d rows in %d bytes, want %d rows in %d bytes and at most 1 %% more", target, len(page.rows), rowBytes, second.threads, second.rows))
		}
	}
	if _, err := fmt.Fprintf(out, "%s: All's three first pages are %d bytes together\n", shape.second, total); err != nil {
		return err
	}
	if total > boundSecondTotal {
		violations = append(violations, fmt.Errorf("%s: All's three first pages are %d bytes together, want at most %d", shape.second, total, boundSecondTotal))
	}
	return nil
}

// logBoundSettings prints the durability settings and shared_buffers for each measurement.
// See docs/site/src/content/docs/dispatch/server/large-test-database.md, "A large test database".
func logBoundSettings(ctx context.Context, out io.Writer, database *store.Store) error {
	var settings []string
	for _, name := range []string{"fsync", "synchronous_commit", "full_page_writes", "shared_buffers"} {
		var value string
		if err := database.Pool.QueryRow(ctx, "show "+name).Scan(&value); err != nil {
			return fmt.Errorf("show %s: %w", name, err)
		}
		settings = append(settings, name+"="+value)
	}
	_, err := fmt.Fprintf(out, "measurement server: %s\n", strings.Join(settings, " "))
	return err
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
func boundRead(ctx context.Context, shape *boundShape, issue, route, target string) (boundReading, error) {
	if route == "comments" {
		if _, err := shape.database.Pool.Exec(ctx, `select comment_watermark_bump($1, null)`, issue); err != nil {
			return boundReading{}, fmt.Errorf("move the comment watermark of %s: %w", issue, err)
		}
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set(identity.UserHeader, boundPerson)
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	started := time.Now()
	shape.handler.ServeHTTP(response, request)
	took := time.Since(started)
	if response.Code != http.StatusOK {
		return boundReading{}, fmt.Errorf("GET %s: status=%d body=%.240s", target, response.Code, response.Body.String())
	}
	return boundReading{took: took, body: response.Body.Bytes()}, nil
}

// boundPage is one first page as it went on the wire: the whole answer, each row's own bytes, and
// its two members.
type boundPage struct {
	body              []byte
	members           int
	rows              []json.RawMessage
	before, remaining json.RawMessage
}

func readBoundPage(target string, body []byte) (boundPage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return boundPage{}, fmt.Errorf("GET %s: %w: %.240s", target, err, body)
	}
	page := boundPage{body: body, members: len(members), before: members["before"], remaining: members["remaining"]}
	if err := json.Unmarshal(members["threads"], &page.rows); err != nil {
		return boundPage{}, fmt.Errorf("GET %s: threads: %w: %.240s", target, err, body)
	}
	return page, nil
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
func (p boundPage) requireOnly(target string) error {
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
		return fmt.Errorf("%s: the answer is %d bytes in %d members, and its %d rows with before and remaining are %d: want the rows and those two members and no more",
			target, len(p.body), p.members, len(p.rows), rebuilt.Len())
	}
	return nil
}

// threadIDs are the page's threads in order, each by its root's or its ask's id.
func (p boundPage) threadIDs(route string) ([]string, error) {
	ids := make([]string, 0, len(p.rows))
	for _, raw := range p.rows {
		var row map[string]any
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, fmt.Errorf("a %s row: %w", route, err)
		}
		ids = append(ids, pageThreadID(route, row))
	}
	return ids, nil
}

func pageThreadID(route string, row map[string]any) string {
	switch route {
	case "comments":
		row, _ = row["comment"].(map[string]any)
	case "messages":
		row, _ = row["message"].(map[string]any)
	}
	id, _ := row["id"].(string)
	return id
}
