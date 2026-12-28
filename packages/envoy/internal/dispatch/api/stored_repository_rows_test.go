package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
)

// storedRowsLogins are the readers who sign in, by their logins.
var storedRowsLogins = map[storedrowstest.Reader]string{
	storedrowstest.MemberOfHidden:  "stored-member@example.com",
	storedrowstest.Outsider:        "stored-outsider@example.com",
	storedrowstest.LimitedInOpen:   "stored-limited-open@example.com",
	storedrowstest.LimitedInHidden: "stored-limited-hidden@example.com",
}

type storedRowsFixture struct {
	drive  *driveWorld
	world  *storedrowstest.World
	public bool
}

type storedRowsRequest struct {
	method, target string
	body           any
	etag           string
	// project is the one whose issues the body names. A reader who does not see it gets no row.
	project string
}

func newStoredRowsFixture(t *testing.T) *storedRowsFixture {
	t.Helper()
	f := &storedRowsFixture{drive: newDriveWorld(t)}
	world, err := storedrowstest.Seed(t.Context(), f.drive.raw.Pool, storedrowstest.Shares...)
	if err != nil {
		t.Fatal(err)
	}
	f.world = world
	// The server learns of a private project from the write that its own routes make.
	f.setVisibility(t, model.ProjectPublic)
	f.setVisibility(t, model.ProjectPrivate)
	for reader, member := range map[storedrowstest.Reader]struct{ kind, project string }{
		storedrowstest.MemberOfHidden:  {"full", storedrowstest.Hidden},
		storedrowstest.Outsider:        {"full", ""},
		storedrowstest.LimitedInOpen:   {"restricted", storedrowstest.Open},
		storedrowstest.LimitedInHidden: {"restricted", storedrowstest.Hidden},
	} {
		seedMember(t, f.drive.raw, f.drive.rig.deps, storedRowsLogins[reader], member.kind, member.project)
	}
	ofPerson := personScopedTokenAnswer(f.drive.caller.jkt)
	ofPerson.Person, ofPerson.Session = storedRowsLogins[storedrowstest.Outsider], "ses_570ed0070001"
	listing, plain := liveJobPublicToken(f.drive.caller.jkt, storedrowstest.Hidden), liveJobPublicToken(f.drive.caller.jkt)
	listing.Session, plain.Session = "ses_570ed0070002", "ses_570ed0070003"
	f.drive.rig.broker.Says(storedRowsToken(storedrowstest.OutsidersAgent), ofPerson)
	f.drive.rig.broker.Says(storedRowsToken(storedrowstest.AgentWithHidden), listing)
	f.drive.rig.broker.Says(storedRowsToken(storedrowstest.AgentWithNone), plain)
	return f
}

func storedRowsToken(reader storedrowstest.Reader) string {
	return "the-stored-rows-token-of-" + strings.ReplaceAll(string(reader), " ", "-")
}

func (f *storedRowsFixture) request(t *testing.T, reader storedrowstest.Reader, sent storedRowsRequest) *http.Request {
	t.Helper()
	var request *http.Request
	switch login := storedRowsLogins[reader]; {
	case login != "":
		request = newDispatchRequest(t, sent.method, sent.target, sent.body, login)
	case reader == storedrowstest.SharedToken:
		request = brokerRequest(t, sent.method, sent.target, sent.body, "Bearer agent-token", "")
	case reader == storedrowstest.NoViewer:
		request = brokerRequest(t, sent.method, sent.target, sent.body, "", "")
	default:
		request = f.drive.caller.presenting(t, sent.method, sent.target, storedRowsToken(reader), sent.body)
	}
	if sent.etag != "" {
		request.Header.Set("If-None-Match", sent.etag)
	}
	return request
}

func (f *storedRowsFixture) send(t *testing.T, reader storedrowstest.Reader, sent storedRowsRequest) *httptest.ResponseRecorder {
	t.Helper()
	return f.drive.rig.serve(f.request(t, reader, sent))
}

func (f *storedRowsFixture) setVisibility(t *testing.T, visibility string) {
	t.Helper()
	accessWrite(t, f.drive.raw, "make HUSH "+visibility, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, f.drive.rig.deps.Events, storedrowstest.Hidden, visibility, model.Actor{Kind: "user", ID: "carol"}, noWaitRestriction)
		return err
	})
}

var storedRowsNumber = regexp.MustCompile(`7771\d{4}`)

func storedRowsNumbers(text string) []int {
	var numbers []int
	for _, found := range storedRowsNumber.FindAllString(text, -1) {
		number, _ := strconv.Atoi(found)
		numbers = append(numbers, number)
	}
	slices.Sort(numbers)
	return slices.Compact(numbers)
}

// storedRowsDrive is a request that answers from stored rows of repositories.
type storedRowsDrive struct {
	route    string
	requests []storedRowsRequest
	// member is the one member of the answer that Dispatch makes from those rows, where the rest holds what somebody typed.
	member string
	// gets are the subjects that reader's whole answer to a request is made from. Without it, they are the ones that the
	// member of HUSH gets and that the cases give reader.
	gets func(f *storedRowsFixture, world *storedrowstest.World, reader storedrowstest.Reader, sent storedRowsRequest) []int
	// read is what gets compares, where that is not each number of the answer.
	read func(t *testing.T, body string) []int
	// empty says that no reader of the list is answered.
	empty bool
}

func storedRowsReads(route string, targets ...string) storedRowsDrive {
	drive := storedRowsDrive{route: http.MethodGet + " " + route}
	for _, target := range targets {
		drive.requests = append(drive.requests, storedRowsRequest{method: http.MethodGet, target: target})
	}
	return drive
}

