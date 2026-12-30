//go:build testhooks

package experiments_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

type experimentStoreProxy struct {
	server *httptest.Server
	target string

	mu             sync.Mutex
	holds          []*experimentHold
	refuse         func(statement string, params url.Values) bool
	afterHours     func(context.Context, url.Values) error
	changeMidpoint func(context.Context, []byte) []byte
	sent           []experimentSent
	linger         time.Duration
	pageInFlight   int
	mostPageReads  int
}

type experimentSent struct {
	statement string
	params    url.Values
	status    int
	exception string
	queryID   string
	summary   string
	detail    string
}

type experimentHold struct {
	kind     string
	want     int
	match    func(string) bool
	pages    map[string]bool
	change   func(context.Context) error
	err      error
	released chan struct{}
}

func newExperimentStoreProxy(t *testing.T, target string) *experimentStoreProxy {
	t.Helper()
	proxy := &experimentStoreProxy{target: strings.TrimRight(target, "/")}
	proxy.server = httptest.NewServer(http.HandlerFunc(proxy.serve))
	t.Cleanup(proxy.server.Close)
	return proxy
}

func (p *experimentStoreProxy) holdHours(want int, change func(context.Context) error) *experimentHold {
	return p.holdPages("hours", want, nil, change)
}

func (p *experimentStoreProxy) holdPages(kind string, want int, match func(string) bool, change func(context.Context) error) *experimentHold {
	hold := &experimentHold{kind: kind, want: want, match: match, pages: map[string]bool{}, change: change, released: make(chan struct{})}
	p.mu.Lock()
	if match == nil {
		p.holds = nil
	}
	p.holds = append(p.holds, hold)
	p.mu.Unlock()
	return hold
}

func (p *experimentStoreProxy) refuseWhere(refuse func(statement string, params url.Values) bool) {
	p.mu.Lock()
	p.refuse = refuse
	p.mu.Unlock()
}

func (p *experimentStoreProxy) afterSuccessfulHours(change func(context.Context, url.Values) error) {
	p.mu.Lock()
	p.afterHours = change
	p.mu.Unlock()
}

func (p *experimentStoreProxy) rewriteMidpoint(change func(context.Context, []byte) []byte) {
	p.mu.Lock()
	p.changeMidpoint = change
	p.mu.Unlock()
}

func (p *experimentStoreProxy) lingerHours(linger time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.linger, p.mostPageReads = linger, 0
}

func (p *experimentStoreProxy) mostPageReadsAtOnce() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mostPageReads
}

func (p *experimentStoreProxy) statements() []experimentSent {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

func (p *experimentStoreProxy) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	statement, params := string(body), r.URL.Query()
	p.mu.Lock()
	index := len(p.sent)
	p.sent = append(p.sent, experimentSent{statement: statement, params: params})
	refused := p.refuse != nil && p.refuse(statement, params)
	afterHours := p.afterHours
	changeMidpoint := p.changeMidpoint
	p.mu.Unlock()
	record := func(status int, detail string) {
		p.mu.Lock()
		p.sent[index].status = status
		p.sent[index].exception = w.Header().Get("X-ClickHouse-Exception-Code")
		p.sent[index].queryID = w.Header().Get("X-ClickHouse-Query-Id")
		p.sent[index].summary = w.Header().Get("X-ClickHouse-Summary")
		p.sent[index].detail = detail
		p.mu.Unlock()
	}
	if refused {
		w.Header().Set("X-ClickHouse-Exception-Code", "307")
		boundary := params.Get("param_first_id")
		if boundary == "" {
			boundary = "private-fixture-boundary"
		}
		detail := "Code: 307. DB::Exception: Limit for rows or bytes to read exceeded, max bytes: 190.73 MiB, " +
			"current bytes: 191.92 MiB. (TOO_MANY_BYTES) First session in the store scan: " + boundary
		record(http.StatusInternalServerError, detail)
		http.Error(w, detail, http.StatusInternalServerError)
		return
	}
	kind := experimentStatementKind(experimentSent{statement: statement, params: params})
	p.mu.Lock()
	linger := p.linger
	if kind == "ties" || kind == "hours" || kind == "midpoint" {
		p.pageInFlight++
		p.mostPageReads = max(p.mostPageReads, p.pageInFlight)
		defer func() {
			p.mu.Lock()
			p.pageInFlight--
			p.mu.Unlock()
		}()
	}
	p.mu.Unlock()
	if kind == "hours" || kind == "ties" {
		page, named := params["param_first_id"]
		if !named {
			http.Error(w, "a session page statement naming no first_id parameter", http.StatusBadGateway)
			return
		}
		p.awaitHold(r.Context(), kind, page[0])
		if kind == "hours" && linger > 0 {
			select {
			case <-time.After(linger):
			case <-r.Context().Done():
			}
		}
	}
	forward, err := http.NewRequestWithContext(r.Context(), r.Method, p.target+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	forward.Header = r.Header.Clone()
	isMidpoint := experimentMidpointStatement(statement)
	if isMidpoint {
		forward.Header.Del("Accept-Encoding")
	}
	answer, err := http.DefaultClient.Do(forward)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer answer.Body.Close()
	for name, values := range answer.Header {
		w.Header()[name] = values
	}
	if isMidpoint {
		midpoint, err := io.ReadAll(answer.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if changeMidpoint != nil && answer.StatusCode == http.StatusOK {
			midpoint = changeMidpoint(r.Context(), midpoint)
			w.Header().Del("Content-Length")
		}
		record(answer.StatusCode, string(midpoint))
		w.WriteHeader(answer.StatusCode)
		_, _ = w.Write(midpoint)
		return
	}
	if afterHours != nil && answer.StatusCode == http.StatusOK && experimentHoursStatement(statement) {
		reply, err := io.ReadAll(answer.Body)
		if err == nil {
			err = afterHours(r.Context(), params)
		}
		if err != nil {
			record(http.StatusBadGateway, err.Error())
			w.Header().Del("Content-Length")
			w.Header().Del("Content-Encoding")
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		record(http.StatusOK, "")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(reply)
		return
	}
	record(answer.StatusCode, "")
	w.WriteHeader(answer.StatusCode)
	_, _ = io.Copy(w, answer.Body)
}

func (p *experimentStoreProxy) awaitHold(ctx context.Context, kind, page string) {
	p.mu.Lock()
	index := slices.IndexFunc(p.holds, func(hold *experimentHold) bool {
		return hold.kind == kind && (hold.match == nil || hold.match(page)) && (len(hold.pages) < hold.want || hold.pages[page])
	})
	if index < 0 {
		p.mu.Unlock()
		return
	}
	hold := p.holds[index]
	first := !hold.pages[page]
	hold.pages[page] = true
	last := first && len(hold.pages) == hold.want
	p.mu.Unlock()
	if last {
		hold.err = hold.change(ctx)
		close(hold.released)
	}
	select {
	case <-hold.released:
	case <-ctx.Done():
	case <-time.After(time.Minute):
	}
}

func (hold *experimentHold) requireMade(t *testing.T, what string) {
	t.Helper()
	select {
	case <-hold.released:
	default:
		t.Fatalf("%s: UNKNOWN: %d of the %d held pages reached their %s read, so the change was never made between pages", what, len(hold.pages), hold.want, hold.kind)
	}
	if hold.err != nil {
		t.Fatalf("%s: the change between pages failed: %v", what, hold.err)
	}
}

//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAnExperimentReadSelectsItsKeysAgainBeforeEachPage(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	ExperimentTestServer.SeedMember(t, rig.database, rig.deps, experimentLimited, "restricted", "SBX")
	label := "experiment:pages"
	bulk := experimentIssue(t, rig.handler, "SBX", label)
	late := experimentIssue(t, rig.handler, "SBX", label)
	held := api.ExperimentPagesAtOnceForTest
	const bulkWork, bulkUSD, lateWork, lateUSD = 10, 0.25, 7000, 5.0
	lateTools := api.ExperimentToolReadForTest{Class: "bash", MS: "300", Starts: 2}
	fill := experimenttest.Fill{
		Count: held*telemetry.ExperimentPageRank + 1, Digits: 6, Prefix: "s",
		Tie: experimentTie(bulk, "h1", "", "implementer"),
		Hour: experimentHour("h1", "", 1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: bulkWork}}, usd: new(bulkUSD), calls: 1,
		}),
	}
	experimenttest.WriteSessions(t, rig.events, fill)
	experimenttest.WriteTies(t, rig.events, experimentTie(late, "h1", "t-late", "reviewer"))
	experimenttest.WriteHours(t, rig.events, experimentHour("h1", "t-late", 2, experimentHourShape{
		states: []experimenttest.StateTime{{State: "model", MS: lateWork}},
		tools:  []experimenttest.ToolTime{{Class: lateTools.Class, MS: 300, Starts: lateTools.Starts}}, usd: new(lateUSD), calls: 1,
	}))
	segment := experimentSegment("pages", "c-throughput", 4002, "example/pages")
	experimenttest.WriteLaunch(t, rig.events, "SBX", "pages", segment.RunKey)
	experimenttest.WriteMergeCoverage(t, rig.events, experimentCovered(segment, "v-pages"))
	experimenttest.WriteMergeRows(t, rig.events,
		experimentProofMerge(segment, "v-pages", "pages-proof", 1, experimentDay.Add(10*time.Hour), 1, 0))

	bounds := []string{"", "s012000", "s024000", "s036000", "s048000"}
	type carried struct {
		sessions, hours, calls int64
		reviewers, work        int64
		usd                    string
		reviewerTools          []api.ExperimentToolReadForTest
	}
	carriedBy := func(answer api.ExperimentActivityReadForTest) carried {
		got := carried{sessions: experimentN(answer.Total.Sessions), hours: experimentN(answer.Total.Hours), calls: experimentN(answer.Cost.ModelCalls),
			usd: usdText(answer.Cost.USD), reviewerTools: []api.ExperimentToolReadForTest{}}
		got.work = experimentN(answer.Total.Parts.Work)
		for _, role := range answer.Roles {
			if role.Role == "reviewer" {
				got.reviewers, got.reviewerTools = experimentN(role.Sessions), role.Tools
			}
		}
		return got
	}
	every := carried{sessions: 48002, hours: 48002, calls: 48002, reviewers: 1,
		work: 487010, usd: "12005.25", reviewerTools: []api.ExperimentToolReadForTest{lateTools}}
	same := func(got, want carried) bool {
		return got.sessions == want.sessions && got.reviewers == want.reviewers && got.hours == want.hours && got.calls == want.calls &&
			got.work == want.work && got.usd == want.usd && slices.Equal(got.reviewerTools, want.reviewerTools)
	}

	control := func(t *testing.T) {
		t.Helper()
		before := len(rig.proxy.statements())
		answer, body := experimentRead(t, rig.handler, experimentLimited, "SBX", label, experimentDayWindow())
		requireConfigured(t, "authorized control", answer.Telemetry)
		checkExperimentPageIDs(t, answer.Pages, bounds)
		if !bytes.Contains(body, []byte("s048000")) || !bytes.Contains(body, []byte("t-late")) {
			t.Fatal("authorized control: the raw item lacks one of the late session IDs")
		}
		if got := carriedBy(answer); !same(got, every) {
			t.Errorf("authorized control carries %+v, want %+v", got, every)
		}
		if experimentN(answer.Delivered.Proofs) != 1 || experimentN(answer.PerProof.Proofs) != 1 ||
			experimentN(answer.PerProof.WorkMS) != 487010 || usdText(answer.PerProof.USD) != "12005.25" {
			t.Errorf("authorized control: delivered proofs %v, per proof %+v", answer.Delivered.Proofs, answer.PerProof)
		}
		checkExperimentPageStatements(t, rig.proxy.statements()[before:], "s048000", "", "ties", "hours")
	}
	t.Run("authorized", control)
	t.Run("relabelled", func(t *testing.T) {
		hold := rig.proxy.holdHours(held, func(ctx context.Context) error {
			_, err := rig.database.Pool.Exec(ctx, `update issues set labels = array_remove(labels, $2) where key = $1`, late, label)
			return err
		})
		before := len(rig.proxy.statements())
		answer, body := experimentRead(t, rig.handler, experimentLimited, "SBX", label, experimentDayWindow())
		hold.requireMade(t, "the label leaves")
		requireConfigured(t, "relabelled", answer.Telemetry)
		checkExperimentPageIDs(t, answer.Pages, bounds)
		checkExperimentNoID(t, body, "t-late")
		if !slices.Equal(answer.Issues.Keys, []string{bulk, late}) {
			t.Errorf("issues = %v, want both keys the read began with", answer.Issues.Keys)
		}
		bulkOnly := carried{sessions: 48001, hours: 48001, calls: 48001, work: 480010, usd: "12000.25"}
		if got := carriedBy(answer); !same(got, bulkOnly) {
			t.Errorf("after relabelling the item carries %+v, want %+v", got, bulkOnly)
		}
		if answer.Total.SessionsUnknown != nil || answer.Total.HoursUnknown != nil || answer.Cost.CallsUnknown != nil {
			t.Error("authorized relabelling gave the known totals an unavailability reason")
		}
		final := checkExperimentPageStatements(t, rig.proxy.statements()[before:], "s048000", "", "ties", "hours")
		for _, read := range final {
			if got := read.params.Get("param_issues"); got != "['"+bulk+"']" {
				t.Errorf("relabelled final page selected %s, want the bulk issue %s alone", got, bulk)
			}
		}
	})

	apitest.SeedExec(t, rig.database, "label the late issue again", `update issues set labels = $2 where key = $1`, late, []string{label})
	t.Run("denied", func(t *testing.T) {
		control(t)
		hold := rig.proxy.holdHours(held, func(ctx context.Context) error {
			return revokeExperimentProject(ctx, rig)
		})
		query := experimentDayWindow()
		query.Set("include", "sessions")
		before := len(rig.proxy.statements())
		answer, body := experimentRead(t, rig.handler, experimentLimited, "SBX", label, query)
		hold.requireMade(t, "the member loses the project")
		sent := rig.proxy.statements()[before:]
		checkExperimentActivityStatementCount(t, sent, 9)
		checkExperimentPageStatements(t, sent, "", "", "rank")
		for index, first := range bounds[:4] {
			checkExperimentPageStatements(t, sent, first, bounds[index+1], "ties", "hours")
		}
		checkExperimentPageStatements(t, sent, "s048000", "")
		checkExperimentNoID(t, body, "s048000", "t-late")
		checkExperimentPageIDs(t, answer.Pages, bounds[:4])
		if answer.Issues.Count != 2 || !slices.Equal(answer.Issues.Keys, []string{bulk, late}) {
			t.Errorf("initial issue selection = %+v, want both issue keys", answer.Issues)
		}
		if experimentN(answer.Delivered.Proofs) != 1 || experimentN(answer.PerProof.Proofs) != 1 {
			t.Errorf("delivered proof counts = %d and %d, want 1 in both fields",
				experimentN(answer.Delivered.Proofs), experimentN(answer.PerProof.Proofs))
		}
		if len(answer.Roles) != 1 || answer.Roles[0].Role != "implementer" || answer.Roles[0].Sessions != nil ||
			answer.Roles[0].SessionsUnknown == nil || answer.Roles[0].SessionsUnknown.Reason != "page_withheld" ||
			answer.Roles[0].SessionsUnknown.Detail != "1 page was withheld because the caller could no longer read the project" ||
			experimentN(answer.Roles[0].Parts.Work) != 480000 || usdText(answer.Roles[0].USD) != "12000" {
			t.Errorf("roles = %s, want the implementer with an unknown session count and the authorized 480000 ms and $12000",
				experimentJSON(t, answer.Roles))
		}
		if answer.Sessions == nil || len(*answer.Sessions) != 48000 {
			t.Error("the item must retain all 48000 authorized session rows")
		} else {
			for i, row := range *answer.Sessions {
				if row.SessionID != fmt.Sprintf("s%06d", i) || row.Role != "implementer" || row.IssueKey != bulk ||
					experimentN(row.Hours) != 1 || row.HoursUnknown != nil || experimentN(row.Parts.Work) != 10 || usdText(row.USD) != "0.25" {
					t.Errorf("authorized session row %d = %s, want the bulk implementer's session with one hour, 10 ms and $0.25",
						i, experimentJSON(t, row))
					break
				}
			}
		}
		checkExperimentItemUnknowns(t, body, answer, true)
	})
}

