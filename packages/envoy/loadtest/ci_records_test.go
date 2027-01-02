package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestCIRecordsReadsTheOldestHeadTheWatchHasNotTaken: the reading at each edge is of the oldest head whose
// expiry is below the one its newest CI record gives, and not of the largest expiry: a head that the
// settler moved past its own, newer record hides no late head. A head that the watch took is on time to
// the microsecond, one whose expiry had passed is the CI reconcile's, and one whose record was stored
// before the reader started is not counted. Once the watch takes the late head's newest of three
// versions, the two that it replaced are the ones that no watch will take.
func TestCIRecordsReadsTheOldestHeadTheWatchHasNotTaken(t *testing.T) {
	t.Parallel()
	c := openBackgroundCopy(t)
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	kv, err := c.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	const late, taken, settled, expired, untouched, early = 0, 1, 2, 3, 4, 5
	heads := make([]prHead, 6)
	for i := range heads {
		heads[i] = prHead{Repo: "Acme/app", Number: 60 + i, SHA: strings.Repeat(strconv.Itoa(i), 40), State: "open"}
		c.exec(t, `insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, 'open')`, heads[i].Repo, heads[i].Number, heads[i].SHA)
	}
	put := func(head int) time.Time {
		t.Helper()
		key := cistore.Key("Acme", "app", strconv.Itoa(heads[head].Number), heads[head].SHA)
		if _, err := kv.Put(key, []byte("{}")); err != nil {
			t.Fatal(err)
		}
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		return entry.Created()
	}
	put(early)
	stores, maxAge, err := watchCIRecordStores(ctx, c.js)
	if err != nil {
		t.Fatal(err)
	}
	if maxAge <= 0 {
		t.Fatalf("the bucket's age limit reads as %s, want the fixture's own", maxAge)
	}
	reader, err := newCIRecordsReader(isolatedTestDatabaseURL(t, ctx, c.database), heads, stores, maxAge)
	if err != nil {
		t.Fatal(err)
	}
	seen := func(versions int64) {
		t.Helper()
		testwait.Eventually(t, fmt.Sprintf("the reader to see %d versions", versions), func() bool {
			stores.mu.Lock()
			defer stores.mu.Unlock()
			return stores.versions == versions
		})
	}
	read := func(versions int64) *ciRecordsEdge {
		t.Helper()
		seen(versions)
		edge, err := reader.read(ctx)
		if edge.Unread != "" {
			t.Fatalf("the edge is unread (%s): %v", edge.Unread, err)
		}
		return edge
	}
	expires := func(head int, at time.Time) {
		t.Helper()
		c.exec(t, `update pull_request_heads set ci_record_expires_at = $1 where number = $2`, at, heads[head].Number)
	}

	stored := map[int]time.Time{}
	for _, head := range []int{late, untouched, taken, expired, settled} {
		stored[head] = put(head)
	}
	expires(late, stored[late].Add(maxAge-time.Hour))
	expires(taken, stored[taken].Add(maxAge))
	expires(expired, stored[expired].Add(-time.Minute))
	expires(settled, stored[settled].Add(maxAge+time.Hour))
	start := read(5)
	if start.Heads != 5 || start.Behind != 2 || start.Expired != 1 || len(start.Late) != 2 {
		t.Fatalf("the start edge is %+v, want 5 heads, the late and the untouched one behind and 1 expired", start)
	}
	if !start.Late[0].StoredAt.Equal(stored[late]) || !start.Late[1].StoredAt.Equal(stored[untouched]) {
		t.Errorf("the late heads are %+v, want the one stored at %s and then the one at %s", start.Late, stored[late], stored[untouched])
	}
	if got, most := start.Late[0].LateS, time.Since(stored[late]).Seconds(); got <= 0 || got > most || got < start.Late[1].LateS {
		t.Errorf("the oldest head is %g s late, want above 0, at most the %g s since its store and no less than the next one's %g s", got, most, start.Late[1].LateS)
	}

	put(late)
	seen(6)
	expires(late, put(late).Add(maxAge))
	end := read(7)
	if end.Behind != 1 || len(end.Late) != 1 || !end.Late[0].StoredAt.Equal(stored[untouched]) {
		t.Errorf("the end edge is %+v, want the untouched head alone behind", end)
	}
	start.Watch, end.Watch = &ciRecordWatchWork{Statements: 1, Calls: 40}, &ciRecordWatchWork{Statements: 1, Calls: 41}
	if n, why := (&ciRecordsRecord{Start: start, End: end}).replaced(); n != 2 || why != "" {
		t.Errorf("%d versions were replaced (%q), want the late head's first two", n, why)
	}
}