var (
	storedRowsRepositories = []string{
		storedrowstest.ClosedRepo, storedrowstest.SharedRepo, storedrowstest.OpenedRepo, storedrowstest.FreeRepo, storedrowstest.OldName, storedrowstest.NewName,
		"acme/named-by-default", "acme/opened-by-issue",
	}
	storedRowsIssues = []string{"OPEN-1", "OPEN-2", "OPEN-3", "OPEN-4", "HUSH-1", "HUSH-2", "HUSH-3", "HUSH-4"}
)

func storedRowsProject(issue string) string {
	project, _, _ := strings.Cut(issue, "-")
	return project
}

func (f *storedRowsFixture) sees(reader storedrowstest.Reader, project string) bool {
	sight, viewer := storedrowstest.SightOf(reader, f.public)
	return viewer && slices.Contains(sight.Projects, project)
}

// currentDeploysOf are the newest deploys of each program of the repository that a request names.
func currentDeploysOf(f *storedRowsFixture, world *storedrowstest.World, reader storedrowstest.Reader, sent storedRowsRequest) []int {
	if sight, viewer := storedrowstest.SightOf(reader, f.public); !viewer || !sight.Open {
		return nil
	}
	target, _ := url.Parse(sent.target)
	newest := map[string]int{}
	for _, number := range world.Held("deploys") {
		subject := world.Subject(number)
		if subject.Repo == target.Query().Get("repo") && world.Gets(reader, "deploys", subject, f.public) {
			newest[subject.Program] = max(newest[subject.Program], number)
		}
	}
	return slices.Sorted(maps.Values(newest))
}

func storedRowsIssueOf(sent storedRowsRequest) string {
	_, rest, _ := strings.Cut(sent.target, "/issues/")
	key, _, _ := strings.Cut(rest, "/")
	key, _, _ = strings.Cut(key, "?")
	return key
}

func creditedPullRequests(f *storedRowsFixture, world *storedrowstest.World, reader storedrowstest.Reader, sent storedRowsRequest) (credited []int) {
	issue := storedRowsIssueOf(sent)
	if !f.sees(reader, storedRowsProject(issue)) {
		return nil
	}
	for _, number := range world.Held("pull_request_heads") {
		if subject := world.Subject(number); subject.Issue == issue && world.Gets(reader, "pull_request_heads", subject, f.public) {
			credited = append(credited, number)
		}
	}
	return credited
}

// storedRowsDrives are the requests of every route that reads the relations, but for the reports in storedRowsReports.
func storedRowsDrives() []storedRowsDrive {
	each := func(path string, values []string) (targets []string) {
		for _, value := range values {
			targets = append(targets, strings.ReplaceAll(path, "$", value))
		}
		return targets
	}
	var drives []storedRowsDrive
	for _, version := range []string{"/api/v1", "/api/v2"} {
		deploys := storedRowsReads(version+"/deploys", each(version+"/deploys?limit=200&repo=$", storedRowsRepositories)...)
		if version == "/api/v1" {
			deploys = storedRowsReads(version+"/deploys", each(version+"/deploys?repo=$", storedRowsRepositories)...)
		}
		deploys.gets = currentDeploysOf
		issue := storedRowsReads(version+"/issues/{key}", each(version+"/issues/$", storedRowsIssues)...)
		issue.member = "pull_request"
		rank := storedRowsDrive{route: "POST " + version + "/delivery-rank"}
		for _, project := range []string{storedrowstest.Open, storedrowstest.Hidden} {
			rank.requests = append(rank.requests, storedRowsRequest{
				method: http.MethodPost, target: version + "/delivery-rank", project: project,
				body: deliveryRankOrderRequest{Issues: []string{project + "-1", project + "-2", project + "-3", project + "-4"}},
			})
		}
		log := storedRowsReads(version+"/issues/{key}/events", version+"/issues/"+storedrowstest.OpenIssue+"/events?limit=200")
		log.gets, log.read = copiedEventsOfIssue, copiedEventNumbers
		drives = append(drives, deploys, issue, rank, log)
	}
	pulls := storedRowsReads("/api/v2/issues/{key}/pull-requests", each("/api/v2/issues/$/pull-requests?limit=200", storedRowsIssues)...)
	pulls.gets = creditedPullRequests
	results := storedRowsReads("/api/v1/issues/{key}/results", "/api/v1/issues/OPEN-2/results")
	checks := storedRowsReads("/api/v2/issues/{key}/checks", "/api/v2/issues/OPEN-2/checks")
	covered := storedRowsReads("/api/v2/covered-repositories", "/api/v2/covered-repositories?limit=200")
	repositories := storedRowsReads("/api/v2/access/projects/{key}/repositories", "/api/v2/access/projects/OPEN/repositories", "/api/v2/access/projects/HUSH/repositories")
	coveredBefore := storedRowsReads("/api/v1/covered-repositories", "/api/v1/covered-repositories?limit=200")
	covered.empty, coveredBefore.empty, repositories.empty = true, true, true
	return append(drives, pulls, results, checks, covered, coveredBefore, repositories)
}

// storedRowsReports are the routes whose own privacy proof is another check's, so that only their raw rows are proved.
var storedRowsReports = []string{
	"GET /api/v2/merge-bot/groups", "GET /api/v2/merge-bot/journal", "GET /api/v2/merge-bot/shadow", "GET /api/v2/merge-bot/staging",
	"GET /api/v2/merge-bot/tree-checks", "GET /api/v2/merge-window/labels", "GET /api/v2/merge-window/decisions",
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail", "GET /api/v2/repositories/{owner}/{repo}/forward-merge",
}