//nolint:paralleltest // The event store fixture resets its database.
func TestTheExperimentCollectionUsesTheLabelsOfEachPage(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	ExperimentTestServer.SeedMember(t, rig.database, rig.deps, experimentLimited, "restricted", "SBX")
	const alpha, beta = "experiment:alpha", "experiment:beta"
	bulk := experimentIssue(t, rig.handler, "SBX", alpha)
	shared := experimentIssue(t, rig.handler, "SBX", alpha, beta)
	count := api.ExperimentPagesAtOnceForTest*telemetry.ExperimentPageRank - 1
	experimenttest.WriteSessions(t, rig.events, experimenttest.Fill{
		Count: count, Digits: 6, Prefix: "s", Tie: experimentTie(bulk, "h1", "", "worker"),
	})
	experimenttest.WriteTies(t, rig.events,
		experimentTie(shared, "h1", "a-early", "worker"),
		experimentTie(shared, "h1", "t-first", "worker"),
		experimentTie(shared, "h1", "t-second", "worker"),
	)

	prefix := []string{"", "s011999", "s023999", "s035999"}
	read := func(t *testing.T) (api.ExperimentLabelsReadForTest, []byte) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet,
			experimentTarget("SBX", "", experimentDayWindow()), nil, experimentLimited)
		apitest.WantStatus(t, "list experiments", response, http.StatusOK)
		answer := apitest.DecodeBody[api.ExperimentLabelsReadForTest](t, response)
		if len(answer.Items) != 2 || answer.Items[0].Label != alpha || answer.Items[1].Label != beta {
			t.Fatalf("got labels %s, want alpha and beta", experimentJSON(t, answer.Items))
		}
		return answer, response.Body.Bytes()
	}
	check := func(t *testing.T, answer api.ExperimentLabelsReadForTest, sessions [2]int64, alphaIssues int, finalPages ...string) {
		t.Helper()
		requireConfigured(t, "authorized collection", answer.Telemetry)
		if experimentN(answer.Total) != 2 || answer.TotalUnknown != nil {
			t.Errorf("authorized collection = %s, want known total 2", experimentJSON(t, answer))
		}
		checkExperimentPageIDs(t, answer.Pages, slices.Concat(prefix, finalPages))
		a, b := answer.Items[0], answer.Items[1]
		got := [2]int64{experimentN(a.Sessions), experimentN(b.Sessions)}
		t.Logf("page starts %v, sessions %v, issues [%d %d]", answer.Pages.SessionIDs, got, a.Issues, b.Issues)
		if got != sessions || a.Issues != alphaIssues || b.Issues != 1 {
			t.Errorf("sessions %v and issues [%d %d], want sessions %v and issues [%d 1]",
				got, a.Issues, b.Issues, sessions, alphaIssues)
		}
		if a.SessionsUnknown != nil || b.SessionsUnknown != nil {
			t.Error("the authorized collection gave known counts an unavailability reason")
		}
	}
	forceFinalSplit := func(statement string, params url.Values) bool {
		return experimentStatementKind(experimentSent{statement: statement, params: params}) == "ties" &&
			params.Get("param_first_id") == "t-first" && params.Get("param_end_id") == ""
	}
	checkPrefix := func(t *testing.T, sent []experimentSent) {
		t.Helper()
		ends := []string{"s011999", "s023999", "s035999", "t-first"}
		for i, first := range prefix {
			for _, read := range checkExperimentPageStatements(t, sent, first, ends[i], "ties") {
				if read.status != http.StatusOK {
					t.Errorf("authorized %s on [%q, %q) answered HTTP %d", experimentStatementKind(read), first, ends[i], read.status)
				}
			}
		}
	}
	t.Run("authorized", func(t *testing.T) {
		answer, body := read(t)
		check(t, answer, [2]int64{48002, 3}, 2, "t-first")
		if !bytes.Contains(body, []byte("t-first")) {
			t.Fatal("authorized control: raw collection lacks the late page start")
		}
	})
	t.Run("relabelled-split", func(t *testing.T) {
		hold := rig.proxy.holdPages("ties", api.ExperimentPagesAtOnceForTest, nil, func(ctx context.Context) error {
			tag, err := rig.database.Pool.Exec(ctx, `UPDATE issues SET labels = array_remove(labels, $2) WHERE key = $1`, shared, alpha)
			if err == nil && tag.RowsAffected() != 1 {
				return fmt.Errorf("relabelled %d issues, want one", tag.RowsAffected())
			}
			return err
		})
		rig.proxy.refuseWhere(forceFinalSplit)
		defer rig.proxy.refuseWhere(nil)
		before := len(rig.proxy.statements())
		answer, body := read(t)
		hold.requireMade(t, "alpha removed while beta stays")
		check(t, answer, [2]int64{48000, 3}, 2, "t-first", "t-second")
		if !bytes.Contains(body, []byte("t-second")) {
			t.Fatal("authorized split control: raw collection lacks the upper half's start")
		}
		sent := rig.proxy.statements()[before:]
		checkPrefix(t, sent)
		checkExperimentPageStatements(t, sent, "t-first", "", "ties", "midpoint")
		checkExperimentPageStatements(t, sent, "t-first", "t-second", "ties")
		checkExperimentPageStatements(t, sent, "t-second", "", "ties")
		rig.proxy.refuseWhere(nil)
		t.Run("after-relabel", func(t *testing.T) {
			answer, _ := read(t)
			check(t, answer, [2]int64{47999, 3}, 1, "t-first")
		})
	})
	apitest.SeedExec(t, rig.database, "restore the shared issue labels", `update issues set labels = $2 where key = $1`, shared, []string{alpha, beta})
	t.Run("relabelled-stale-boundary", func(t *testing.T) {
		survivor := experimentIssue(t, rig.handler, "SBX", alpha)
		experimenttest.WriteTies(t, rig.events, experimentTie(survivor, "h1", "t-survivor", "worker"))
		control, body := read(t)
		check(t, control, [2]int64{48003, 3}, 3, "t-first")
		if !bytes.Contains(body, []byte("t-first")) {
			t.Fatal("authorized control: raw collection lacks the boundary of the page that will be relabelled")
		}
		hold := rig.proxy.holdPages("ties", api.ExperimentPagesAtOnceForTest, nil, func(ctx context.Context) error {
			_, err := rig.database.Pool.Exec(ctx, `update issues set labels = '{}' where key = $1`, shared)
			return err
		})
		before := len(rig.proxy.statements())
		answer, body := read(t)
		hold.requireMade(t, "the boundary's issue loses its experiment labels")
		requireConfigured(t, "relabelled collection with a surviving late tie", answer.Telemetry)
		checkExperimentNoID(t, body, "t-first", "t-second")
		starts := answer.Pages.SessionIDs
		if answer.Pages.Read != 5 || !(slices.Equal(starts, prefix) || slices.Equal(starts, slices.Concat(prefix, []string{"t-survivor"}))) {
			t.Errorf("pages = %+v, want five pages read with the authorized prefix and only t-survivor eligible as the last start", answer.Pages)
		}
		a, b := answer.Items[0], answer.Items[1]
		if got := [2]int64{experimentN(a.Sessions), experimentN(b.Sessions)}; got != [2]int64{48001, 1} ||
			a.SessionsUnknown != nil || b.SessionsUnknown != nil || a.Issues != 3 || b.Issues != 1 {
			t.Errorf("relabelled collection = %s, want session counts [48001 1] and initial issue counts [3 1]", experimentJSON(t, answer.Items))
		}
		sent := rig.proxy.statements()[before:]
		checkPrefix(t, sent)
		selected := []string{bulk, survivor}
		slices.Sort(selected)
		wantKeys := "['" + strings.Join(selected, "','") + "']"
		for _, final := range checkExperimentPageStatements(t, sent, "t-first", "", "ties") {
			if got := final.params.Get("param_issues"); got != wantKeys {
				t.Errorf("the last page selected %s, want the bulk and surviving issues %s and %s", got, bulk, survivor)
			}
		}
		apitest.SeedExec(t, rig.database, "remove the survivor's label", `update issues set labels = '{}' where key = $1`, survivor)
		apitest.SeedExec(t, rig.database, "restore the shared issue labels", `update issues set labels = $2 where key = $1`, shared, []string{alpha, beta})
	})
	t.Run("no-keys", func(t *testing.T) {
		hold := rig.proxy.holdPages("ties", api.ExperimentPagesAtOnceForTest, nil, func(ctx context.Context) error {
			tag, err := rig.database.Pool.Exec(ctx, `update issues set labels = '{}' where key in ($1, $2)`, bulk, shared)
			if err == nil && tag.RowsAffected() != 2 {
				return fmt.Errorf("relabelled %d issues, want two", tag.RowsAffected())
			}
			return err
		})
		before := len(rig.proxy.statements())
		answer, body := read(t)
		hold.requireMade(t, "both issues lose their experiment labels")
		check(t, answer, [2]int64{48000, 1}, 2)
		checkExperimentNoID(t, body, "t-first", "t-second")
		sent := rig.proxy.statements()[before:]
		checkExperimentActivityStatementCount(t, sent, 5)
		checkExperimentPageStatements(t, sent, "", "", "rank")
		checkPrefix(t, sent)
		checkExperimentPageStatements(t, sent, "t-first", "")
	})
	apitest.SeedExec(t, rig.database, "restore the bulk issue label", `update issues set labels = $2 where key = $1`, bulk, []string{alpha})
	apitest.SeedExec(t, rig.database, "restore the shared issue labels", `update issues set labels = $2 where key = $1`, shared, []string{alpha, beta})
	t.Run("denied-after-307", func(t *testing.T) {
		early := rig.proxy.holdPages("ties", api.ExperimentPagesAtOnceForTest, nil, func(context.Context) error { return nil })
		var revokeErr error
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			if !forceFinalSplit(statement, params) {
				return false
			}
			revokeErr = revokeExperimentProject(t.Context(), rig)
			return true
		})
		defer rig.proxy.refuseWhere(nil)
		defer ExperimentTestServer.SeedMember(t, rig.database, rig.deps, experimentLimited, "restricted", "SBX")
		before := len(rig.proxy.statements())
		answer, body := read(t)
		sent := rig.proxy.statements()[before:]
		if revokeErr != nil {
			t.Fatalf("revoke access before returning 307: %v", revokeErr)
		}
		early.requireMade(t, "the first four pages reached the store")
		checkExperimentPageStatements(t, sent, "", "", "rank")
		checkPrefix(t, sent)
		refused := checkExperimentPageStatements(t, sent, "t-first", "", "ties")
		if len(refused) != 1 || refused[0].status != http.StatusInternalServerError || refused[0].exception != "307" {
			t.Fatalf("want the final tie read refused with 307 and no midpoint after access is revoked, got %+v", refused)
		}
		checkExperimentActivityStatementCount(t, sent, 6)
		checkExperimentPageIDs(t, answer.Pages, prefix)
		checkExperimentNoID(t, body, "t-first", "t-second")
		wire := experimentWireAs[experimentWire](t, body)
		requireExperimentFields(t, "partial collection", wire, map[string]string{"total": "null"})
		requireExperimentFields(t, "partial collection total_unknown", experimentWireAs[experimentWire](t, wire["total_unknown"]), map[string]string{
			"reason": `"membership_refused"`, "detail": `"1 page was withheld because the caller could no longer read the project"`,
		})
		items := experimentWireAs[[]experimentWire](t, wire["items"])
		if len(items) != 2 {
			t.Fatalf("expected both labels on the wire, got %s", wire["items"])
		}
		for _, item := range items {
			requireExperimentFields(t, string(item["label"]), item, map[string]string{
				"sessions": "null", "sessions_unknown": `"1 page was withheld because the caller could no longer read the project"`,
			})
		}
	})
	t.Run("denied-split", func(t *testing.T) {
		rig.proxy.refuseWhere(forceFinalSplit)
		defer rig.proxy.refuseWhere(nil)
		control, controlBody := read(t)
		check(t, control, [2]int64{48002, 3}, 2, "t-first", "t-second")
		if !bytes.Contains(controlBody, []byte("t-second")) {
			t.Fatal("authorized control: raw collection lacks the late split boundary")
		}
		early := rig.proxy.holdPages("ties", api.ExperimentPagesAtOnceForTest, nil, func(context.Context) error { return nil })
		hold := rig.proxy.holdPages("ties", 1, func(first string) bool { return first == "t-first" }, func(ctx context.Context) error {
			return revokeExperimentProject(ctx, rig)
		})
		before := len(rig.proxy.statements())
		answer, body := read(t)
		early.requireMade(t, "the first four pages reached the store")
		hold.requireMade(t, "the lower split reaches the store before access is revoked")
		sent := rig.proxy.statements()[before:]
		checkPrefix(t, sent)
		checkExperimentPageStatements(t, sent, "t-first", "", "ties", "midpoint")
		for _, lower := range checkExperimentPageStatements(t, sent, "t-first", "t-second", "ties") {
			if lower.status != http.StatusOK {
				t.Errorf("the authorized lower half's %s answered HTTP %d", experimentStatementKind(lower), lower.status)
			}
		}
		checkExperimentPageStatements(t, sent, "t-second", "")
		checkExperimentActivityStatementCount(t, sent, 8)
		checkExperimentNoID(t, body, "t-second")
		checkExperimentPageIDs(t, answer.Pages, slices.Concat(prefix, []string{"t-first"}))
		if answer.Total != nil || answer.TotalUnknown == nil || answer.TotalUnknown.Reason != "membership_refused" ||
			answer.TotalUnknown.Detail != "1 page was withheld because the caller could no longer read the project" {
			t.Errorf("split collection = %s, want null total with a withheld-page detail", experimentJSON(t, answer))
		}
		a, b := answer.Items[0], answer.Items[1]
		if a.Issues != 2 || b.Issues != 1 {
			t.Errorf("issues per label = [%d, %d], want the initial selection [2, 1]", a.Issues, b.Issues)
		}
		var wire struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(body, &wire); err != nil || len(wire.Items) != 2 {
			t.Fatalf("decode the raw collection items: %v, got %d items", err, len(wire.Items))
		}
		checkExperimentUnknown(t, "alpha.sessions", wire.Items[0]["sessions"], a.SessionsUnknown, true)
		checkExperimentUnknown(t, "beta.sessions", wire.Items[1]["sessions"], b.SessionsUnknown, true)
	})
}