// TestTheReportSaysHowLateTheCIRecordWatchWas: REPORT.md gives each edge's heads behind and how late each
// is, the watch's busy share with the step's round trip for each call, and the versions replaced. It
// says why a value is missing and prints no 0 for it, and a step that sent no webhook has no section.
func TestTheReportSaysHowLateTheCIRecordWatchWas(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	edge := func(at time.Time, versions int64, watch *ciRecordWatchWork, lateS ...float64) *ciRecordsEdge {
		e := &ciRecordsEdge{At: at, Versions: versions, Heads: 900, Behind: len(lateS), Expired: 3, Late: []ciRecordLate{}, Watch: watch}
		for _, s := range lateS {
			e.Late = append(e.Late, ciRecordLate{StoredAt: at.Add(-time.Duration(s) * time.Second), LateS: s})
		}
		return e
	}
	whole := ciRecordsRecord{StartedAt: at.Add(-time.Hour), Start: edge(at, 1000, &ciRecordWatchWork{Statements: 1, Calls: 500, ExecMS: 1000}, 4),
		End: edge(at.Add(time.Hour), 9000, &ciRecordWatchWork{Statements: 1, Calls: 4500, ExecMS: 1801000}, 612, 40, 3)}
	gone, unread := whole, whole
	gone.End = edge(at.Add(time.Hour), 9000, &ciRecordWatchWork{})
	unread.End = &ciRecordsEdge{At: at.Add(time.Hour), Unread: "the database took no connection"}
	const busy, about = "The watch was busy for ", "versions stored in the window, about "
	for name, tc := range map[string]struct {
		record    any
		roundTrip bool
		sent      bool
		want, not []string
	}{
		"a whole record": {record: whole, roundTrip: true, want: []string{ciRecordsBound,
			"| start | 2026-12-01T12:00:00Z | 1000 | 900 | 1 | 4 s | 3 |", "| end | 2026-12-01T13:00:00Z | 9000 | 900 | 3 | 612 s | 3 |",
			"late at the window's end: 612, 40, 3.", busy + "55.6 % of the window: its statement ran 4000 times and took 1800.0 s of 3600 s. It holds a round trip of 50.000 ms",
			"Of 8000 " + about + "3998 were replaced before the watch took them."}},
		"no round trip":                   {record: whole, want: []string{busy + "50.0 %", "this step did not time a round trip"}},
		"no statement of the watch":       {record: gone, want: []string{"busy share of the window is not known: pg_stat_statements holds no statement of the watch"}, not: []string{busy, about}},
		"an edge that could not be read":  {record: unread, want: []string{"| end | 2026-12-01T13:00:00Z: not read, the database took no connection |"}, not: []string{busy, about}},
		"a file that is no record":        {record: "[", want: []string{"Not read: ", ciRecordsFile}, not: []string{"| edge"}},
		"webhooks and no record":          {sent: true, want: []string{"Skipped: the step holds no " + ciRecordsFile}},
		"neither a webhook nor a reading": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			step := t.TempDir()
			switch rec := tc.record.(type) {
			case ciRecordsRecord:
				writeStepJSON(t, filepath.Join(step, ciRecordsFile), rec)
			case string:
				if err := os.WriteFile(filepath.Join(step, ciRecordsFile), []byte(rec), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.roundTrip {
				writeStepJSON(t, filepath.Join(step, roundTripBeforeFile), roundTrip{Times: 20, MedianMS: 50})
			}
			bg := reportBackground{CIRecords: readStepCIRecords(step)}
			if tc.sent {
				bg.Webhooks = &webhooksSummary{}
			}
			var b strings.Builder
			renderCIRecordsMarkdown(&b, bg)
			got := b.String()
			if len(tc.want) == 0 && got != "" {
				t.Errorf("the report holds a section, want none:\n%s", got)
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("the section lacks %q:\n%s", want, got)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(got, not) {
					t.Errorf("the section holds %q, want no value for what was not read:\n%s", not, got)
				}
			}
		})
	}
}