// storedRowsDrivenApart are the routes that testStoredRowsDryRuns drives.
var storedRowsDrivenApart = []string{"POST /api/v1/issues/{key}/results/dry-run", "POST /api/v2/issues/{key}/results/dry-run"}

// storedRowsEventReads are the routes of events that storedRowsDrives does not hold, each with what reads it.
var storedRowsEventReads = map[string]func(t *testing.T, f *storedRowsFixture, path string){
	"/api/v1/events/log":   requireStoredRowsEventLog,
	"/api/v2/events":       requireStoredRowsEventLog,
	"/api/v2/events/pages": requireStoredRowsEventPages,
}

// storedRowsOtherEvents are the routes of the events of a project's document and of a run, none of which copies a row about a
// repository.
var storedRowsOtherEvents = []string{"/api/v1/artifacts/{id}/events", "/api/v2/artifacts/{id}/events", "/api/v2/going-runs/{id}/events"}

// storedRowsOtherComputations are the requests, beside the driven ones, that compute an answer and store nothing. None reads a
// relation of the world but the carry of a result, which TestResultCarriesRequireAnAdmittedSharedPullRequest drives.
var storedRowsOtherComputations = []string{
	"/issues/{key}/result-carries/dry-run", "/machine-login-lookups", "/markdown-file-round-trips", "/markdown-round-trips",
	"/projects/{key}/delivery-rank", "/projects/{key}/legion-outages", "/projects/{key}/related-searches",
}

type storedRowsEvent struct {
	ID      int64           `json:"id"`
	Seq     int             `json:"seq"`
	Type    string          `json:"type"`
	Project string          `json:"project"`
	Payload json.RawMessage `json:"payload"`
}