func revokeExperimentProject(ctx context.Context, rig *experimentRig) error {
	return pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(ctx, tx, rig.deps.Events, "SBX", access.PrincipalPerson, experimentLimited,
			model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func checkExperimentPageIDs(t *testing.T, pages api.ExperimentPagesReadForTest, want []string) {
	t.Helper()
	if pages.Read != len(want) || !slices.Equal(pages.SessionIDs, want) {
		t.Errorf("pages = %+v, want %d starts %q", pages, len(want), want)
	}
}

func checkExperimentNoID(t *testing.T, body []byte, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if bytes.Contains(body, []byte(id)) {
			t.Errorf("the raw response contains withheld session ID %q", id)
		}
	}
}

var oneWithheldExperimentPage = regexp.MustCompile(`(?i)\b(?:1|one)\b`)

func checkExperimentUnknown(t *testing.T, field string, value json.RawMessage, reason *string, withheld bool) {
	t.Helper()
	if got := string(value); got != "null" {
		t.Errorf("%s = %q, want explicit JSON null", field, got)
	}
	text := strings.TrimSpace(core.Deref(reason))
	if text == "" || withheld && !(oneWithheldExperimentPage.MatchString(text) && strings.Contains(strings.ToLower(text), "page")) {
		if withheld {
			t.Errorf("%s reason = %q, want the count of one withheld page", field, text)
		} else {
			t.Errorf("%s reason = %q, want a reason for the failed read", field, text)
		}
	}
}

func checkExperimentItemUnknowns(t *testing.T, body []byte, answer api.ExperimentActivityReadForTest, withheld bool) {
	t.Helper()
	var wire struct {
		Total    map[string]json.RawMessage   `json:"total"`
		Cost     map[string]json.RawMessage   `json:"cost"`
		PerProof map[string]json.RawMessage   `json:"per_proof"`
		Roles    []map[string]json.RawMessage `json:"roles"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decode the item's whole-window members: %v", err)
	}
	var parts map[string]json.RawMessage
	if err := json.Unmarshal(wire.Total["parts"], &parts); err != nil {
		t.Fatalf("decode the item's total.parts: %v", err)
	}
	var workReason *string
	for _, part := range answer.Total.PartsUnknown {
		if part.Part == "work" {
			workReason = new(part.Reason)
		}
	}
	checkExperimentUnknown(t, "total.sessions", wire.Total["sessions"], answer.Total.SessionsUnknown, withheld)
	checkExperimentUnknown(t, "total.hours", wire.Total["hours"], answer.Total.HoursUnknown, withheld)
	checkExperimentUnknown(t, "total.open_ms", wire.Total["open_ms"], answer.Total.OpenMSUnknown, withheld)
	checkExperimentUnknown(t, "total.unmeasured", wire.Total["unmeasured"], answer.Total.HoursUnknown, withheld)
	checkExperimentUnknown(t, "total.parts.work", parts["work"], workReason, withheld)
	for name, value := range parts {
		if name != "work" && string(value) != "null" {
			t.Errorf("total.parts.%s = %s, want null", name, value)
		}
	}
	checkExperimentUnknown(t, "cost.usd", wire.Cost["usd"], answer.Cost.USDUnknown, withheld)
	checkExperimentUnknown(t, "cost.model_calls", wire.Cost["model_calls"], answer.Cost.CallsUnknown, withheld)
	checkExperimentUnknown(t, "cost.unpriced", wire.Cost["unpriced"], answer.Cost.CallsUnknown, withheld)
	checkExperimentUnknown(t, "cost.uncosted", wire.Cost["uncosted"], answer.Cost.CallsUnknown, withheld)
	checkExperimentUnknown(t, "per_proof.work_ms", wire.PerProof["work_ms"], answer.PerProof.WorkMSReason, withheld)
	checkExperimentUnknown(t, "per_proof.usd", wire.PerProof["usd"], answer.PerProof.USDReason, withheld)
	if withheld && (len(wire.Roles) != 1 || string(wire.Roles[0]["model_calls"]) != "48000") {
		t.Error("the retained implementer role must carry its 48000 recorded model calls")
	}
}

func checkExperimentActivityStatementCount(t *testing.T, sent []experimentSent, want int) {
	t.Helper()
	got := 0
	for _, read := range sent {
		if experimentStatementKind(read) != "" {
			got++
		}
	}
	if got != want {
		t.Errorf("sent %d activity statements, want %d", got, want)
	}
}

func checkExperimentPageStatements(t *testing.T, sent []experimentSent, first, end string, want ...string) []experimentSent {
	t.Helper()
	var reads []experimentSent
	var kinds []string
	for _, read := range sent {
		kind := experimentStatementKind(read)
		if kind != "" && read.params.Get("param_first_id") == first && read.params.Get("param_end_id") == end {
			reads = append(reads, read)
			kinds = append(kinds, kind)
		}
	}
	if !slices.Equal(kinds, want) {
		t.Errorf("store reads for [%q, %q) = %v, want %v", first, end, kinds, want)
	}
	return reads
}

func experimentMidpointStatement(statement string) bool {
	return strings.HasPrefix(statement, "SELECT ids, session_id\n")
}

func experimentStatementKind(read experimentSent) string {
	switch {
	case experimentHoursStatement(read.statement):
		return "hours"
	case experimentMidpointStatement(read.statement):
		return "midpoint"
	case strings.Contains(read.statement, experimenttest.TiesView+"("):
		if read.params.Has("param_rank") {
			return "rank"
		}
		return "ties"
	default:
		return ""
	}
}

func experimentHoursStatement(statement string) bool {
	return strings.Contains(statement, experimenttest.HoursView+"(")
}

func experimentNamesKey(params url.Values, key string) bool {
	return strings.Contains(params.Get("param_issues"), "'"+key+"'")
}

func experimentResponseReadBytes(t *testing.T, read experimentSent) uint64 {
	t.Helper()
	var summary struct {
		ReadBytes json.Number `json:"read_bytes"`
	}
	err := json.Unmarshal([]byte(read.summary), &summary)
	n, parseErr := strconv.ParseUint(string(summary.ReadBytes), 10, 64)
	if read.status != http.StatusOK || read.queryID == "" || err != nil || parseErr != nil || n == 0 {
		t.Fatalf("UNKNOWN: %s query %q returned HTTP %d and summary %q without a current nonzero byte count",
			experimentStatementKind(read), read.queryID, read.status, read.summary)
	}
	return n
}

//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestAnExperimentPageTheStoreRefusesSplitsInTwo(t *testing.T) {
	rig := newExperimentRig(t, "SBX", "BLK")
	query := experimentDayWindow()
	query.Set("include", api.ExperimentIncludeSessionsForTest)
	numbers := func(answer api.ExperimentActivityReadForTest) string {
		return experimentJSON(t, []any{answer.Total, answer.Roles, answer.Cost, answer.Others, answer.Sessions, answer.Delivered, answer.Notes})
	}
	bulk := "experiment:bulk"
	bulkKey := experimentIssue(t, rig.handler, "BLK", bulk)
	fill := experimenttest.Fill{Count: 1024, Digits: 4, Prefix: "b-", Hours: 8,
		Tie: experimentTie(bulkKey, "h7", "", "implementer"),
		Hour: experimentHour("h7", "", 1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 600}}, tools: []experimenttest.ToolTime{{Class: "bash", MS: 200, Starts: 1}},
			usd: new(0.25), calls: 2,
		}),
	}
	control := func() api.ExperimentActivityReadForTest {
		admin := rig.events.Client(telemetrytest.Admin)
		for _, table := range []string{experimenttest.TiesTable, experimenttest.HoursTable} {
			if err := admin.Exec(t.Context(), "SYSTEM STOP MERGES "+table); err != nil {
				t.Fatalf("stop merges on %s: %v", table, err)
			}
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := admin.Exec(ctx, "SYSTEM START MERGES "+table); err != nil {
					t.Errorf("restart merges on %s: %v", table, err)
				}
			}()
		}
		experimenttest.WriteSessions(t, rig.events, fill)
		beforeControl := len(rig.proxy.statements())
		control, _ := experimentRead(t, rig.handler, "alice", "BLK", bulk, query)
		requireConfigured(t, "control", control.Telemetry)
		if experimentN(control.Total.Sessions) != int64(fill.Count) || experimentN(control.Total.Hours) != int64(fill.Count*fill.Hours) || control.Pages.Read != 1 {
			t.Fatalf("UNKNOWN: control reads %d sessions and %d hours over %d pages, want the fixture's %d and %d over one",
				experimentN(control.Total.Sessions), experimentN(control.Total.Hours), control.Pages.Read, fill.Count, fill.Count*fill.Hours)
		}
		controlReads := checkExperimentPageStatements(t, rig.proxy.statements()[beforeControl:], "", "", "rank", "ties", "hours")
		if len(controlReads) != 3 {
			t.Fatalf("UNKNOWN: expected three unrestricted Store statements, saw %d", len(controlReads))
		}
		rankBytes := experimentResponseReadBytes(t, controlReads[0])
		tieBytes := experimentResponseReadBytes(t, controlReads[1])
		hourBytes := experimentResponseReadBytes(t, controlReads[2])
		middle := fill.ID(fill.Count / 2)
		scope := telemetry.Scope{Project: "BLK", Visible: []string{"BLK", "SBX"}}
		largestReadBytes := max(rankBytes, tieBytes)
		for _, page := range []telemetry.ExperimentPage{{EndID: middle}, {FirstID: middle}} {
			before := len(rig.proxy.statements())
			rows, err := rig.deps.Telemetry.ExperimentSessionSums(t.Context(), scope, []string{bulkKey},
				experimentDay, experimentDay.Add(24*time.Hour), page, "")
			if err != nil || len(rows) != fill.Count/2 {
				t.Fatalf("UNKNOWN: unrestricted half [%q, %q) returned %d sessions (%v), want %d",
					page.FirstID, page.EndID, len(rows), err, fill.Count/2)
			}
			reads := checkExperimentPageStatements(t, rig.proxy.statements()[before:], page.FirstID, page.EndID, "hours")
			if len(reads) != 1 {
				t.Fatalf("UNKNOWN: expected one hours read for [%q, %q), saw %d", page.FirstID, page.EndID, len(reads))
			}
			n := experimentResponseReadBytes(t, reads[0])
			t.Logf("unrestricted hours [%q, %q) read %d bytes in %s", page.FirstID, page.EndID, n, reads[0].queryID)
			largestReadBytes = max(largestReadBytes, n)
		}
		if hourBytes <= largestReadBytes || hourBytes-largestReadBytes == 1 {
			t.Fatalf("UNKNOWN: no cap strictly between whole hours (%d bytes) and the largest discovery or half read (%d bytes)", hourBytes, largestReadBytes)
		}
		limit := largestReadBytes + (hourBytes-largestReadBytes)/2
		limited := telemetry.NewReader(telemetry.Config{URL: rig.proxy.server.URL, Read: experimenttest.LimitedReader(t, rig.events, limit)})
		within, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{Store: rig.database, Telemetry: limited, Membership: provedExperimentMembership})
		beforeLimited := len(rig.proxy.statements())
		split, _ := experimentRead(t, within, "alice", "BLK", bulk, query)
		requireConfigured(t, "the read with a cap between the whole and its halves", split.Telemetry)
		limitedReads := rig.proxy.statements()[beforeLimited:]
		whole := checkExperimentPageStatements(t, limitedReads, "", "", "rank", "ties", "hours", "midpoint")
		if len(whole) != 4 || whole[0].status != http.StatusOK || whole[1].status != http.StatusOK ||
			whole[2].status != http.StatusInternalServerError || whole[2].exception != "307" || whole[2].queryID == "" ||
			whole[3].status != http.StatusOK || whole[3].queryID == "" {
			t.Fatalf("want successful discovery and ties, a native hours 307, and a successful midpoint, got %+v", whole)
		}
		lower := checkExperimentPageStatements(t, limitedReads, "", middle, "ties", "hours")
		upper := checkExperimentPageStatements(t, limitedReads, middle, "", "ties", "hours")
		if len(lower) != 2 || len(upper) != 2 || lower[0].status != http.StatusOK || upper[0].status != http.StatusOK {
			t.Fatalf("want successful ties and hours on both halves at %q, got lower %+v, upper %+v", middle, lower, upper)
		}
		lowerBytes, upperBytes := experimentResponseReadBytes(t, lower[1]), experimentResponseReadBytes(t, upper[1])
		t.Logf("hours %s read %d bytes, limit %d refused it in %s, and midpoint %s split it into lower %s (%d bytes) and upper %s (%d bytes)",
			controlReads[2].queryID, hourBytes, limit, whole[2].queryID, whole[3].queryID,
			lower[1].queryID, lowerBytes, upper[1].queryID, upperBytes)
		if split.Pages.Read != 2 || lowerBytes > limit || upperBytes > limit {
			t.Errorf("pages = %+v, lower bytes = %d, upper bytes = %d, want two halves within %d bytes",
				split.Pages, lowerBytes, upperBytes, limit)
		}
		if !slices.Equal(split.Pages.SessionIDs, []string{"", middle}) {
			t.Errorf("split page boundaries = %v, want the original start and %q", split.Pages.SessionIDs, middle)
		}
		if got, want := numbers(split), numbers(control); got != want {
			t.Errorf("the split read answers\n%s\nwant one read of the page by the role's own login\n%s", got, want)
		}
		return control
	}()
	if t.Failed() {
		return
	}

	const pieces = 8
	span := func(params url.Values) int {
		first, end := 0, fill.Count
		if id := params.Get("param_first_id"); id != "" {
			first, _ = strconv.Atoi(strings.TrimPrefix(id, fill.Prefix))
		}
		if id := params.Get("param_end_id"); id != "" {
			end, _ = strconv.Atoi(strings.TrimPrefix(id, fill.Prefix))
		}
		return end - first
	}
	rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
		return experimentHoursStatement(statement) && experimentNamesKey(params, bulkKey) && span(params) > fill.Count/pieces
	})
	rig.proxy.lingerHours(250 * time.Millisecond)
	target := experimentTarget("BLK", bulk, query)
	pair := []*http.Request{apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice"), apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")}
	var together sync.WaitGroup
	for _, request := range pair {
		together.Go(func() { rig.handler.ServeHTTP(httptest.NewRecorder(), request) })
	}
	together.Wait()
	if most := rig.proxy.mostPageReadsAtOnce(); most < 2 {
		t.Fatalf("UNKNOWN: control: two requests held at most %d page statements at the store together, so the check below cannot see a read's halves there together", most)
	}
	rig.proxy.lingerHours(250 * time.Millisecond)
	fanned, _ := experimentRead(t, rig.handler, "alice", "BLK", bulk, query)
	most := rig.proxy.mostPageReadsAtOnce()
	rig.proxy.lingerHours(0)
	requireConfigured(t, "the read split into eight", fanned.Telemetry)
	firstIDs := []string{""}
	for piece := 1; piece < pieces; piece++ {
		firstIDs = append(firstIDs, fill.ID(piece*fill.Count/pieces))
	}
	if !slices.Equal(fanned.Pages.SessionIDs, firstIDs) {
		t.Fatalf("UNKNOWN: the read split into pages from %v, want %v: the check of the statements at once needs the eight", fanned.Pages.SessionIDs, firstIDs)
	}
	if got, want := numbers(fanned), numbers(control); got != want {
		t.Errorf("the read split into eight answers\n%s\nwant one read of the page\n%s", got, want)
	}
	if most != 1 {
		t.Errorf("the read of one page split into eight held %d page statements at the store at once, want 1: a page's halves are read one after the other", most)
	}

	label, keys := storeSplitFixture(t, rig)
	checkFailed := func(t *testing.T, failed api.ExperimentActivityReadForTest, body []byte) {
		t.Helper()
		if failed.Telemetry.State != core.TelemetryFailed || strings.TrimSpace(core.Deref(failed.Telemetry.Note)) == "" {
			t.Errorf("telemetry = %s, want failed with a reason", experimentJSON(t, failed.Telemetry))
		}
		checkExperimentPageIDs(t, failed.Pages, nil)
		if len(failed.Roles) != 0 || failed.Sessions == nil || len(*failed.Sessions) != 0 {
			t.Error("a failed store read left partial role or session rows")
		}
		if !slices.Equal(failed.Issues.Keys, keys) || experimentN(failed.Delivered.Merges) != 2 ||
			experimentN(failed.Delivered.Proofs) != 1 || experimentN(failed.PerProof.Proofs) != 1 {
			t.Errorf("issues = %v, delivered = %s, per proof = %s, want the original keys, 2 merges and 1 proof",
				failed.Issues.Keys, experimentJSON(t, failed.Delivered), experimentJSON(t, failed.PerProof))
		}
		checkExperimentItemUnknowns(t, body, failed, false)
	}
	t.Run("one-session-refused", func(t *testing.T) {
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			return experimentHoursStatement(statement) && experimentNamesKey(params, keys[0])
		})
		defer rig.proxy.refuseWhere(nil)
		before := len(rig.proxy.statements())
		failed, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
		checkFailed(t, failed, body)
		if !strings.Contains(core.Deref(failed.Telemetry.Note), "one session") {
			t.Errorf("telemetry = %s, want the reason a single-session page could not be read", experimentJSON(t, failed.Telemetry))
		}
		if sent := len(rig.proxy.statements()) - before; sent == 0 || sent > 16 {
			t.Errorf("the failed read sent %d statements, want the bounds and at most three for each of the five pages a split of three sessions reads", sent)
		}
	})
	t.Run("upper-half-refused", func(t *testing.T) {
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			return experimentHoursStatement(statement) && experimentNamesKey(params, keys[0]) && params.Get("param_end_id") == ""
		})
		defer rig.proxy.refuseWhere(nil)
		before := len(rig.proxy.statements())
		failed, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
		sent := rig.proxy.statements()[before:]
		checkExperimentPageStatements(t, sent, "", "", "rank", "ties", "hours", "midpoint")
		lower := checkExperimentPageStatements(t, sent, "", "i1", "ties", "hours")
		upper := checkExperimentPageStatements(t, sent, "i2", "", "ties", "hours", "midpoint")
		if len(lower) != 2 || lower[0].status != http.StatusOK || lower[1].status != http.StatusOK || len(upper) != 3 ||
			upper[1].status != http.StatusInternalServerError || upper[1].exception != "307" ||
			!strings.Contains(upper[1].detail, "i2") || upper[2].status != http.StatusOK {
			t.Fatalf("control: want a successful lower half followed by a one-session 307 containing i2, got lower %+v, upper %+v", lower, upper)
		}
		var midpoint struct {
			IDs       uint64 `json:"ids"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(upper[2].detail), &midpoint); err != nil || midpoint.IDs != 1 || midpoint.SessionID != "i2" {
			t.Fatalf("control: want the terminal midpoint to return only i2, got %q (%v)", upper[2].detail, err)
		}
		checkFailed(t, failed, body)
		checkExperimentNoID(t, body, "i2")
	})
	t.Run("access-check-error-after-refusal", func(t *testing.T) {
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			return experimentHoursStatement(statement) && experimentNamesKey(params, keys[0])
		})
		defer rig.proxy.refuseWhere(nil)
		served := ExperimentTestServer.Direct(rig.deps)
		request := ExperimentTestServer.WithAdmittedCaller(t, served, apitest.NewDispatchRequest(t, http.MethodGet, experimentTarget("SBX", label, query), nil, "alice"))
		attempts := 0
		selection := func(context.Context, model.Viewer) (api.ExperimentSelectionForTest, error) {
			attempts++
			if attempts == 2 {
				return api.ExperimentSelectionForTest{}, errors.New("planted issue selection failure")
			}
			return *api.NewExperimentSelectionForTest(api.ExperimentSelectionFieldsForTest{Keys: []string{keys[0]}}), nil
		}
		before := len(rig.proxy.statements())
		read, err := api.ServerReadExperimentPageForTest(served, request.Context(), request, "SBX", selection,
			experimentDay, experimentDay.Add(24*time.Hour), telemetry.ExperimentPage{}, "")
		sent := rig.proxy.statements()[before:]
		page := checkExperimentPageStatements(t, sent, "", "", "ties", "hours")
		if attempts != 2 || len(page) != 2 || page[0].status != http.StatusOK || page[1].exception != "307" {
			t.Fatalf("want two issue selections, successful ties and a 307, with no midpoint or child reads, got %d and %+v", attempts, page)
		}
		const note = "telemetry read failed: could not check access again after the store refused the session page"
		status := core.TelemetryStatusOf(rig.deps.Telemetry, err)
		if status.State != core.TelemetryFailed || core.Deref(status.Note) != note || *api.ExperimentReadingPagesReadForTest(&read) != 0 || len(*api.ExperimentReadingTiesForTest(&read)) != 0 || len(*api.ExperimentReadingSumsForTest(&read)) != 0 {
			t.Errorf("telemetry = %s, read = %s, want an access-check failure without a Store code or partial data",
				experimentJSON(t, status), experimentJSON(t, api.ExperimentReadingPageSummaryForTest(read)))
		}
	})
	t.Run("midpoint-outside-open-bounds", func(t *testing.T) {
		var refused bool
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			if refused || !experimentHoursStatement(statement) || !experimentNamesKey(params, keys[0]) {
				return false
			}
			refused = true
			return true
		})
		defer rig.proxy.refuseWhere(nil)
		const midpoint = "{\"ids\":2,\"session_id\":\"\"}\n"
		rig.proxy.rewriteMidpoint(func(context.Context, []byte) []byte { return []byte(midpoint) })
		defer rig.proxy.rewriteMidpoint(nil)
		before := len(rig.proxy.statements())
		failed, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
		sent := rig.proxy.statements()[before:]
		page := checkExperimentPageStatements(t, sent, "", "", "rank", "ties", "hours", "midpoint")
		if len(page) != 4 || page[2].exception != "307" || page[3].status != http.StatusOK || page[3].detail != midpoint {
			t.Errorf("want a 307 followed by a midpoint at the page's start and no child reads, got %+v", page)
		}
		checkExperimentActivityStatementCount(t, sent, 4)
		checkFailed(t, failed, body)
		if !strings.Contains(core.Deref(failed.Telemetry.Note), "outside the open page bounds") {
			t.Errorf("telemetry note = %q, want the outside-bounds reason", core.Deref(failed.Telemetry.Note))
		}
	})
	t.Run("access-revoked-before-both-halves", func(t *testing.T) {
		ExperimentTestServer.SeedMember(t, rig.database, rig.deps, experimentLimited, "restricted", "SBX")
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			return experimentHoursStatement(statement) && experimentNamesKey(params, keys[0])
		})
		defer rig.proxy.refuseWhere(nil)
		rig.proxy.rewriteMidpoint(func(ctx context.Context, reply []byte) []byte {
			if err := revokeExperimentProject(ctx, rig); err != nil {
				t.Errorf("revoke project access after reading the midpoint: %v", err)
			}
			return reply
		})
		defer rig.proxy.rewriteMidpoint(nil)
		before := len(rig.proxy.statements())
		answer, body := experimentRead(t, rig.handler, experimentLimited, "SBX", label, query)
		sent := rig.proxy.statements()[before:]
		page := checkExperimentPageStatements(t, sent, "", "", "rank", "ties", "hours", "midpoint")
		if len(page) != 4 || page[2].exception != "307" || page[3].status != http.StatusOK ||
			!strings.Contains(page[3].detail, `"ids":3`) || !strings.Contains(page[3].detail, `"session_id":"i1"`) {
			t.Errorf("want a 307, a populated midpoint at i1 and no child reads, got %+v", page)
		}
		checkExperimentActivityStatementCount(t, sent, 4)
		checkExperimentPageIDs(t, answer.Pages, nil)
		checkExperimentNoID(t, body, "i1", "i2")
		wire := experimentWireAs[experimentWire](t, body)
		const reason = `"2 pages were withheld because the caller could no longer read the project"`
		requireExperimentFields(t, "total", experimentWireAs[experimentWire](t, wire["total"]),
			map[string]string{"sessions": "null", "sessions_unknown": reason})
		requireExperimentFields(t, "others", experimentWireAs[experimentWire](t, wire["others"]),
			map[string]string{"sessions": "null", "sessions_unknown": reason, "usd_unknown": reason, "tools_unknown": reason})
	})
	t.Run("zero-midpoint", func(t *testing.T) {
		var refreshed bool
		var refreshErr error
		rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
			if !experimentHoursStatement(statement) || !experimentNamesKey(params, keys[0]) {
				return false
			}
			if !refreshed {
				refreshed = true
				refreshErr = rig.events.Client(telemetrytest.Admin).Exec(t.Context(),
					"ALTER TABLE "+experimenttest.TiesTable+" DELETE WHERE session_id IN ('a1', 'i1', 'i2') SETTINGS mutations_sync = 1")
			}
			return true
		})
		defer rig.proxy.refuseWhere(nil)
		before := len(rig.proxy.statements())
		failed, body := experimentRead(t, rig.handler, "alice", "SBX", label, query)
		sent := rig.proxy.statements()[before:]
		if !refreshed || refreshErr != nil {
			t.Fatalf("control: the fixture ties did not retire between the store's ties read and midpoint: %v", refreshErr)
		}
		var experimentReads []experimentSent
		for _, read := range sent {
			if experimentNamesKey(read.params, keys[0]) {
				experimentReads = append(experimentReads, read)
			}
		}
		page := checkExperimentPageStatements(t, experimentReads, "", "", "rank", "ties", "hours", "midpoint")
		if len(page) != 4 || page[1].status != http.StatusOK || page[2].status != http.StatusInternalServerError ||
			page[2].exception != "307" || !strings.Contains(page[2].detail, "private-fixture-boundary") ||
			page[3].status != http.StatusOK || page[3].exception != "" || strings.TrimSpace(page[3].detail) != "" {
			t.Fatalf("control: want a captured 307 with private detail followed by HTTP 200 and zero midpoint rows, got %+v", page)
		}
		checkFailed(t, failed, body)
		checkExperimentNoID(t, body, "private-fixture-boundary")
	})
}

//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestEveryExperimentReadIsAFixedStatementWithBoundValues(t *testing.T) {
	rig := newExperimentRig(t, "SBX")
	storeUnknownsFixture(t, rig)
	label, keys := storeSplitFixture(t, rig)
	rig.proxy.refuseWhere(func(statement string, params url.Values) bool {
		return experimentHoursStatement(statement) && params.Get("param_first_id") == "" && params.Get("param_end_id") == ""
	})
	query := experimentDayWindow()
	query.Set("include", api.ExperimentIncludeSessionsForTest)
	item, _ := experimentRead(t, rig.handler, "alice", "SBX", label, query)
	first := len(rig.proxy.statements())
	rig.proxy.refuseWhere(nil)
	secondItem, _ := experimentRead(t, rig.handler, "alice", "SBX", "experiment:unknowns",
		experimentWindow(experimentDay.Add(2*time.Hour), experimentDay.Add(30*time.Hour)))
	second := len(rig.proxy.statements())
	collection := experimentList(t, rig.handler, "alice", "SBX", experimentWindow(experimentDay.Add(-time.Hour), experimentDay.Add(5*24*time.Hour)))
	sent := rig.proxy.statements()
	hostFilter := regexp.MustCompile(`\bhost_filter\s*=\s*\{host_filter\s*:\s*String\s*\}`)
	checkHost := func(read experimentSent, kind, host string) {
		t.Helper()
		if got := read.params["param_host_filter"]; !slices.Equal(got, []string{host}) || !hostFilter.MatchString(read.statement) {
			t.Errorf("%s binds host_filter %q, want one %q and a named String argument in the view call", kind, got, host)
		}
	}
	type hostRead struct{ host, kind string }
	seen := map[hostRead]int{}
	var otherHost string
	for _, one := range sent[:first] {
		kind := experimentStatementKind(one)
		if kind == "" {
			continue
		}
		host := ""
		if !experimentNamesKey(one.params, keys[0]) {
			if kind == "rank" {
				otherHost = one.params.Get("param_host_filter")
				if otherHost != "h1" && otherHost != "h2" {
					t.Errorf("other-issue rank discovery uses host_filter %q, want h1 or h2", otherHost)
				}
			}
			host = otherHost
		}
		if kind == "hours" && one.params.Get("param_until") == "2026-12-26 00:00:00.000" {
			kind = "earlier hours"
			if host != "h1" || one.params.Get("param_since") != "2026-12-25 23:00:00.000" {
				t.Errorf("earlier other-issue hours bind host %q and since %q, want h1 over the preceding hour", host, one.params.Get("param_since"))
			}
		}
		checkHost(one, kind, host)
		seen[hostRead{host, kind}]++
	}
	for _, host := range []string{"", "h1", "h2"} {
		for _, kind := range []string{"rank", "midpoint", "ties", "hours"} {
			if seen[hostRead{host, kind}] == 0 {
				t.Errorf("store trace lacks %s with host_filter %q", kind, host)
			}
		}
		if got := seen[hostRead{host, "rank"}]; got != 1 {
			t.Errorf("store trace has %d rank reads with host_filter %q, want one", got, host)
		}
	}
	if got := seen[hostRead{"h1", "earlier hours"}]; got != 1 {
		t.Errorf("store trace has %d prior-hour reads for h1, want one", got)
	}
	earlier := 0
	for _, one := range sent[first:second] {
		if experimentHoursStatement(one.statement) && one.params.Get("param_since") == "2026-12-26 01:00:00.000" &&
			one.params.Get("param_until") == "2026-12-26 02:00:00.000" {
			checkHost(one, "earlier experiment hours", "")
			earlier++
		}
	}
	if earlier != 1 {
		t.Errorf("store trace has %d prior-hour experiment reads, want one", earlier)
	}
	collectionReads := 0
	for _, one := range sent[second:] {
		if kind := experimentStatementKind(one); kind != "" {
			checkHost(one, "collection "+kind, "")
			collectionReads++
		}
	}
	if collectionReads == 0 {
		t.Error("store trace contains no collection activity statement")
	}
	requireConfigured(t, "split item", item.Telemetry)
	requireConfigured(t, "item with earlier hours", secondItem.Telemetry)
	requireConfigured(t, "collection", collection.Telemetry)
	if got := experimentN(item.Others.Sessions); got != 5 || !slices.Equal(item.Others.Hosts, []string{"h1", "h2"}) {
		t.Errorf("other-issue result has %d sessions on %q, want 5 on h1 and h2", got, item.Others.Hosts)
	}
	texts := map[string]int{}
	bound := map[string]bool{label: true, "experiment:unknowns": true}
	for _, one := range sent {
		texts[one.statement]++
		named := 0
		for name, values := range one.params {
			if !strings.HasPrefix(name, "param_") {
				continue
			}
			named++
			value := strings.TrimSuffix(strings.TrimPrefix(values[0], "["), "]")
			for item := range strings.SplitSeq(value, ",") {
				if item = strings.Trim(item, "'"); item != "" {
					bound[item] = true
				}
			}
		}
		if named == 0 {
			t.Errorf("a statement binds no parameter: %s", one.statement)
		}
	}
	for _, want := range []string{keys[0], keys[2], "2026-12-26 00:00:00.000", "2026-12-26 01:00:00.000", "2026-12-25 23:00:00.000", "i1"} {
		if !bound[want] {
			t.Fatalf("control: no read bound %q, so the check below cannot find it in a statement's text; bound %v", want, slices.Sorted(maps.Keys(bound)))
		}
	}
	if len(texts) != 6 {
		t.Errorf("%d statements sent %d distinct texts, want 6, one for each kind of read (the bounds, the midpoint, the ties, the sums, "+
			"the merge facts and the grades): %q",
			len(sent), len(texts), slices.Sorted(maps.Keys(texts)))
	}
	for text := range texts {
		if strings.Contains(strings.ToUpper(text), "EXPLAIN") {
			t.Errorf("a statement asks for a plan: %s", text)
		}
		for value := range bound {
			if strings.Contains(text, value) {
				t.Errorf("a statement's text holds the bound value %q: %s", value, text)
			}
		}
	}
	t.Run("other-issue-reads", func(t *testing.T) {
		testExperimentOtherIssueReads(t, rig)
	})
}