// place is the storedrowstest place of a copied event, and number the subject that it copies.
func (e storedRowsEvent) place(t *testing.T) (place string, number int) {
	t.Helper()
	if !slices.Contains(storedrowstest.CopiedEventTypes, e.Type) {
		return "", 0
	}
	var payload struct {
		Commit string `json:"commit"`
		Group  string `json:"group"`
		Pass   int    `json:"pass"`
		Number int    `json:"number"`
	}
	if err := json.Unmarshal(e.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{e.Project, storedrowstest.OpenIssue} {
		if slices.Contains(storedrowstest.EventPlaces(), e.Type+" on "+owner) {
			place = e.Type + " on " + owner
			break
		}
	}
	named := storedRowsNumbers(fmt.Sprintf("%s %s %d %d", payload.Commit, payload.Group, payload.Pass, payload.Number))
	if len(named) != 1 {
		t.Fatalf("event %d of type %s is about %v, want one row: %s", e.ID, e.Type, named, e.Payload)
	}
	return place, named[0]
}

func storedRowsEventsOf(t *testing.T, body string) []storedRowsEvent {
	t.Helper()
	var page struct{ Items []storedRowsEvent }
	if strings.HasPrefix(body, "[") {
		if err := json.Unmarshal([]byte(body), &page.Items); err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatal(err)
	}
	return page.Items
}

// eventKey tells the events of one subject apart by their place in the sorted list of places.
func eventKey(place string, number int) int {
	return slices.Index(storedrowstest.EventPlaces(), place)*1_000_000_000 + number
}

func eventKeyName(world *storedrowstest.World, key int) string {
	number := key % 1_000_000_000
	return storedrowstest.EventPlaces()[key/1_000_000_000] + " about " + storedRowsName(world, number)
}

func copiedEventNumbers(t *testing.T, body string) []int {
	t.Helper()
	var keys []int
	for _, event := range storedRowsEventsOf(t, body) {
		if place, number := event.place(t); place != "" {
			keys = append(keys, eventKey(place, number))
		}
	}
	slices.Sort(keys)
	return keys
}

func copiedEvents(f *storedRowsFixture, world *storedrowstest.World, reader storedrowstest.Reader, on func(place string) bool) (keys []int) {
	for _, place := range storedrowstest.EventPlaces() {
		if place == storedrowstest.CheckStates || place == storedrowstest.Steps || !on(place) {
			continue
		}
		for _, number := range world.Held(place) {
			if world.Gets(reader, place, world.Subject(number), f.public) {
				keys = append(keys, eventKey(place, number))
			}
		}
	}
	slices.Sort(keys)
	return keys
}

func copiedEventsOfIssue(f *storedRowsFixture, world *storedrowstest.World, reader storedrowstest.Reader, _ storedRowsRequest) []int {
	return copiedEvents(f, world, reader, func(place string) bool { return strings.HasSuffix(place, " on "+storedrowstest.OpenIssue) })
}

func storedRowsName(world *storedrowstest.World, number int) string {
	subject := world.Subject(number)
	if subject == nil {
		return fmt.Sprintf("%d, a number that is only linked or cited", number)
	}
	return fmt.Sprintf("%d in %s, %s", number, subject.Repo, subject.Kind)
}

// storedRowsAnswer is what a reader was answered to one request.
type storedRowsAnswer struct {
	status int
	body   string
	etag   string
}

func storedRowsPart(t *testing.T, drive storedRowsDrive, answer storedRowsAnswer) string {
	t.Helper()
	if drive.member == "" || answer.status != http.StatusOK {
		return answer.body
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(answer.body), &members); err != nil {
		t.Fatal(err)
	}
	return string(members[drive.member])
}

// problems are the rows that an answer to reader names against the cases of world, and the ones that it leaves out.
// ofMember is the answer of the member of HUSH.
func (f *storedRowsFixture) problems(
	t *testing.T, world *storedrowstest.World, reader storedrowstest.Reader, drive storedRowsDrive, sent storedRowsRequest, answer, ofMember storedRowsAnswer,
) (problems []string) {
	t.Helper()
	where := fmt.Sprintf("%s %s as %s (%d)", sent.method, sent.target, reader, answer.status)
	if sent.project != "" {
		where = "for issues of " + sent.project + ", " + where
	}
	unseen := sent.project != "" && !f.sees(reader, sent.project)
	part := storedRowsPart(t, drive, answer)
	named := storedRowsNumbers(part)
	for _, number := range named {
		if subject := world.Subject(number); subject == nil || !world.Reads(reader, subject, f.public) {
			problems = append(problems, where+" names "+storedRowsName(world, number))
		}
	}
	if !f.sees(reader, storedrowstest.Hidden) && !strings.Contains(sent.target+sent.project, storedrowstest.Hidden) && strings.Contains(part, storedrowstest.Hidden) {
		problems = append(problems, where+" names HUSH: "+part)
	}
	var want []int
	switch {
	case drive.gets != nil:
		want = drive.gets(f, world, reader, sent)
	case drive.empty || unseen || answer.status != http.StatusOK:
	default:
		for _, number := range storedRowsNumbers(storedRowsPart(t, drive, ofMember)) {
			if subject := world.Subject(number); subject != nil && world.Reads(reader, subject, f.public) {
				want = append(want, number)
			}
		}
	}
	name := func(number int) string { return storedRowsName(world, number) }
	if drive.read != nil && answer.status == http.StatusOK {
		named, name = drive.read(t, answer.body), func(key int) string { return eventKeyName(world, key) }
	}
	for _, number := range want {
		if !slices.Contains(named, number) {
			problems = append(problems, where+" leaves out "+name(number))
		}
	}
	if drive.gets != nil || unseen {
		for _, number := range named {
			if !slices.Contains(want, number) {
				problems = append(problems, where+" holds "+name(number))
			}
		}
	}
	return problems
}

func (f *storedRowsFixture) answer(t *testing.T, reader storedrowstest.Reader, sent storedRowsRequest) storedRowsAnswer {
	t.Helper()
	response := f.send(t, reader, sent)
	return storedRowsAnswer{status: response.Code, body: response.Body.String(), etag: response.Header().Get("ETag")}
}

// readsAll sends each request of drives as each reader, and compares the answers with the cases of world.
func (f *storedRowsFixture) readsAll(t *testing.T, world *storedrowstest.World, drives []storedRowsDrive, readers []storedrowstest.Reader) {
	t.Helper()
	t.Run("routes", func(t *testing.T) {
		for _, drive := range drives {
			t.Run(drive.route, func(t *testing.T) {
				t.Parallel()
				f.readsRoute(t, world, drive, readers)
			})
		}
	})
}

func (f *storedRowsFixture) readsRoute(t *testing.T, world *storedrowstest.World, drive storedRowsDrive, readers []storedrowstest.Reader) {
	t.Helper()
	answered := drive.empty
	for _, sent := range drive.requests {
		ofMember := f.answer(t, storedrowstest.MemberOfHidden, sent)
		answered = answered || len(storedRowsNumbers(storedRowsPart(t, drive, ofMember))) != 0
		for _, reader := range readers {
			answer := ofMember
			if reader != storedrowstest.MemberOfHidden {
				answer = f.answer(t, reader, sent)
			}
			switch {
			case reader == storedrowstest.NoViewer && answer.status != http.StatusUnauthorized:
				t.Errorf("%s without a credential answers %d, want 401", sent.target, answer.status)
			case drive.empty && answer.status == http.StatusOK:
				t.Errorf("%s answers %s, want a refusal: %.300s", sent.target, reader, answer.body)
			}
			for _, problem := range f.problems(t, world, reader, drive, sent, answer, ofMember) {
				t.Error(problem)
			}
		}
	}
	if !answered && !strings.HasSuffix(drive.route, "/api/v2/issues/{key}") {
		t.Errorf("no answer of %s to the member of HUSH names a stored row, so the drive proves nothing", drive.route)
	}
}

// testStoredRowsDryRuns holds the dry run of a result at the head of a pull request that a reader does not get to the answer
// for a commit that Dispatch does not know.
func testStoredRowsDryRuns(t *testing.T, f *storedRowsFixture) {
	unknown := fmt.Sprintf("%040d", 9)
	for _, version := range []string{"v1", "v2"} {
		dryRun := func(reader storedrowstest.Reader, commit string) string {
			t.Helper()
			answer := f.answer(t, reader, storedRowsRequest{
				method: http.MethodPost, target: "/api/" + version + "/issues/OPEN-2/results/dry-run", body: resultBody("unit", "pass", commit, nil),
			})
			return fmt.Sprintf("%d %s", answer.status, strings.ReplaceAll(answer.body, commit, "the commit"))
		}
		hidden, told := 0, false
		for _, number := range f.world.Held("pull_request_heads") {
			subject := f.world.Subject(number)
			if subject.Issue != "OPEN-2" || f.world.Reads(storedrowstest.Outsider, subject, false) {
				continue
			}
			hidden++
			told = told || dryRun(storedrowstest.MemberOfHidden, subject.Commit) != dryRun(storedrowstest.MemberOfHidden, unknown)
			for _, reader := range []storedrowstest.Reader{storedrowstest.Outsider, storedrowstest.OutsidersAgent, storedrowstest.LimitedInOpen} {
				if got, want := dryRun(reader, subject.Commit), dryRun(reader, unknown); got != want {
					t.Errorf("a dry run on %s at the head of %s answers %s\n%s\nwant the answer for an unknown commit\n%s", version, storedRowsName(f.world, number), reader, got, want)
				}
			}
		}
		if hidden == 0 || !told {
			t.Errorf("on %s %d pull requests of OPEN-2 are hidden from the outsider, and the member of HUSH is told of one: %t", version, hidden, told)
		}
	}
}

// storedRowsSenders is how many of the declared reads are sent at once.
const storedRowsSenders = 8

var storedRowsRelationRead = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:only\s+)?(?:public\.)?(` + strings.Join(append(storedrowstest.Relations(),
	"ci_repair_needs", "merge_window_current_file_lists", "pull_request_serving_window_checks"), "|") + `)\b`)

// requireEveryReadHasItsDrive sends every declared read that storedRowsDrives does not hold, and fails on one that reads a
// relation of the world, and on a computation that nothing here names.
func requireEveryReadHasItsDrive(t *testing.T, f *storedRowsFixture) {
	driven := append(slices.Clone(storedRowsReports), storedRowsDrivenApart...)
	for path := range storedRowsEventReads {
		driven = append(driven, http.MethodGet+" "+path)
	}
	for _, drive := range storedRowsDrives() {
		driven = append(driven, drive.route)
	}
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		if slices.Contains(driven, name) {
			continue
		}
		computes := cmp.Or(route.Successor.Pattern, strings.TrimPrefix(route.Pattern, "/api/v2"))
		if route.Method != http.MethodGet && route.storesNothing && !slices.Contains(storedRowsOtherComputations, computes) {
			t.Errorf("%s computes an answer, and neither storedRowsDrives nor storedRowsOtherComputations holds it", name)
		}
		if route.Method == http.MethodGet && slices.Contains(strings.Split(route.Pattern, "/"), "events") && !slices.Contains(storedRowsOtherEvents, route.Pattern) {
			t.Errorf("%s answers events, and neither storedRowsEventReads nor storedRowsOtherEvents holds it", name)
		}
	}
	rows, drives := drivenRows(t, readWritesNothing)
	rows = slices.DeleteFunc(rows, func(name string) bool { return slices.Contains(driven, name) })
	targets := map[string]string{}
	for _, name := range rows {
		targets[name] = f.drive.fill(t, drives[name].target)
	}
	readsOf := func(names ...string) (reads []string) {
		f.drive.tracer.settle(t, "before "+names[0])
		statements := f.drive.tracer.window(t, names[0], 0, func() {
			var sending sync.WaitGroup
			for part := range slices.Chunk(names, len(names)/storedRowsSenders+1) {
				sending.Go(func() {
					for _, name := range part {
						f.drive.rig.serve(drivenRequest(newDispatchRequest(t, http.MethodGet, targets[name], nil, drivePerson)))
					}
				})
			}
			sending.Wait()
		})
		for _, statement := range statements {
			if read := storedRowsRelationRead.FindStringSubmatch(statement.sql); read != nil && statement.marked {
				reads = append(reads, read[1]+": "+oneLine(statement.sql))
			}
		}
		return reads
	}
	if len(readsOf(rows...)) == 0 {
		return
	}
	for _, name := range rows {
		for _, read := range readsOf(name) {
			t.Errorf("storedRowsDrives holds no request of %s, which reads %s", name, read)
		}
	}
	if !t.Failed() {
		t.Error("the declared reads together read a relation of the world, and none does alone")
	}
}

func TestStoredRepositoryRowsReadAsTheirCasesSay(t *testing.T) {
	t.Parallel()
	requireRelationshipSnapshotDatabase(t)
	f := newStoredRowsFixture(t)
	t.Run("every route that reads the rows is driven", func(t *testing.T) { requireEveryReadHasItsDrive(t, f) })
	uploadDocument(t, f.drive.rig.handler, "/api/v1/issues/OPEN-2", "verification.md", ciCheckBlock("unit", ciCheckKept))

	t.Run("each credential has the sight of its reader", func(t *testing.T) {
		for _, reader := range storedrowstest.Readers {
			want, viewer := storedrowstest.SightOf(reader, false)
			if !viewer {
				continue
			}
			actor, _, err := f.drive.rig.served.optionalActor(f.request(t, reader, storedRowsRequest{method: http.MethodGet, target: "/api/v2/me"}))
			if err != nil {
				t.Fatalf("%s: %v", reader, err)
			}
			got, err := access.Resolve(t.Context(), f.drive.raw.Pool, actor)
			if err != nil {
				t.Fatalf("%s: %v", reader, err)
			}
			sees := slices.DeleteFunc(slices.Clone(got.Sees), func(key string) bool { return key != storedrowstest.Hidden && key != storedrowstest.Open })
			if !slices.Equal(sees, want.Projects) || got.EveryProject != want.EveryProject || got.Open != want.Open {
				t.Errorf("%s sees %v, every project %t, open %t, want %+v", reader, sees, got.EveryProject, got.Open, want)
			}
		}
	})
	drives := storedRowsDrives()
	t.Run("with HUSH private", func(t *testing.T) {
		f.readsAll(t, f.world, drives, storedrowstest.Readers)
		t.Run("events", func(t *testing.T) { testStoredRowsEvents(t, f) })
		t.Run("events over the socket", func(t *testing.T) { testStoredRowsSocketEvents(t, f) })
		t.Run("live views", func(t *testing.T) { testStoredRowsLiveViews(t, f) })
		t.Run("dry runs of a result", func(t *testing.T) { testStoredRowsDryRuns(t, f) })
		t.Run("covered repositories", func(t *testing.T) { testStoredRowsCoveredRepositories(t, f) })
		t.Run("an agent whose list is not read loses the rows of HUSH", func(t *testing.T) {
			deploys := drives[0]
			sent := storedRowsRequest{method: http.MethodGet, target: "/api/v1/deploys?repo=" + storedrowstest.ClosedRepo}
			unlisted, ofMember := f.answer(t, storedrowstest.AgentWithNone, sent), f.answer(t, storedrowstest.MemberOfHidden, sent)
			lost := " leaves out " + storedRowsName(f.world, f.world.Of(storedrowstest.ClosedRepo, storedrowstest.NoPullRequest).Number)
			problems := f.problems(t, f.world, storedrowstest.AgentWithHidden, deploys, sent, unlisted, ofMember)
			if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasSuffix(problem, lost) }) {
				t.Errorf("the check finds %q, want one that%s", problems, lost)
			}
		})
	})
	t.Run("each change is followed", func(t *testing.T) { testStoredRowsAreFollowed(t, f) })
	t.Run("with every project public", func(t *testing.T) {
		f.setVisibility(t, model.ProjectPublic)
		f.public = true
		f.readsAll(t, f.world, drives, storedrowstest.Readers)
		t.Run("events", func(t *testing.T) { testStoredRowsEvents(t, f) })
		t.Run("events over the socket", func(t *testing.T) { testStoredRowsSocketEvents(t, f) })
		t.Run("covered repositories", func(t *testing.T) { testStoredRowsCoveredRepositories(t, f) })
	})
	t.Run("a deploy is written where the lookup closes no repository", testDeployWhereNothingIsClosed)
}

// testDeployWhereNothingIsClosed is the control of TestDeployPostRefusesClosedRepositoryBeforeReadingDeploysOrGitHub.
func testDeployWhereNothingIsClosed(t *testing.T) {
	rig := newDeployReplayRig(t)
	seedExec(t, rig.database, "name the closed repository on the hidden issue", `update issues set repo = $1 where key = $2`, closedDeployRepo, rig.hidden)
	rig.makePrivate(t, "ITEMHIDE")
	body := map[string]any{"repo": closedDeployRepo, "program": "unused", "commit": strings.Repeat("d", 40)}
	post := func(what string, status int) (wrote bool) {
		t.Helper()
		before := rig.stored(t).rows
		wantStatus(t, what, dispatchRequest(t, rig.served, http.MethodPost, "/api/v2/deploys", body, accessFull), status)
		return rig.stored(t).rows != before
	}
	if post("record a deploy in a closed repository", http.StatusConflict) {
		t.Error("the refused deploy is written")
	}
	seedExec(t, rig.database, "close no repository", `create or replace function public.dispatch_viewer_closed_repositories() returns text[]
		language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$ select '{}'::text[] $$`)
	if !post("record a deploy where the lookup closes no repository", http.StatusCreated) {
		t.Error("the taken deploy is not written")
	}
}

// eventLogBounds are the ids of the world's own events in the log.
func (f *storedRowsFixture) eventLogBounds(t *testing.T) (first, last int64) {
	t.Helper()
	if err := f.drive.raw.Pool.QueryRow(t.Context(), `select min(id), max(id) from events where project_key = any(array['OPEN', 'HUSH']) or issue_key like any(array['OPEN-%', 'HUSH-%'])`).
		Scan(&first, &last); err != nil {
		t.Fatal(err)
	}
	return first, last
}

func requireStoredRowsEvents(t *testing.T, f *storedRowsFixture, where string, reader storedrowstest.Reader, body string) {
	t.Helper()
	got, want := copiedEventNumbers(t, body), copiedEvents(f, f.world, reader, func(string) bool { return true })
	for _, key := range want {
		if !slices.Contains(got, key) {
			t.Errorf("%s leaves out for %s the %s", where, reader, eventKeyName(f.world, key))
		}
	}
	for _, key := range got {
		if !slices.Contains(want, key) {
			t.Errorf("%s holds for %s the %s", where, reader, eventKeyName(f.world, key))
		}
	}
	for _, event := range storedRowsEventsOf(t, body) {
		if place, _ := event.place(t); place != "" {
			for _, number := range storedRowsNumbers(string(event.Payload)) {
				if subject := f.world.Subject(number); subject != nil && !f.world.Reads(reader, subject, f.public) {
					t.Errorf("%s names for %s, in a %s, %s", where, reader, event.Type, storedRowsName(f.world, number))
				}
			}
		}
	}
}

// requireNamedBeside holds an event of OPEN that stays readable to the pull requests that reader gets.
func requireNamedBeside(t *testing.T, f *storedRowsFixture, where, kind string, reader storedrowstest.Reader, body string) {
	t.Helper()
	events := slices.DeleteFunc(storedRowsEventsOf(t, body), func(event storedRowsEvent) bool { return event.Type != kind || event.Project != storedrowstest.Open })
	if held, want := len(events) != 0, f.sees(reader, storedrowstest.Open); held != want {
		t.Errorf("%s holds a %s of OPEN for %s: %t, want %t", where, kind, reader, held, want)
	}
	beside := f.world.Of(storedrowstest.SharedRepo, storedrowstest.NamesHiddenBeside)
	for _, event := range events {
		named := storedRowsNumbers(string(event.Payload))
		for _, number := range beside.Members {
			gets := f.world.Reads(reader, f.world.Subject(number), f.public)
			if slices.Contains(named, number) && !gets {
				t.Errorf("%s names for %s, in a %s of OPEN, %s: eventPullRequests must read the pull request of this type and the sent payload must leave it out", where, reader, kind, storedRowsName(f.world, number))
			}
			if kind == model.CheckStateChangedEventType && gets && !slices.Contains(named, number) {
				t.Errorf("%s leaves out for %s, of a %s of OPEN, %s", where, reader, kind, storedRowsName(f.world, number))
			}
		}
	}
}

func testStoredRowsEvents(t *testing.T, f *storedRowsFixture) {
	for path, read := range storedRowsEventReads {
		t.Run(path, func(t *testing.T) { read(t, f, path) })
	}
}

// requireStoredRowsEventLog compares a log of every owner's events with what each reader gets.
func requireStoredRowsEventLog(t *testing.T, f *storedRowsFixture, path string) {
	t.Helper()
	first, last := f.eventLogBounds(t)
	sent := storedRowsRequest{method: http.MethodGet, target: fmt.Sprintf("%s?limit=1000&after=%d", path, first-1)}
	awaitHorizonRead(t, f.drive.raw, sent.target, func() string { return f.answer(t, storedrowstest.MemberOfHidden, sent).body }, func(body string) bool {
		return slices.ContainsFunc(storedRowsEventsOf(t, body), func(event storedRowsEvent) bool { return event.ID == last })
	}, func(body string) string { return fmt.Sprintf("%d bytes", len(body)) })
	for _, reader := range storedrowstest.Readers {
		answer := f.answer(t, reader, sent)
		if reader == storedrowstest.NoViewer {
			if answer.status != http.StatusUnauthorized {
				t.Errorf("%s without a credential answers %d, want 401", path, answer.status)
			}
			continue
		}
		if answer.status != http.StatusOK {
			t.Errorf("%s answers %s %d %.300s, want 200", path, reader, answer.status, answer.body)
			continue
		}
		requireStoredRowsEvents(t, f, path, reader, answer.body)
		requireNamedBeside(t, f, path, model.CheckStateChangedEventType, reader, answer.body)
		t.Run("step.recorded leaves out a pull request that "+string(reader)+" does not get, on "+path, func(t *testing.T) {
			requireNamedBeside(t, f, path, model.StepRecordedEventType, reader, answer.body)
		})
	}
}

// requireStoredRowsEventPages compares the pages, which give an event's number and type and no payload, with the issue's log,
// which storedRowsDrives reads.
func requireStoredRowsEventPages(t *testing.T, f *storedRowsFixture, path string) {
	t.Helper()
	listed := map[storedrowstest.Reader]int{}
	for _, reader := range storedrowstest.Readers {
		log := f.answer(t, reader, storedRowsRequest{method: http.MethodGet, target: "/api/v2/issues/" + storedrowstest.OpenIssue + "/events?limit=200"})
		answer := f.answer(t, reader, storedRowsRequest{method: http.MethodGet, target: path + "?events_limit=200&issue=" + storedrowstest.OpenIssue})
		var read struct {
			Pages []struct{ Events []storedRowsEvent }
		}
		if err := json.Unmarshal([]byte(answer.body), &read); err != nil {
			t.Fatal(err)
		}
		var got, want []int
		for _, page := range read.Pages {
			for _, event := range page.Events {
				got = append(got, event.Seq)
			}
		}
		for _, event := range storedRowsEventsOf(t, log.body) {
			want = append(want, event.Seq)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s lists for %s the events %v of %s, and its log holds %v", path, reader, got, storedrowstest.OpenIssue, want)
		}
		listed[reader] = len(got)
	}
	member, outsider := listed[storedrowstest.MemberOfHidden], listed[storedrowstest.Outsider]
	if outsider == 0 || (member > outsider) == f.public {
		t.Errorf("%s lists %d events for the member of HUSH and %d for the outsider, with every project public: %t", path, member, outsider, f.public)
	}
}

func testStoredRowsLiveViews(t *testing.T, f *storedRowsFixture) {
	settings := pipelineSettings()
	settings.DeployRepo = storedrowstest.SharedRepo
	if _, err := delivery.PutSettings(t.Context(), f.drive.raw.Pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatal(err)
	}
	from, to := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for _, view := range []DeliveryLiveView{timelineRange(from, to, ""), measuresRange(from, to, ""), livePipelineView(&to)} {
		t.Run(view.Kind, func(t *testing.T) {
			sent := storedRowsRequest{method: "live view", target: view.Kind}
			read := func(reader storedrowstest.Reader) storedRowsAnswer {
				t.Helper()
				return storedRowsAnswer{status: http.StatusOK, body: string(readRelationshipDeliveryView(t, f.drive.rig.handler, view, storedRowsLogins[reader]))}
			}
			ofMember, ofOutsider := read(storedrowstest.MemberOfHidden), read(storedrowstest.Outsider)
			for reader, answer := range map[storedrowstest.Reader]storedRowsAnswer{storedrowstest.MemberOfHidden: ofMember, storedrowstest.Outsider: ofOutsider} {
				for _, problem := range f.problems(t, f.world, reader, storedRowsDrive{}, sent, answer, ofMember) {
					t.Error(problem)
				}
			}
			if view.Kind == deliveryLiveTimeline {
				hidden := func(number int) bool {
					subject := f.world.Subject(number)
					return subject != nil && !f.world.Reads(storedrowstest.Outsider, subject, false)
				}
				if named := storedRowsNumbers(ofMember.body); !slices.ContainsFunc(named, hidden) || len(storedRowsNumbers(ofOutsider.body)) == 0 {
					t.Errorf("the timeline names %v to the member of HUSH and %v to the outsider, want a row that one of them lacks and one that both get",
						named, storedRowsNumbers(ofOutsider.body))
				}
			}
			for _, reader := range []storedrowstest.Reader{storedrowstest.LimitedInOpen, storedrowstest.LimitedInHidden} {
				assertRelationshipDeliveryViewRefusal(t, f.drive.rig.handler, view, storedRowsLogins[reader])
			}
		})
	}
}

func testStoredRowsCoveredRepositories(t *testing.T, f *storedRowsFixture) {
	const token = "the-stored-rows-token-of-a-service"
	f.drive.rig.broker.Says(token, personlessAccountToken(f.drive.caller.jkt))
	var want []string
	if err := f.drive.raw.Pool.QueryRow(t.Context(), `select array(select lower(repo) from pull_request_heads union
		select lower(default_repo) from projects where default_repo <> '' order by 1)`).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(want, storedrowstest.ClosedRepo) || !slices.Contains(want, "acme/named-by-default") {
		t.Fatalf("the stored repositories are %v, want those that only HUSH uses among them", want)
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/covered-repositories?limit=200"
		response := f.drive.rig.serve(f.drive.caller.presenting(t, http.MethodGet, target, token, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", target, response.Code, response.Body.String())
		}
		var got []string
		for _, covered := range decodeBody[struct{ Items []coveredRepository }](t, response).Items {
			got = append(got, covered.Repo)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s lists %v, want each repository: %v", target, got, want)
		}
	}
}

// storedRowsTouched is whether a change of the rows of repo, or of each repository where repo is empty, can change the answer.
func storedRowsTouched(sent storedRowsRequest, repo string) bool {
	switch issue := storedRowsIssueOf(sent); {
	case strings.Contains(sent.target, "repo="):
		named := sent.target[strings.LastIndex(sent.target, "=")+1:]
		return named == repo || repo == "" && slices.Contains([]string{storedrowstest.SharedRepo, storedrowstest.OldName, "acme/opened-by-issue"}, named)
	case issue != "":
		return (repo == "" || repo == storedrowstest.SharedRepo) &&
			(slices.Contains([]string{"OPEN-2", "HUSH-2"}, issue) || strings.Contains(sent.target, storedrowstest.OpenIssue+"/events"))
	default:
		return true
	}
}

type storedRowsKept struct {
	reader          storedrowstest.Reader
	target, project string
}

// testStoredRowsAreFollowed reads again after each change of a link, an attribution and the visibility of HUSH. Each read
// names the validator of the last one, so an answer that was kept shows as a 304 with the rows of before the change.
func testStoredRowsAreFollowed(t *testing.T, f *storedRowsFixture) {
	drives := slices.DeleteFunc(storedRowsDrives(), func(drive storedRowsDrive) bool { return drive.empty })
	kept := make([]map[storedRowsKept]storedRowsAnswer, len(drives))
	for index := range kept {
		kept[index] = map[storedRowsKept]storedRowsAnswer{}
	}
	var stale atomic.Int64
	check := func(what, repo string, world *storedrowstest.World) {
		t.Run(what, func(t *testing.T) {
			for index, drive := range drives {
				t.Run(drive.route, func(t *testing.T) {
					t.Parallel()
					for _, sent := range drive.requests {
						if storedRowsTouched(sent, repo) {
							stale.Add(f.follows(t, world, drive, sent, kept[index]))
						}
					}
				})
			}
		})
	}
	check("nothing has changed", "", f.world)
	for _, step := range slices.Concat(f.world.Changes()...) {
		if step.Visibility != "" {
			f.setVisibility(t, step.Visibility)
		} else {
			seedExec(t, f.drive.raw, step.Name, step.Statement, step.Args...)
			seedExec(t, f.drive.raw, step.Name, storedrowstest.SettleClaims)
		}
		f.public = step.Public
		check(step.Name, step.Repo, step.World)
	}
	if stale.Load() == 0 {
		t.Error("the check finds no problem in any answer that was kept over a change, so it would pass a kept answer")
	}
}

// follows sends a request again for a reader of each sight, and counts the kept answers that the cases of world refuse.
func (f *storedRowsFixture) follows(
	t *testing.T, world *storedrowstest.World, drive storedRowsDrive, sent storedRowsRequest, kept map[storedRowsKept]storedRowsAnswer,
) (stale int64) {
	t.Helper()
	ofMember := f.answer(t, storedrowstest.MemberOfHidden, sent)
	for _, reader := range storedrowstest.Sights {
		if reader == storedrowstest.NoViewer {
			continue
		}
		at := storedRowsKept{reader, sent.target, sent.project}
		before, found := kept[at]
		again := sent
		again.etag = before.etag
		answer := f.answer(t, reader, again)
		if answer.status == http.StatusNotModified {
			answer = before
		}
		for _, problem := range f.problems(t, world, reader, drive, sent, answer, ofMember) {
			t.Error(problem)
		}
		if found && len(f.problems(t, world, reader, drive, sent, before, ofMember)) != 0 {
			stale++
		}
		kept[at] = answer
	}
	return stale
}