func testExperimentOtherIssueReads(t *testing.T, rig *experimentRig) {
	t.Helper()
	ExperimentTestServer.SeedMember(t, rig.database, rig.deps, experimentLimited, "restricted", "SBX")
	const label = "experiment:other-issue-reads"
	selected := experimentIssue(t, rig.handler, "SBX", label)
	moved := experimentIssue(t, rig.handler, "SBX", label)
	other := experimentIssue(t, rig.handler, "SBX", "area")
	experimenttest.WriteTies(t, rig.events,
		experimentTie(selected, "a", "selected-a", "implementer"),
		experimentTie(moved, "b", "retained-member", "implementer"),
		experimentTie(other, "a", "other-first", "implementer"),
		experimentTie(other, "a", "other-withheld", "implementer"),
		experimentTie(other, "b", "other-b", "implementer"),
	)
	hour := func(host, id string, calls uint64, usd float64, ms, starts uint64) experimenttest.Hour {
		return experimentHour(host, id, 1, experimentHourShape{
			states: []experimenttest.StateTime{{State: "model", MS: 100}},
			tools:  []experimenttest.ToolTime{{Class: "bash", MS: ms, Starts: starts}},
			usd:    &usd, calls: calls,
		})
	}
	experimenttest.WriteHours(t, rig.events,
		hour("a", "selected-a", 2, 0.5, 5, 1),
		hour("b", "retained-member", 7, 4, 80, 8),
		hour("a", "other-first", 1, 0.25, 10, 1),
		hour("a", "other-withheld", 1, 0.5, 20, 2),
		hour("b", "other-b", 1, 1, 40, 4),
	)
	query := experimentDayWindow()
	query.Set("include", "sessions")
	read := func(t *testing.T, relabelled bool, wantHosts ...string) (experimentWire, map[string][]experimentSent) {
		t.Helper()
		before := len(rig.proxy.statements())
		_, body := experimentRead(t, rig.handler, experimentLimited, "SBX", label, query)
		byHost := map[string][]experimentSent{}
		var hosts []string
		for _, sent := range rig.proxy.statements()[before:] {
			kind := experimentStatementKind(sent)
			if kind == "" {
				continue
			}
			host := sent.params.Get("param_host_filter")
			if !slices.Equal(sent.params["param_host_filter"], []string{host}) {
				t.Errorf("%s did not bind exactly one host: %v", kind, sent.params["param_host_filter"])
			}
			if len(hosts) == 0 || hosts[len(hosts)-1] != host {
				hosts = append(hosts, host)
			}
			if experimentNamesKey(sent.params, selected) != (host == "") ||
				experimentNamesKey(sent.params, moved) != (host == "" || relabelled && host == "b") ||
				experimentNamesKey(sent.params, other) != (host != "") {
				t.Errorf("%s for host %q bound issues %s, relabelled=%t", kind, host, sent.params.Get("param_issues"), relabelled)
			}
			byHost[host] = append(byHost[host], sent)
		}
		if !slices.Equal(hosts, wantHosts) {
			t.Errorf("store read hosts in order %q, want %q", hosts, wantHosts)
		}
		checkExperimentPageStatements(t, byHost[""], "", "", "rank", "ties", "hours")
		checkExperimentNoID(t, body, "other-withheld")
		wire := experimentWireAs[experimentWire](t, body)
		total := experimentWireAs[experimentWire](t, wire["total"])
		requireExperimentFields(t, "total", total,
			map[string]string{"sessions": "2", "sessions_unknown": "null", "hours": "2", "hours_unknown": "null"})
		requireExperimentFields(t, "total.parts", experimentWireAs[experimentWire](t, total["parts"]), map[string]string{"work": "200"})
		requireExperimentFields(t, "pages", experimentWireAs[experimentWire](t, wire["pages"]),
			map[string]string{"read": "1", "session_ids": `[""]`})
		requireExperimentFields(t, "cost", experimentWireAs[experimentWire](t, wire["cost"]),
			map[string]string{"usd": "4.5", "usd_unknown": "null", "model_calls": "9", "calls_unknown": "null"})
		roles := experimentWireAs[[]experimentWire](t, wire["roles"])
		requireExperimentFields(t, "implementer", experimentWireRow(t, roles, "role", "implementer"),
			map[string]string{"sessions": "2", "usd": "4.5", "model_calls": "9"})
		sessions := experimentWireAs[[]experimentWire](t, wire["sessions"])
		requireExperimentFields(t, "retained-member", experimentWireRow(t, sessions, "session_id", "retained-member"),
			map[string]string{"host": `"b"`, "issue_key": strconv.Quote(moved), "usd": "4", "model_calls": "7"})
		return wire, byHost
	}
	checkSources := func(t *testing.T, wire experimentWire, available bool) {
		t.Helper()
		sources := experimentWireAs[experimentWire](t, wire["sources"])
		for _, name := range []string{"sessions", "calls"} {
			source := experimentWireAs[experimentWire](t, sources[name])
			if available {
				requireExperimentFields(t, "sources."+name, source, map[string]string{"reason": "null"})
			} else {
				requireExperimentReason(t, "sources."+name, source, "reason", "")
			}
		}
	}
	checkKnown := func(t *testing.T, wire experimentWire) {
		t.Helper()
		others := experimentWireAs[experimentWire](t, wire["others"])
		requireExperimentFields(t, "others", others, map[string]string{
			"hosts": `["a","b"]`, "sessions": "3", "sessions_unknown": "null", "usd": "1.75", "usd_unknown": "null", "tools_unknown": "null",
		})
		tools := experimentWireAs[[]experimentWire](t, others["tools"])
		requireExperimentFields(t, "others.tools.bash", experimentWireRow(t, tools, "class", "bash"),
			map[string]string{"ms": "70", "starts": "7", "work_ms": "null"})
		checkSources(t, wire, true)
	}
	checkUnknown := func(t *testing.T, wire experimentWire, reason string) {
		t.Helper()
		others := experimentWireAs[experimentWire](t, wire["others"])
		requireExperimentFields(t, "others", others, map[string]string{
			"hosts": `["a","b"]`, "sessions": "null", "usd": "null", "tools": "[]",
			"sessions_unknown": strconv.Quote(reason), "usd_unknown": strconv.Quote(reason), "tools_unknown": strconv.Quote(reason),
		})
		checkSources(t, wire, false)
	}
	refuseWholeHost := func(host string) func(string, url.Values) bool {
		return func(statement string, params url.Values) bool {
			return experimentHoursStatement(statement) && params.Get("param_host_filter") == host &&
				params.Get("param_first_id") == "" && params.Get("param_end_id") == ""
		}
	}
	checkRefusal := func(t *testing.T, sent []experimentSent, ids uint64, middle string) {
		t.Helper()
		root := checkExperimentPageStatements(t, sent, "", "", "rank", "ties", "hours", "midpoint")
		if len(root) != 4 || root[2].status != http.StatusInternalServerError || root[2].exception != "307" || root[3].status != http.StatusOK {
			t.Fatalf("want a 307 and a successful midpoint read, got %+v", root)
		}
		var midpoint struct {
			IDs       uint64 `json:"ids"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(root[3].detail), &midpoint); err != nil || midpoint.IDs != ids || midpoint.SessionID != middle {
			t.Fatalf("midpoint = %q (%v), want %d IDs and %q as the boundary", root[3].detail, err, ids, middle)
		}
	}
	checkLeaf := func(t *testing.T, sent []experimentSent, first, end string) {
		t.Helper()
		leaf := checkExperimentPageStatements(t, sent, first, end, "ties", "hours")
		if len(leaf) != 2 || leaf[0].status != http.StatusOK || leaf[1].status != http.StatusOK {
			t.Fatalf("want an authorized leaf at [%q, %q), got %+v", first, end, leaf)
		}
	}
	rig.proxy.refuseWhere(refuseWholeHost("a"))
	control, traced := read(t, false, "", "a", "b")
	rig.proxy.refuseWhere(nil)
	checkRefusal(t, traced["a"], 2, "other-withheld")
	checkLeaf(t, traced["a"], "", "other-withheld")
	checkLeaf(t, traced["a"], "other-withheld", "")
	checkKnown(t, control)

	t.Run("relabel-between-hosts", func(t *testing.T) {
		rig.proxy.afterSuccessfulHours(func(ctx context.Context, params url.Values) error {
			if params.Get("param_host_filter") != "a" {
				return nil
			}
			tag, err := rig.database.Pool.Exec(ctx, `update issues set labels = array_remove(labels, $2) where key = $1`, moved, label)
			if err == nil && tag.RowsAffected() != 1 {
				return fmt.Errorf("relabelled %d issues, want one", tag.RowsAffected())
			}
			return err
		})
		defer rig.proxy.afterSuccessfulHours(nil)
		defer apitest.SeedExec(t, rig.database, "restore the retained member's issue label", `update issues set labels = $2 where key = $1`, moved, []string{label})
		wire, traced := read(t, true, "", "a", "b")
		checkExperimentPageStatements(t, traced["a"], "", "", "rank", "ties", "hours")
		checkExperimentPageStatements(t, traced["b"], "", "", "rank", "ties", "hours")
		checkKnown(t, wire)
	})
	t.Run("store-refused", func(t *testing.T) {
		rig.proxy.refuseWhere(refuseWholeHost("b"))
		defer rig.proxy.refuseWhere(nil)
		wire, traced := read(t, false, "", "a", "b")
		checkRefusal(t, traced["b"], 1, "other-b")
		requireExperimentFields(t, "telemetry", experimentWireAs[experimentWire](t, wire["telemetry"]), map[string]string{"state": `"failed"`})
		const reason = "telemetry read failed: the store refuses a page of one session past its read limit: clickhouse answered 500 (exception 307)"
		checkUnknown(t, wire, reason)
	})
	t.Run("access-revoked-between-halves", func(t *testing.T) {
		rig.proxy.refuseWhere(refuseWholeHost("a"))
		defer rig.proxy.refuseWhere(nil)
		rig.proxy.afterSuccessfulHours(func(ctx context.Context, params url.Values) error {
			if params.Get("param_host_filter") == "a" && params.Get("param_end_id") == "other-withheld" {
				return revokeExperimentProject(ctx, rig)
			}
			return nil
		})
		defer rig.proxy.afterSuccessfulHours(nil)
		wire, traced := read(t, false, "", "a")
		checkRefusal(t, traced["a"], 2, "other-withheld")
		checkLeaf(t, traced["a"], "", "other-withheld")
		checkExperimentPageStatements(t, traced["a"], "other-withheld", "")
		checkExperimentActivityStatementCount(t, traced["a"], 6)
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, experimentTarget("SBX", label, query), nil, experimentLimited)
		apitest.WantStatus(t, "the revoked reader's next request", response, http.StatusNotFound)
		const reason = "1 page was withheld because the caller could no longer read the project"
		checkUnknown(t, wire, reason)
	})
}

const experimentTimesEnv = "DISPATCH_EXPERIMENT_TIMES"

// The item route's time over a day and over a week, on two fixtures. The realistic one is a week of
// 36,001 sessions, 5,143 a day, each with one tie and one hour, which a day's window reads as one
// page and a week's as four. The worst case is one page of telemetry.ExperimentPageRank sessions,
// each tied for the whole week with a row for every one of its 168 hours; it is written after the
// realistic windows are timed, so their reads do not pass over its two million rows. It reports
// the median of three warm reads of each window, with at most experimentPagesAtOnce store reads
// at once, and the pages each read took, more than the bounds where the store refused a page past
// the read limit and the page split; it checks only that each read enumerated the sessions it
// should, and fails loudly where it read none. It is a measurement of more than two million rows,
// so it runs where experimentTimesEnv is 1 alone.
//
//nolint:paralleltest // it starts the event store (telemetrytest.Start), which on the servers the environment names drops the store another test of them holds, and otherwise starts a ClickHouse.
func TestTheExperimentRouteTimesADayAndAWeek(t *testing.T) {
	if os.Getenv(experimentTimesEnv) != "1" {
		t.Skipf("set %s=1 to time the experiment route on its fixtures, a minute of wall clock over two million rows", experimentTimesEnv)
	}
	rig := newExperimentRig(t, "SBX", "WST")
	const days, perDay = 7, 5143
	weekStart := experimentDay.Add(-(days - 1) * 24 * time.Hour)
	weekEnd := weekStart.Add(days * 24 * time.Hour)
	week := experimenttest.Hour{
		OpenMS:    3_600_000,
		States:    []experimenttest.StateTime{{State: "model", MS: 1_200_000}, {State: "tool_work", MS: 900_000}, {State: "message_wait", MS: 600_000}},
		Tools:     []experimenttest.ToolTime{{Class: "bash", MS: 700_000, Starts: 12}, {Class: "edit", MS: 200_000, Starts: 4}},
		PricedUSD: new(0.75), ModelCalls: 40, SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1,
	}
	type window struct {
		fixture, project, label, name string
		from, to                      time.Time
		sessions, hours               int64
		read                          int
	}
	measure := func(window window) {
		t.Run(window.fixture+" "+window.name, func(t *testing.T) {
			target := experimentTarget(window.project, window.label, experimentWindow(window.from, window.to))
			var times []time.Duration
			pages := 0
			for run := range 4 {
				started := time.Now()
				response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
				took := time.Since(started)
				apitest.WantStatus(t, window.name, response, http.StatusOK)
				answer := apitest.DecodeBody[api.ExperimentActivityReadForTest](t, response)
				requireConfigured(t, window.name, answer.Telemetry)
				if experimentN(answer.Total.Sessions) != window.sessions || experimentN(answer.Total.Hours) != window.hours || answer.Pages.Read < window.read {
					t.Fatalf("read %d sessions and %d hours over %d pages, want %d and %d over %d or more", experimentN(answer.Total.Sessions), experimentN(answer.Total.Hours),
						answer.Pages.Read, window.sessions, window.hours, window.read)
				}
				pages = answer.Pages.Read
				if run > 0 {
					times = append(times, took)
				}
			}
			sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
			t.Logf("%s, %s: %d sessions, %d hours, over %d bound pages read as %d, %d store reads at once: median %s of %v", window.fixture, window.name,
				window.sessions, window.hours, window.read, pages, api.ExperimentPagesAtOnceForTest, times[len(times)/2].Round(time.Millisecond), times)
		})
	}
	realistic := experimentIssue(t, rig.handler, "SBX", "experiment:realistic")
	for day := range days {
		start := weekStart.Add(time.Duration(day)*24*time.Hour + time.Hour)
		ended := start.Add(2 * time.Hour)
		hour := week
		hour.Host, hour.HourUTC, hour.PublishedAt = fmt.Sprintf("h%d", day%3), start, ended
		experimenttest.WriteSessions(t, rig.events, experimenttest.Fill{
			Count: perDay, Digits: 5, Prefix: fmt.Sprintf("d%d-", day),
			Tie: experimenttest.Tie{
				IssueKey: realistic, Host: hour.Host, WorkerRole: []string{"architect", "implementer", "reviewer"}[day%3],
				FoundBy: "cwd", StartedAt: start, EndedAt: &ended, Version: 1,
				Periods: []experimenttest.Period{{FromMS: start.UnixMilli(), ToMS: ended.UnixMilli()}},
			},
			Hour: hour,
		})
	}
	measure(window{"realistic", "SBX", "experiment:realistic", "24 hours", experimentDay, experimentDay.Add(24 * time.Hour), perDay, perDay, 1})
	measure(window{"realistic", "SBX", "experiment:realistic", "7 days", weekStart, weekEnd, days * perDay, days * perDay, 4})
	worst := experimentIssue(t, rig.handler, "WST", "experiment:worst")
	hour := week
	hour.Host, hour.HourUTC, hour.PublishedAt = "hw", weekStart, weekEnd
	experimenttest.WriteSessions(t, rig.events, experimenttest.Fill{
		Count: telemetry.ExperimentPageRank, Digits: 5, Prefix: "w-", Hours: days * 24,
		Tie: experimenttest.Tie{
			IssueKey: worst, Host: "hw", WorkerRole: "implementer", FoundBy: "cwd", StartedAt: weekStart, EndedAt: &weekEnd, Version: 1,
			Periods: []experimenttest.Period{{FromMS: weekStart.UnixMilli(), ToMS: weekEnd.UnixMilli()}},
		},
		Hour: hour,
	})
	measure(window{"worst case", "WST", "experiment:worst", "24 hours", experimentDay, experimentDay.Add(24 * time.Hour),
		telemetry.ExperimentPageRank, telemetry.ExperimentPageRank * 24, 1})
	measure(window{"worst case", "WST", "experiment:worst", "7 days", weekStart, weekEnd,
		telemetry.ExperimentPageRank, telemetry.ExperimentPageRank * days * 24, 1})
}
