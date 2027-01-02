package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/roundtrip"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain removes the binaries the tests built (cmdtest) and runs the tests through
// storetest.MainEager, which storetest.Open needs. Where DISPATCH_ISSUE_LIST_SCALE_TESTS=1 lets
// the scale tests run, as the Job's scale-tests mode sets it, it makes the template of Production's
// seeded corpus (productionTemplate) before the tests, so no test that reads it pays its seed inside
// a case; CI never sets it, and those tests skip there (requireScaleTests).
func TestMain(m *testing.M) {
	var eager []storetest.Filled
	if os.Getenv(scaleTestsEnv) == "1" {
		eager = append(eager, productionTemplate)
	}
	os.Exit(cmdtest.Run(func() int { return storetest.MainEager(m, eager...) }))
}

const scaleTestsEnv = "DISPATCH_ISSUE_LIST_SCALE_TESTS"

func requireScaleTests(t *testing.T) {
	t.Helper()
	if os.Getenv(scaleTestsEnv) != "1" {
		t.Skip(scaleTestsEnv + " is unset: this test reads Production's seeded corpus and runs in the Job's " +
			"scale-tests mode (job/issue-list-run.sh), which sets it; CI never sets it")
	}
}

const (
	issueListMixName               = "routes-INFRA-7548.txt"
	issueListV2TenfoldMixName      = "routes-INFRA-7548-v2-tenfold.txt"
	issueListV2PriorityGateMixName = "routes-INFRA-7548-v2-priority-gate.txt"
)

var issueListMixNames = []string{issueListMixName, issueListV2TenfoldMixName, issueListV2PriorityGateMixName, issueListV1TenfoldMixName}

var issueListShares = []float64{29.6, 45.1, 22.2, 1.2, 1.9}

const issueListV1Rate = 4.98

type issueListForm struct {
	name, template string
	class          int
	rate           float64
	identity       requestReader
	gzip, trees    bool
}

var issueListForms = []issueListForm{
	{"v1-big-poll", "/api/v1/issues?project={il_big_project}&updated_since={il_after_every_update}&limit=50", 0, 0, identityToken, false, false},
	{"v1-leaf-children", "/api/v1/issues?parent={il_leaf}", 0, 0, identityToken, false, false},
	{"v1-one-issue-project", "/api/v1/issues?project={il_one_issue_project}", 0, 0, identityToken, false, false},
	{"v1-big-page-50", "/api/v1/issues?project={il_big_project}&limit=50&offset=1000", 1, 0, identityToken, false, false},
	{"v1-small-project", "/api/v1/issues?project={il_project_12_to_49}", 1, 0, identityToken, false, false},
	{"v1-parent-of-20", "/api/v1/issues?parent={il_parent_20}", 1, 0, identityToken, false, false},
	{"v1-pinned", "/api/v1/issues?pinned=true", 1, 0, identityPerson, true, true},
	{"v1-open-priority", "/api/v1/issues?advances={il_open_priority}&open=true", 1, 0, identityPerson, true, true},
	{"v1-big-page-250", "/api/v1/issues?project={il_big_project}&limit=250&offset=2000", 2, 0, identityToken, false, false},
	{"v1-project-108", "/api/v1/issues?project={il_project_108}", 2, 0, identityToken, false, false},
	{"v1-big-in-progress", "/api/v1/issues?project={il_big_project}&status=in_progress", 2, 0, identityToken, false, false},
	{"v1-project-2243", "/api/v1/issues?project={il_project_2243}", 3, 0, identityToken, false, false},
	{"v1-big-open", "/api/v1/issues?project={il_big_project}&open=true", 3, 0, identityToken, false, false},
	{"v1-big-project", "/api/v1/issues?project={il_big_project}", 4, 0, identityToken, false, false},
	{"v1-open", "/api/v1/issues?open=true", 4, 0, identityToken, false, false},
	{"v1-advances", "/api/v1/issues?advances={il_largest_priority}", -1, 0.5, identityPerson, true, true},
	{"v1-advances-open", "/api/v1/issues?advances={il_largest_priority}&open=true", -1, 0.5, identityPerson, true, true},
	{"v2-big-project", "/api/v2/issues?project={il_big_project}&limit=200", -1, 1, identityToken, false, false},
	{"v2-project-page", "/api/v2/projects/{il_big_project}/issues?limit=50&offset=1000", -1, 1, identityToken, false, false},
	{"v2-ancestor", "/api/v2/issues?ancestor={il_subtree_869}", -1, 0.5, identityToken, false, false},
	{"v2-project-ancestor", "/api/v2/projects/{il_subtree_869_project}/issues?ancestor={il_subtree_869}", -1, 0.5, identityToken, false, false},
	{"v2-changed-after", "/api/v2/issues?changed_after={il_changed_after}", -1, 0.375, identityToken, false, false},
	{"v2-changed-after-in-progress", "/api/v2/issues?changed_after={il_changed_after}&status=in_progress", -1, 0.125, identityToken, false, false},
	{"v2-project-changed-after", "/api/v2/projects/{il_big_project}/issues?changed_after={il_changed_after}", -1, 0.375, identityToken, false, false},
	{"v2-project-changed-after-in-progress", "/api/v2/projects/{il_big_project}/issues?changed_after={il_changed_after}&status=in_progress", -1, 0.125, identityToken, false, false},
	{"v2-keys", "/api/v2/issues?{il_keys_100}", -1, 0.5, identityToken, false, false},
	{"v2-project-keys", "/api/v2/projects/{il_big_project}/issues?{il_keys_100}", -1, 0.5, identityToken, false, false},
}

func issueListRouteOf(template string) (route, filter string) {
	path, query, _ := strings.Cut(template, "?")
	switch {
	case path == "/api/v1/issues":
		route = issueListV1Route
	case path == "/api/v2/issues":
		route = issueListV2Route
	case strings.HasPrefix(path, "/api/v2/projects/") && strings.HasSuffix(path, "/issues") && strings.Count(path, "/") == 5:
		route = issueListProjectRoute
	}
	for _, name := range []string{"ancestor", "changed_after"} {
		if strings.Contains("&"+query, "&"+name+"=") {
			filter = name
		}
	}
	if strings.Contains("&"+query, "&key=") || strings.Contains(query, "{il_keys_100}") {
		filter = "key"
	}
	return route, filter
}

var issueListFixedPeople = map[string]string{"v1-pinned": issuelistseed.Login(0)}

func testIssueListCorpus() issuelistseed.Corpus {
	c := issuelistseed.Corpus{
		Profile: "production", Projects: []issuelistseed.ProjectSize{{Key: "P01", Issues: 7558}, {Key: "P24", Issues: 1, Open: 1}, {Key: "P25"}},
		LargestProject: "P01", ProjectOf2243: "P04", ProjectOf108: "P07", ProjectOf12To49: "P08", OneIssueProject: "P23",
		Subtree869: "P02-17", LargestSubtree: "P01-2", ParentOf20: "P03-5", Leaf: "P01-7000",
		Priorities:       []issuelistseed.PriorityList{{ID: "priority-01", Issues: 3865, Open: 1086}},
		OpenListPriority: "priority-04", ChangedAfter: 47000,
		AfterEveryUpdate: time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC),
		UpdatedWindow:    issuelistseed.Window{From: time.Date(2026, 10, 25, 4, 0, 0, 0, time.UTC), To: time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)},
		ClosedWindow:     issuelistseed.Window{From: time.Date(2026, 10, 27, 6, 0, 0, 0, time.UTC), To: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)},
		PinnedBy:         "person-0", Pinned: 40,
	}
	for n := range 100 {
		c.Keys = append(c.Keys, "P01-"+strconv.Itoa(n*75+1))
	}
	for place := 2; place <= issueListPriorities; place++ {
		c.Priorities = append(c.Priorities, issuelistseed.PriorityList{ID: fmt.Sprintf("priority-%02d", place), Issues: 3000 - 200*place})
	}
	return c
}

func checkIssueListMix(t *testing.T, name string) routeMix {
	t.Helper()
	mix, err := loadRouteMix(name)
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	named := regexp.MustCompile(`--requests ([0-9.]+)`).FindSubmatch(text)
	if named == nil {
		t.Fatalf("%s's header names no --requests", name)
	}
	requests, err := strconv.ParseFloat(string(named[1]), 64)
	if err != nil {
		t.Fatalf("%s's header names --requests %s: %v", name, named[1], err)
	}
	seen := map[string]bool{}
	total := 0.0
	for _, rt := range mix.Routes {
		if seen[rt.Caller] {
			t.Errorf("%s names the form %s twice", name, rt.Caller)
		}
		seen[rt.Caller] = true
		if rt.form == nil || rt.form.userAgent != issueListUserAgent+rt.Caller {
			t.Errorf("%s: %s is no form with the User-Agent %s%s (%+v)", name, rt.Name, issueListUserAgent, rt.Caller, rt.form)
		}
		total += rt.Weight
	}
	if math.Abs(total-requests) > 1e-9 {
		t.Errorf("%s adds up to %g a second, and its header names --requests %g", name, total, requests)
	}

	if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
		t.Fatal(err)
	}
	for _, rt := range mix.Routes {
		path := rt.render(seedIssue{Key: "LGA-1", ArtifactID: "id"}, "LGA", nil, "")
		if strings.ContainsAny(path, "{}") {
			t.Errorf("%s leaves a placeholder in %q", rt.Name, path)
		}
		_, filter := issueListRouteOf(rt.Template)
		switch {
		case filter == "key" && strings.Count(path, "key=") != 100:
			t.Errorf("%s renders %d key= pairs, want the corpus's 100", rt.Name, strings.Count(path, "key="))
		case filter == "changed_after" && !strings.Contains(path, "changed_after=47000"):
			t.Errorf("%s renders %q, want the corpus's cursor 47000", rt.Name, path)
		}
	}
	return mix
}

// TestTheIssueListMixNamesEveryFormAtItsRate holds routes-INFRA-7548.txt to the plan's table "The
// forms of the load" and its rates: each form is a line, at its rate, with its identity (the
// pinned listing read as the corpus's pinner, person:person-0), encoding, trees header and
// User-Agent tag (its name), and the mix holds nothing the table does not name;
// the /api/v1 forms of the size classes add up to 4.98 a second in production's shares, the
// priority page's two forms to 1, each /api/v2 route's plain line to 1, and each new filter to 1,
// half on each /api/v2 route, a quarter of changed_after with status=in_progress, 10.98 in all;
// and every issue-list mix's checks hold it (checkIssueListMix). Every other committed mix but
// the issue list's (issueListMixNames) holds no form and no placeholder of the issue list's, as it
// parsed before the forms existed.
func TestTheIssueListMixNamesEveryFormAtItsRate(t *testing.T) {
	mix := checkIssueListMix(t, issueListMixName)
	perClass := make([]int, len(issueListShares))
	for _, f := range issueListForms {
		if f.class >= 0 {
			perClass[f.class]++
		}
	}
	want := map[string]issueListForm{}
	for _, f := range issueListForms {
		if f.class >= 0 {
			f.rate = issueListV1Rate * issueListShares[f.class] / 100 / float64(perClass[f.class])
		}
		want[f.name] = f
	}
	classRates := make([]float64, len(issueListShares))
	rates := map[string]float64{}
	total := 0.0
	for _, rt := range mix.Routes {
		f, ok := want[rt.Caller]
		if !ok {
			t.Errorf("the mix holds %s, which the table does not name", rt.Name)
			continue
		}
		delete(want, rt.Caller)
		if rt.Template != f.template || rt.Identity != f.identity || rt.person != issueListFixedPeople[f.name] || math.Abs(rt.Weight-f.rate) > 1e-9 {
			t.Errorf("%s is %s as %s (the fixed person %q) at %g a second, want %s as %s (%q) at %g",
				f.name, rt.Template, rt.Identity, rt.person, rt.Weight, f.template, f.identity, issueListFixedPeople[f.name], f.rate)
		}
		if rt.form == nil || rt.form.gzip != f.gzip || rt.form.trees != f.trees || rt.form.userAgent != issueListUserAgent+f.name {
			t.Errorf("%s's form is %+v, want gzip %t, trees %t and the User-Agent %s%s", f.name, rt.form, f.gzip, f.trees, issueListUserAgent, f.name)
		}
		route, filter := issueListRouteOf(rt.Template)
		switch {
		case route == "":
			t.Errorf("%s reads %s, no issue-list route", f.name, rt.Template)
		case f.class >= 0:
			classRates[f.class] += rt.Weight
			rates["the size classes' forms"] += rt.Weight
		case filter != "":
			rates[filter] += rt.Weight
			rates[filter+" on "+route] += rt.Weight
			if strings.Contains(rt.Template, "status=in_progress") {
				rates[filter+" with status=in_progress"] += rt.Weight
			}
		case route == issueListV1Route:
			rates["the priority page's forms"] += rt.Weight
		default:
			rates[route] += rt.Weight
		}
		total += rt.Weight
	}
	for name := range want {
		t.Errorf("the mix holds no line of the form %s", name)
	}
	for class, share := range issueListShares {
		if got := classRates[class]; math.Abs(got-issueListV1Rate*share/100) > 1e-9 {
			t.Errorf("size class %d is driven at %g a second, want %g%% of %g", class, got, share, issueListV1Rate)
		}
	}
	for what, rate := range map[string]float64{
		"the size classes' forms":                   issueListV1Rate,
		"the priority page's forms":                 1,
		issueListV2Route:                            1,
		issueListProjectRoute:                       1,
		"ancestor":                                  1,
		"ancestor on " + issueListV2Route:           0.5,
		"ancestor on " + issueListProjectRoute:      0.5,
		"changed_after":                             1,
		"changed_after on " + issueListV2Route:      0.5,
		"changed_after on " + issueListProjectRoute: 0.5,
		"changed_after with status=in_progress":     0.25,
		"key":                                       1,
		"key on " + issueListV2Route:                0.5,
		"key on " + issueListProjectRoute:           0.5,
	} {
		if got := rates[what]; math.Abs(got-rate) > 1e-9 {
			t.Errorf("%s are driven at %g a second, want %g", what, got, rate)
		}
	}
	if math.Abs(total-10.98) > 1e-9 {
		t.Errorf("the mix adds up to %g a second, want 10.98, the --requests of its step", total)
	}

	others, err := filepath.Glob("routes-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range others {
		if slices.Contains(issueListMixNames, name) {
			continue
		}
		other, err := loadRouteMix(name)
		if err != nil {
			t.Fatalf("%s no longer parses: %v", name, err)
		}
		if routesUseIssueList(other) {
			t.Errorf("%s uses a placeholder of the issue list's", name)
		}
		for _, rt := range other.Routes {
			if rt.form != nil {
				t.Errorf("%s: %s is a form of the issue list's", name, rt.Name)
			}
		}
	}
}

const issueListPriorityAll = "priority=0&priority=1&priority=2&priority=3&priority=none"

const issueListPriorityLevels = "priority=0&priority=1&priority=2&priority=3"

var issueListV2TenfoldFilters = []struct{ name, query string }{
	{"plain", ""},
	{"status", "status=in_progress"},
	{"parent", "parent={il_parent_20}"},
	{"label", "label=bug"},
	{"priority", "priority=0"},
	{"advances", "advances={il_largest_priority}"},
	{"advances-own", "advances={il_largest_priority}&own=true"},
	{"open", "open=true"},
	{"moved", "moved=true"},
	{"pinned", "pinned=true"},
	{"route-status", "route_status=no_holder"},
	{"updated", "updated_from={il_updated_from}&updated_to={il_updated_to}"},
	{"closed", "closed_from={il_closed_from}&closed_to={il_closed_to}"},
	{"ancestor", "ancestor={il_largest_subtree}"},
	{"changed-after", "changed_after={il_page_cursor}"},
	{"keys", "{il_keys_100}"},
	{"ref", "ref={il_leaf}"},
	{"check-in", "check_in={il_check_in_session}"},
	{"in-project", "project={il_big_project}"},
	{"q", "q=Cursor"},
	{"q-key", "q=P01-75580"},
	{"q-none", "q=Zqxv"},
	{"roots", "roots=true"},
	{"open-asks", "open_asks=true"},
	{"unread", "unread=true"},
	{"claim-takeable", "claim=takeable"},
	{"claim-unclaimed", "claim=unclaimed"},
}

var issueListV2BoardFilters = []string{"q", "q-key", "q-none", "roots", "open-asks", "unread", "claim-takeable", "claim-unclaimed"}

var issueListV2OneRouteFilters = []string{"ref", "in-project"}

var issueListV2ThreeReaderFilters = append([]string{"priority", "advances", "advances-own", "changed-after"}, issueListV2BoardFilters...)

// TestTheV2TenfoldMixNamesEveryFormAtOneASecond holds routes-INFRA-7548-v2-tenfold.txt to
// c-v2-tenfold's forms: GET /api/v2/issues and GET /api/v2/projects/{il_big_project}/issues, each
// with no filter and with each filter c-v2-tenfold names (issueListV2TenfoldFilters), ref= and
// project= on GET /api/v2/issues alone, each at limit=250 and 1 a second, in identity encoding with
// no trees header, read as the reader who sees every project but the private one
// (v2OutsideReader, a person's token) but for the pinned forms, which read as the corpus's pinner
// (person:person-0); the changed_after, priority, advances, advances with own and the board's
// forms (q of a word, of a key no other key or title holds and of no match, roots, open_asks,
// unread, claim=takeable and claim=unclaimed) twice more as the every-project and restricted
// readers. Priority and advances also run as the walk reader on both routes. Each aggregate form
// keeps one rate and each cycled value keeps its own pager.
// Each form pages through its own answer, by offset= ({il_page_offset}, a pager from
// offset 0) and the changed_after forms by their cursor ({il_page_cursor}, a pager from the
// corpus's cursor); the mix holds nothing else, and every issue-list mix's checks hold it
// (checkIssueListMix).
func TestTheV2TenfoldMixNamesEveryFormAtOneASecond(t *testing.T) {
	mix := checkIssueListMix(t, issueListV2TenfoldMixName)
	type line struct {
		template string
		reader   v2Reader
	}
	pinner := v2Reader{identity: identityPerson, person: issuelistseed.Login(0)}
	want := map[string]line{}
	for _, f := range issueListV2TenfoldFilters {
		query := "limit=250&offset={il_page_offset}"
		if f.name == "changed-after" {
			query = "limit=250"
		}
		if f.query != "" {
			query = f.query + "&" + query
		}
		reader := v2OutsideReader
		if f.name == "pinned" {
			reader = pinner
		}
		want["v2-"+f.name] = line{"/api/v2/issues?" + query, reader}
		if !slices.Contains(issueListV2OneRouteFilters, f.name) {
			want["v2-project-"+f.name] = line{"/api/v2/projects/{il_big_project}/issues?" + query, reader}
		}
		if !slices.Contains(issueListV2ThreeReaderFilters, f.name) {
			continue
		}
		for reader, project := range map[v2Reader]string{v2EveryProjectReader: "{il_big_project}", v2RestrictedReader: "{il_restricted_project}"} {
			want["v2-"+reader.mark+f.name] = line{"/api/v2/issues?" + query, reader}
			want["v2-project-"+reader.mark+f.name] = line{"/api/v2/projects/" + project + "/issues?" + query, reader}
		}
	}
	for name, query := range map[string]string{"priority": "priority=0", "advances": "advances={il_largest_priority}"} {
		query += "&limit=250&offset={il_page_offset}"
		want["v2-"+v2WalkReader.mark+name] = line{"/api/v2/issues?" + query, v2WalkReader}
		want["v2-project-"+v2WalkReader.mark+name] = line{"/api/v2/projects/{il_big_project}/issues?" + query, v2WalkReader}
	}
	if len(want) != 104 {
		t.Fatalf("c-v2-tenfold names %d forms, want 52 token/pinned forms, 24 of each other reader and 4 walk-reader forms", len(want))
	}
	corpus := testIssueListCorpus()
	for _, rt := range mix.Routes {
		w, ok := want[rt.Caller]
		if !ok {
			t.Errorf("the mix holds %s, which c-v2-tenfold does not name", rt.Name)
			continue
		}
		delete(want, rt.Caller)
		if rt.Template != w.template || rt.Identity != w.reader.identity || rt.person != w.reader.person || rt.Weight != 1 {
			t.Errorf("%s is %s as %s (the fixed person %q) at %g a second, want %s as %s (%q) at 1", rt.Caller, rt.Template, rt.Identity, rt.person, rt.Weight, w.template, w.reader.identity, w.reader.person)
		}
		if rt.form != nil && (rt.form.gzip || rt.form.trees) {
			t.Errorf("%s sends gzip %t and trees %t, want identity encoding and no trees header", rt.Caller, rt.form.gzip, rt.form.trees)
		}
		key, start := "offset", int64(0)
		if strings.HasSuffix(rt.Caller, "-changed-after") {
			key, start = "changed_after", corpus.ChangedAfter
		}
		requests := []route{rt}
		if rt.cycle != nil {
			requests = rt.cycle.routes
		}
		for _, request := range requests {
			if request.form == nil || request.form.pager == nil || !request.form.keep || request.form.pager.key != key || request.form.pager.start != start || request.cursor != nil {
				t.Errorf("%s pages with %+v, want a pager of %s from %d that keeps its pages and no follower's cursor", request.Caller, request.form, key, start)
			}
		}
	}
	for name := range want {
		t.Errorf("the mix holds no line of the form %s", name)
	}
}

// TestTheV2TenfoldMixSendsEachFilterTheListsTake holds routes-INFRA-7548-v2-tenfold.txt to the
// filters of the two /api/v2 issue lists: each query key that a list's route declares is on a line
// of that route, but for those named here, which are no filters: continuation, limit, offset and
// page_token place a page, as_of reads a past cut, include adds to a row, and sort orders. So the
// test goes red when a list gains a filter, until the load sends it.
func TestTheV2TenfoldMixSendsEachFilterTheListsTake(t *testing.T) {
	t.Parallel()
	mix := checkIssueListMix(t, issueListV2TenfoldMixName)
	sent := map[string][]string{}
	for _, rt := range mix.Routes {
		lines := []route{rt}
		if rt.cycle != nil {
			lines = rt.cycle.routes
		}
		for _, line := range lines {
			list := templateForm(line.Template).route
			_, query, _ := strings.Cut(line.Template, "?")
			for pair := range strings.SplitSeq(query, "&") {
				key, _, _ := strings.Cut(pair, "=")
				if named, ok := queryHoleKeys[key]; ok {
					key = named
				}
				sent[list] = append(sent[list], key)
			}
		}
	}
	noFilters := []string{"as_of", "continuation", "include", "limit", "offset", "page_token", "sort"}
	for list, path := range map[string]string{issueListV2Route: "/api/v2/issues", issueListProjectRoute: "/api/v2/projects/{key}/issues"} {
		declared := declaredListKeys(t, 2, path)
		for _, key := range declared {
			if !slices.Contains(noFilters, key) && !slices.Contains(sent[list], key) {
				t.Errorf("%s takes %s=, and no line of %s sends it there: add one, and its count to %s, or name it here if it is no filter", list, key, issueListV2TenfoldMixName, v2TenfoldCountsName)
			}
		}
		for _, key := range noFilters {
			if !slices.Contains(declared, key) {
				t.Errorf("%s takes no %s=, which this test names as no filter", list, key)
			}
		}
	}
}

// TestTheV2TenfoldMixRunsTheThroughoutFormsAndThreeGroupsOfTheRest holds
// routes-INFRA-7548-v2-tenfold.txt to c-v2-tenfold's schedule: the plain forms and the ancestor=,
// changed_after=, key= and check_in= forms, each reader's among them, carry no group marker and run
// throughout the measured window, and every other form is in one of three groups, which run one
// after another and whose sizes differ by at most one form; each reader's form (named with its
// listed-, restricted- or walk- mark) is in the group of the form it repeats.
func TestTheV2TenfoldMixRunsTheThroughoutFormsAndThreeGroupsOfTheRest(t *testing.T) {
	mix := checkIssueListMix(t, issueListV2TenfoldMixName)
	throughout := regexp.MustCompile(`^v2-(project-)?((listed|restricted)-)?(plain|ancestor|changed-after|keys|check-in)$`)
	group := map[string]int{}
	sizes := map[int]int{}
	for _, rt := range mix.Routes {
		group[rt.Caller] = rt.Group
		sizes[rt.Group]++
		if throughout.MatchString(rt.Caller) != (rt.Group == 0) {
			t.Errorf("%s is in group %d, want the plain, ancestor=, changed_after=, key= and check_in= forms throughout (no group) and every other form in a group", rt.Caller, rt.Group)
		}
	}
	if mix.groupCount() != 3 || sizes[0] != 14 {
		t.Fatalf("the mix runs %d groups beside %d forms throughout, want 3 beside the 14 plain, ancestor=, changed_after=, key= and check_in= forms", mix.groupCount(), sizes[0])
	}
	if least, most := min(sizes[1], sizes[2], sizes[3]), max(sizes[1], sizes[2], sizes[3]); most-least > 1 {
		t.Errorf("the groups hold %d, %d and %d forms, want sizes within one form of each other", sizes[1], sizes[2], sizes[3])
	}
	for name, g := range group {
		base := name
		for _, reader := range []v2Reader{v2EveryProjectReader, v2RestrictedReader, v2WalkReader} {
			base = strings.Replace(base, "-"+reader.mark, "-", 1)
		}
		if base == name {
			continue
		}
		if bg, ok := group[base]; !ok || bg != g {
			t.Errorf("%s is in group %d and the form it repeats, %s, in group %d (named %t), want the same group", name, g, base, bg, ok)
		}
	}
}

// TestTheV2PriorityGateMixNamesEachReaderOnBothRoutes holds
// routes-INFRA-7548-v2-priority-gate.txt to the query-plan gate's priority forms: GET
// /api/v2/issues and the largest project's GET /api/v2/projects/{il_big_project}/issues, each with
// priority=none, with every priority level (issueListPriorityAll), with the four levels without
// none (issueListPriorityLevels), with priority=3 and with advances=none, at limit=250 from offset
// 0 and 1 a second, in identity encoding with no trees header, as each of c-v2-tenfold's three
// readers (v2OutsideReader, v2EveryProjectReader, and v2RestrictedReader, who reads its own
// project's route, {il_restricted_project}, as c-v2-tenfold's mix reads it, since the largest
// project's answers it 404) and as the walk reader (v2WalkReader); each reader's forms named with
// its mark after the route's prefix and priority-none, priority-all, priority-levels, priority-3 or
// advances-none, each paging by offset from 0; and the Board's forms, q=Cursor, q of a key no
// other key or title holds, a q no issue matches, roots, open_asks, unread and each claim, as the
// three readers, named board-<filter> after the reader's mark. Concrete values enumerated from the
// load mix match these gate paths, which v2-explain reads once.
func TestTheV2PriorityGateMixNamesEachReaderOnBothRoutes(t *testing.T) {
	mix := checkIssueListMix(t, issueListV2PriorityGateMixName)
	type line struct {
		template string
		reader   v2Reader
	}
	want := map[string]line{}
	for reader, project := range map[v2Reader]string{
		v2OutsideReader: "{il_big_project}", v2EveryProjectReader: "{il_big_project}", v2RestrictedReader: "{il_restricted_project}", v2WalkReader: "{il_big_project}",
	} {
		for name, query := range map[string]string{"priority-none": "priority=none", "priority-all": issueListPriorityAll,
			"priority-levels": issueListPriorityLevels, "priority-3": "priority=3", "advances-none": "advances=none"} {
			query += "&limit=250&offset={il_page_offset}"
			want["v2-"+reader.mark+name] = line{"/api/v2/issues?" + query, reader}
			want["v2-project-"+reader.mark+name] = line{"/api/v2/projects/" + project + "/issues?" + query, reader}
		}
	}
	for reader, project := range map[v2Reader]string{
		v2OutsideReader: "{il_big_project}", v2EveryProjectReader: "{il_big_project}", v2RestrictedReader: "{il_restricted_project}",
	} {
		for name, query := range map[string]string{"q": "q=Cursor", "q-key": "q=P01-75580", "q-none": "q=Zqxv",
			"roots": "roots=true", "open-asks": "open_asks=true", "unread": "unread=true", "claim-takeable": "claim=takeable", "claim-unclaimed": "claim=unclaimed"} {
			query += "&limit=250&offset={il_page_offset}"
			want["v2-"+reader.mark+"board-"+name] = line{"/api/v2/issues?" + query, reader}
			want["v2-project-"+reader.mark+"board-"+name] = line{"/api/v2/projects/" + project + "/issues?" + query, reader}
		}
	}
	tenfold, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	shared := 0
	for _, rt := range mix.Routes {
		if i := slices.IndexFunc(tenfold.Routes, func(other route) bool { return other.Caller == rt.Caller }); i >= 0 {
			shared++
			if other := tenfold.Routes[i]; other.Template != rt.Template || other.Identity != rt.Identity || other.person != rt.person {
				t.Errorf("%s is %s as %s (%q) in c-v2-tenfold's mix and %s as %s (%q) in the gate's", rt.Caller, other.Template, other.Identity, other.person, rt.Template, rt.Identity, rt.person)
			}
		}
		w, ok := want[rt.Caller]
		if !ok {
			t.Errorf("the mix holds %s, which the gate does not name", rt.Name)
			continue
		}
		delete(want, rt.Caller)
		if rt.Template != w.template || rt.Identity != w.reader.identity || rt.person != w.reader.person || rt.Weight != 1 {
			t.Errorf("%s is %s as %s (the fixed person %q) at %g a second, want %s as %s (%q) at 1", rt.Caller, rt.Template, rt.Identity, rt.person, rt.Weight, w.template, w.reader.identity, w.reader.person)
		}
		if rt.form == nil || rt.form.gzip || rt.form.trees || rt.form.pager == nil || rt.form.pager.key != "offset" || rt.form.pager.start != 0 {
			t.Errorf("%s is the form %+v, want identity encoding, no trees header and a pager of offset from 0", rt.Caller, rt.form)
		}
	}
	for name := range want {
		t.Errorf("the mix holds no line of the form %s", name)
	}
	if shared != 0 {
		t.Errorf("gate-only concrete paths unexpectedly became %d scheduled aggregate forms", shared)
	}
}

// TestTheRestrictedReadersProjectIsTheLastThatHoldsAnIssue: the one project the restricted reader
// sees (restrictedReaderProject), {il_restricted_project} in a mix, is the last of the corpus's
// projects that holds an issue, the smallest such, since the corpus lists its projects largest
// first, and not a project with none, whose changed_after reads would answer nothing ever. A corpus
// none of whose projects holds an issue gives none, and a line that reads it is refused, naming
// it.
func TestTheRestrictedReadersProjectIsTheLastThatHoldsAnIssue(t *testing.T) {
	corpus := testIssueListCorpus()
	corpus.Projects = []issuelistseed.ProjectSize{{Key: "P01", Issues: 75580, Open: 20000}, {Key: "P23", Issues: 9, Open: 3}, {Key: "P24", Issues: 9, Open: 2}, {Key: "P25"}}
	if got := restrictedReaderProject(corpus); got != corpus.Projects[2] {
		t.Errorf("the restricted reader's project is %+v, want P24's %+v", got, corpus.Projects[2])
	}
	if got := issueListValues(corpus)["il_restricted_project"]; got != "P24" {
		t.Errorf("{il_restricted_project} renders %q, want P24", got)
	}
	corpus.Projects = []issuelistseed.ProjectSize{{Key: "P25"}}
	if got := restrictedReaderProject(corpus); got != (issuelistseed.ProjectSize{}) {
		t.Errorf("a corpus with no issue gives the restricted reader %+v, want no project", got)
	}
	mix := mustMix(t, "1 v2-project-restricted-changed-after person:"+issueListRestrictedReader+" GET /api/v2/projects/{il_restricted_project}/issues?changed_after={il_page_cursor}&limit=250 identity\n")
	if err := bindIssueList(corpus, "corpus.json", mix); err == nil || !strings.Contains(err.Error(), "{il_restricted_project}") {
		t.Errorf("a corpus with no issue was bound with %v, want a refusal naming {il_restricted_project}", err)
	}
}

type offsetPages struct {
	mu      sync.Mutex
	total   int
	fail    map[string]int
	offsets []string
}

func (s *offsetPages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	s.mu.Lock()
	s.offsets = append(s.offsets, query.Get("offset"))
	status, failing := s.fail[query.Get("offset")]
	delete(s.fail, query.Get("offset"))
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if failing {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"code":"FIXTURE","message":"a fixture's failure"}}`)
		return
	}
	offset, _ := strconv.Atoi(query.Get("offset"))
	limit, _ := strconv.Atoi(query.Get("limit"))
	n := max(0, min(limit, s.total-offset))
	_, _ = fmt.Fprintf(w, `{"items":[%s],"total":%d,"limit":%d,"offset":%d}`, strings.TrimSuffix(strings.Repeat("{},", n), ","), s.total, limit, offset)
}

func (s *offsetPages) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.offsets)
}

// TestTheV2PagerPagesByOffsetThroughTheWholeAnswer: a line of {il_page_offset} reads its form's
// answer as the deployed readers page it, over a fixture of answers of a list paged by offset
// (offsetPages): offset 0, then each answer's offset plus its items, until a page holds fewer
// items than its limit or the offset reaches its total, and then offset 0 again; after a refusal
// offset 0, and after a 5xx the same offset again. Its summary counts the pages it read on from,
// its last pages, the refusal and the fault. An answer moves the pager only from the page its own
// request read, so an answer of a page the pager has moved on from (a late one, or the second of
// two requests of one page in flight together) moves it nowhere. A line that pages two ways, or
// pages with no encoding, is refused.
func TestTheV2PagerPagesByOffsetThroughTheWholeAnswer(t *testing.T) {
	const line = "1 v2-plain token GET /api/v2/issues?limit=250&offset={il_page_offset} identity\n"
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		total int
		fail  map[string]int
		sends int
		want  []string
		sum   cursorSummary
	}{
		{"a last page with fewer items than its limit", 600, nil, 7,
			[]string{"0", "250", "500", "0", "250", "500", "0"}, cursorSummary{Pages: 5, LastPages: 2}},
		{"a full page whose next offset reaches the total", 500, nil, 4,
			[]string{"0", "250", "0", "250"}, cursorSummary{Pages: 2, LastPages: 2}},
		{"offset 0 after a refusal, the same offset after a 5xx", 600, map[string]int{"250": http.StatusBadRequest, "500": http.StatusServiceUnavailable}, 7,
			[]string{"0", "250", "0", "250", "500", "500", "0"}, cursorSummary{Pages: 4, LastPages: 1, Refusals: 1, Faults: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			server := &offsetPages{total: c.total, fail: c.fail}
			srv := httptest.NewServer(server)
			defer srv.Close()
			mix := mustMix(t, line)
			if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
				t.Fatal(err)
			}
			rt := &mix.Routes[0]
			a := newAPI(srv.URL, "token", 4)
			var recs []reqRec
			for range c.sends {
				res, outcome := rt.send(ctx, a, rt.render(seedIssue{}, "", nil, ""), who{token: "dsp_token_of_person-0"}, "")
				recs = append(recs, requestRecord(rt, res, outcome))
			}
			if sent := server.sent(); !slices.Equal(sent, c.want) {
				t.Fatalf("the line sent offset %v, want %v", sent, c.want)
			}
			if rs := summarizeRequests(recs, 0, nil, 0, 0).Routes[rt.Name]; rs.Cursor == nil || *rs.Cursor != c.sum {
				t.Fatalf("the line's summary counts %+v, want %+v", rs.Cursor, c.sum)
			}
		})
	}

	t.Run("an answer moves the pager only from its own page", func(t *testing.T) {
		mix := mustMix(t, line)
		if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
			t.Fatal(err)
		}
		p := mix.Routes[0].form.pager
		page := func(offset, items int) callResult {
			return callResult{status: http.StatusOK, body: fmt.Appendf(nil, `{"items":[%s],"total":600,"limit":250,"offset":%d}`, strings.TrimSuffix(strings.Repeat("{},", items), ","), offset)}
		}
		path := func(offset int) string { return "/api/v2/issues?limit=250&offset=" + strconv.Itoa(offset) }
		for _, step := range []struct {
			offset, items int
			outcome       string
			next          int64
		}{
			{0, 250, cursorPage, 250},
			{250, 250, cursorPage, 500},
			{0, 250, cursorPage, 500},
			{500, 100, cursorLast, 0},
			{250, 250, cursorPage, 0},
		} {
			if outcome := p.observe(path(step.offset), page(step.offset, step.items)); outcome != step.outcome || p.next.Load() != step.next {
				t.Fatalf("the answer of offset %d with %d items was %q and left the pager at %d, want %q and %d", step.offset, step.items, outcome, p.next.Load(), step.outcome, step.next)
			}
		}
	})

	t.Run("a line that pages two ways or names no encoding is refused", func(t *testing.T) {
		for line, want := range map[string]string{
			"1 v2-x token GET /api/v2/issues?changed_after={il_page_cursor}&offset={il_page_offset} identity\n":   "a line pages one way",
			"1 v2-x token GET /api/v2/issues?changed_after={il_changed_after}&offset={il_page_offset} identity\n": "a line pages one way",
			"1 v2-x token GET /api/v2/issues?offset={il_page_offset}\n":                                           "names no encoding",
		} {
			if err := bindIssueList(testIssueListCorpus(), "test", mustMix(t, line)); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%q was bound with %v, want a refusal that says %q", line, err, want)
			}
		}
		corpus := testIssueListCorpus()
		corpus.ChangedAfter = 0
		if err := bindIssueList(corpus, "test", mustMix(t, "1 v2-x token GET /api/v2/issues?changed_after={il_page_cursor} identity\n")); err == nil || !strings.Contains(err.Error(), "names no cursor") {
			t.Errorf("a cursor pager over a corpus that names no cursor was bound with %v, want a refusal", err)
		}
	})
}

// TestTheV2PagerPagesByChangedThroughToChangedComplete: a line of {il_page_cursor} reads its
// changed_after form's answer as a reader that pages it does, over the pages Dispatch answered
// (testdata/changedafter): the corpus's cursor, then each page's changed_through while the page
// says changed_complete: false, and the corpus's cursor again after a page that says true, and
// after the base's refusal (base-refused.json); its summary counts the pages it read on from, its
// last page and the refusal. Unlike a changed_after line that follows the changes
// ({il_changed_after}), it never reads on from the horizon of a complete page.
func TestTheV2PagerPagesByChangedThroughToChangedComplete(t *testing.T) {
	full := readChangedAfterPage(t, "full.json", http.StatusOK)
	incomplete := readChangedAfterPage(t, "incomplete-with-item.json", http.StatusOK)
	final := readChangedAfterPage(t, "final-with-item.json", http.StatusOK)
	refused := readChangedAfterPage(t, "base-refused.json", http.StatusBadRequest)
	if full.complete || incomplete.complete || !final.complete {
		t.Fatalf("the captured pages are not the rows they are named for: full %+v, incomplete %+v, final %+v", full, incomplete, final)
	}
	pages := []changedAfterPage{full, incomplete, final, refused, full}
	server := &pageServer{pages: pages}
	srv := httptest.NewServer(server)
	defer srv.Close()
	corpus := issuelistseed.Corpus{ChangedAfter: 3000}
	mix := mustMix(t, "1 v2-changed-after token GET /api/v2/issues?changed_after={il_page_cursor}&limit=250 identity\n")
	if err := bindIssueList(corpus, "test", mix); err != nil {
		t.Fatal(err)
	}
	rt := &mix.Routes[0]
	a := newAPI(srv.URL, "token", 4)
	var recs []reqRec
	for range pages {
		res, outcome := rt.send(context.Background(), a, rt.render(seedIssue{}, "", nil, ""), who{token: "dsp_token_of_person-0"}, "")
		recs = append(recs, requestRecord(rt, res, outcome))
	}
	seed := strconv.FormatInt(corpus.ChangedAfter, 10)
	want := []string{seed, strconv.FormatInt(full.through, 10), strconv.FormatInt(incomplete.through, 10), seed, seed}
	if sent, _ := server.sent(); !slices.Equal(sent, want) {
		t.Fatalf("the line sent changed_after %v, want %v: the corpus's cursor, each incomplete page's changed_through, and the corpus's cursor after the complete page and after the refusal", sent, want)
	}
	if rs := summarizeRequests(recs, 0, nil, 0, 0).Routes[rt.Name]; rs.Cursor == nil || *rs.Cursor != (cursorSummary{Pages: 3, LastPages: 1, Refusals: 1}) {
		t.Fatalf("the line's summary counts %+v, want 3 pages, 1 last page and 1 refusal", rs.Cursor)
	}
}

const v2TenfoldCountsName = "routes-INFRA-7548-v2-tenfold.counts.sql"

var v2TenfoldCountVariables = []string{"big_project", "parent_20", "leaf", "largest_subtree", "largest_priority",
	"updated_from", "updated_to", "closed_from", "closed_to", "pinned_by", "private_project", "keys", "reached_sessions", "held_roles",
	"blocking_sessions", "check_in_session"}

type countStatement struct{ name, text string }

var (
	countRowPattern     = regexp.MustCompile(`select '([a-z0-9:-]+)' as form,\s`)
	psqlVariablePattern = regexp.MustCompile(`:'([a-z0-9_]+)'`)
)

func readCountStatements(t *testing.T) []countStatement {
	t.Helper()
	b, err := os.ReadFile(v2TenfoldCountsName)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			kept = append(kept, line)
		}
	}
	var out []countStatement
	for _, text := range strings.Split(strings.Join(kept, "\n"), ";\n") {
		if text = strings.TrimSpace(text); text == "" {
			continue
		}
		names := countRowPattern.FindAllStringSubmatch(text, -1)
		if len(names) != 1 {
			t.Fatalf("%s holds a statement that names %d rows, want one: %s", v2TenfoldCountsName, len(names), text)
		}
		out = append(out, countStatement{name: names[0][1], text: strings.TrimSuffix(text, ";")})
	}
	return out
}

func countWalkRescans(t *testing.T, ctx context.Context, db explaintest.Beginner, statement string) []string {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local work_mem = '64kB'"); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement).Scan(&raw); err != nil {
		t.Fatalf("explain: %v\n%s", err, statement)
	}
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	hashed := func(subplan string) bool {
		for _, n := range nodes {
			for _, expr := range append([]string{n.Filter, n.JoinFilter}, n.Output...) {
				if strings.Contains(expr, "hashed "+subplan+")") {
					return true
				}
			}
		}
		return false
	}
	var rescans []string
	for at, n := range nodes {
		if n.Type != "CTE Scan" || (n.CTE != "climb" && n.CTE != "below") {
			continue
		}
		for up := at; up >= 0; up = nodes[up].Parent {
			if subplan := nodes[up].SubplanName; strings.HasPrefix(subplan, "SubPlan ") && !hashed(subplan) {
				rescans = append(rescans, n.CTE+" in "+subplan)
				break
			}
		}
	}
	return rescans
}

func v2TenfoldCountValues(t *testing.T, corpus issuelistseed.Corpus) map[string]string {
	t.Helper()
	if corpus.PrivateProject == "" {
		t.Fatal("the corpus names no private project, which the counts' check of the private projects reads")
	}
	rendered := issueListValues(corpus)
	values := map[string]string{"pinned_by": corpus.PinnedBy, "private_project": corpus.PrivateProject,
		"keys": "{" + strings.Join(corpus.Keys, ",") + "}", "reached_sessions": "{}", "held_roles": "{}", "blocking_sessions": "{}"}
	for name, hole := range map[string]string{
		"big_project": "il_big_project", "parent_20": "il_parent_20", "leaf": "il_leaf", "largest_subtree": "il_largest_subtree",
		"largest_priority": largestPriorityHole, "updated_from": "il_updated_from", "updated_to": "il_updated_to",
		"closed_from": "il_closed_from", "closed_to": "il_closed_to", "check_in_session": "il_check_in_session",
	} {
		value, err := url.QueryUnescape(rendered[hole])
		if err != nil || value == "" {
			t.Fatalf("the corpus renders {%s} as %q (%v), which the counts' %s cannot take", hole, rendered[hole], err, name)
		}
		values[name] = value
	}
	if len(values) != len(v2TenfoldCountVariables) {
		t.Fatalf("the counts' variables are %v, want each of %v", slices.Sorted(maps.Keys(values)), v2TenfoldCountVariables)
	}
	return values
}

// TestTheV2CountsTakeAValueForEachVariable runs the Job's v2_count_vars on a corpus and a roster: it
// gives psql, each behind a -v of its own, every variable of the counts' statements
// (v2TenfoldCountVariables) with its value: a filter's as the load client renders it in a request,
// the pinner and the private project from the corpus, and the sessions and roles from the roster. A
// corpus that lacks one is refused, naming how many it gave. Otherwise a variable that the script
// lacks would fail the run only after its whole load.
func TestTheV2CountsTakeAValueForEachVariable(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile(heapOnlyScript)
	if err != nil {
		t.Fatal(err)
	}
	definitions, _, found := strings.Cut(string(source), "# ---- main ")
	if !found {
		t.Fatal("cannot load the harness functions")
	}
	given := func(corpus issuelistseed.Corpus) (string, error) {
		work := t.TempDir()
		if err := writeIssueListCorpus(filepath.Join(work, "issue-list-corpus.json"), corpus); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(work, "totals"), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"totals/roster-before.json": `{"reached":["s-1","s-2"],"held":["role-1"],"blocking":["s-3"]}`,
			"run.sh": definitions + `
mode=v2-tenfold out=$LOADTEST_ROOT
stop_test_pg() { :; }
copy_logs() { :; }
v2_count_vars
printf '%s\n' "${count_vars[@]}"
`,
		} {
			if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("bash", filepath.Join(work, "run.sh"))
		cmd.Env = append(os.Environ(), "LOADTEST_ROOT="+work)
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	corpus := testIssueListCorpus()
	corpus.PrivateProject, corpus.CheckInSession = "P24", issuelistseed.CheckInSession
	output, err := given(corpus)
	if err != nil {
		t.Fatalf("v2_count_vars: %v\n%s", err, output)
	}
	got := map[string]string{}
	for pair := range slices.Chunk(strings.Split(strings.TrimSuffix(output, "\n"), "\n"), 2) {
		if len(pair) != 2 || pair[0] != "-v" {
			t.Fatalf("v2_count_vars gives psql %q, want each variable behind a -v of its own:\n%s", pair, output)
		}
		name, value, _ := strings.Cut(pair[1], "=")
		got[name] = value
	}
	want := v2TenfoldCountValues(t, corpus)
	want["reached_sessions"], want["held_roles"], want["blocking_sessions"] = `{"s-1","s-2"}`, `{"role-1"}`, `{"s-3"}`
	for name, value := range want {
		if set, ok := got[name]; !ok || set != value {
			t.Errorf("v2_count_vars gives the counts' %s as %q (given: %t), want %q", name, set, ok, value)
		}
	}
	if len(got) > len(want) {
		t.Errorf("v2_count_vars gives %v, more than the counts' variables %v", slices.Sorted(maps.Keys(got)), v2TenfoldCountVariables)
	}
	corpus.CheckInSession = ""
	output, err = given(corpus)
	if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) || exit.ExitCode() != 4 || !strings.Contains(output, "gave 30 of the counts' 32") {
		t.Errorf("a corpus with no check-in session ended with %v, want exit 4 naming the count of the arguments:\n%s", err, output)
	}
}

var v2TenfoldCountChecks = []string{"check:private-projects", "check:token-readers-see-all-but-the-private-project",
	"check:every-project-readers-see-every-project", "check:restricted-reader-reads-one-project",
	"check:walk-reader-reads-the-largest-project-alone"}

// TestTheV2TenfoldCountsHoldOneStatementForEachForm holds routes-INFRA-7548-v2-tenfold.counts.sql to
// its mix: one statement for each form of routes-INFRA-7548-v2-tenfold.txt, which names its row as
// the form, and no other but the checks of the readers (v2TenfoldCountChecks); no psql variable but
// those v2_totals sets; a null row for each changed_after form and for no other; each statement
// its own reader's (v2Reader): the public projects for the reader who sees every project but the
// private one, no rule for the reader who sees every project (the listed forms and, as person-0,
// who owns every project, the pinned forms), the projects person-10 owns or is listed on for the
// restricted reader, and those person-11 owns or is listed on for the walk reader; and each form
// of the project's route, and project= on GET /api/v2/issues (v2-in-project), held to its project,
// the largest for every reader but the restricted reader, who reads its one project, which no other
// form of GET /api/v2/issues is.
func TestTheV2TenfoldCountsHoldOneStatementForEachForm(t *testing.T) {
	const (
		outsideRule    = "select p.key from projects p where p.visibility = 'public'"
		bigProject     = "i.project_key = :'big_project'"
		readersProject = "i.project_key = (select r.key from readable r)"
	)
	listRules := map[v2Reader]string{
		v2RestrictedReader: "a.principal = '" + v2RestrictedReader.person + "'",
		v2WalkReader:       "a.principal = '" + v2WalkReader.person + "'",
	}
	forms := map[string]int{}
	var checks []string
	for _, s := range readCountStatements(t) {
		for _, m := range psqlVariablePattern.FindAllStringSubmatch(s.text, -1) {
			if !slices.Contains(v2TenfoldCountVariables, m[1]) {
				t.Errorf("%s's statement uses the variable %s, which v2_totals does not set", s.name, m[1])
			}
		}
		if strings.HasPrefix(s.name, "check:") {
			checks = append(checks, s.name)
			continue
		}
		forms[s.name]++
		changed := strings.HasSuffix(s.name, "-changed-after")
		if null := strings.Contains(s.text, "null::bigint as total"); null != changed {
			t.Errorf("%s's statement answers a null total %t, want %t (a changed_after form's alone)", s.name, null, changed)
		}
		if changed {
			continue
		}
		restricted := strings.Contains(s.name, "-"+v2RestrictedReader.mark)
		listed := v2Reader{}
		for reader := range listRules {
			if strings.Contains(s.name, "-"+reader.mark) {
				listed = reader
			}
		}
		every := strings.Contains(s.name, "-"+v2EveryProjectReader.mark) || strings.HasSuffix(s.name, "-pinned")
		outside, readable := strings.Contains(s.text, outsideRule), strings.Contains(s.text, "readable")
		otherList := false
		for reader, rule := range listRules {
			otherList = otherList || (reader != listed && strings.Contains(s.text, rule))
		}
		switch {
		case listed != (v2Reader{}) && (!readable || !strings.Contains(s.text, listRules[listed]) || outside || otherList):
			t.Errorf("%s's statement reads as %s, want the projects %s owns or is listed on", s.name, s.text, listed.person)
		case every && readable:
			t.Errorf("%s's statement reads as %s, want every project, with no readable projects", s.name, s.text)
		case listed == (v2Reader{}) && !every && (!outside || otherList):
			t.Errorf("%s's statement reads as %s, want the public projects (%s)", s.name, s.text, outsideRule)
		}
		want := ""
		switch {
		case strings.HasPrefix(s.name, "v2-project-") && restricted:
			want = readersProject
		case strings.HasPrefix(s.name, "v2-project-"), s.name == "v2-in-project":
			want = bigProject
		}
		for _, held := range []string{bigProject, readersProject} {
			if strings.Contains(s.text, held) != (held == want) {
				t.Errorf("%s's statement holds its issues to %q %t, want %t", s.name, held, strings.Contains(s.text, held), held == want)
			}
		}
	}
	corpusPath := filepath.Join(t.TempDir(), "corpus.json")
	writeFixtureJSON(t, corpusPath, testIssueListCorpus())
	rendered, err := issueListFormLines(issueListV2TenfoldMixName, corpusPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range concreteIssueListForms(rendered) {
		if forms[f.Form] != 1 {
			t.Errorf("%s holds %d statements of %s, want one", v2TenfoldCountsName, forms[f.Form], f.Form)
		}
		delete(forms, f.Form)
	}
	for name := range forms {
		t.Errorf("%s counts %s, which is no form of %s", v2TenfoldCountsName, name, issueListV2TenfoldMixName)
	}
	if !slices.Equal(checks, v2TenfoldCountChecks) {
		t.Errorf("%s checks %v, want %v", v2TenfoldCountsName, checks, v2TenfoldCountChecks)
	}
}

var productionSeed struct {
	sync.Mutex
	corpus     issuelistseed.Corpus
	counts     issueListCounts
	corpusFile []byte
}

var productionTemplate = storetest.Filled{Key: "loadtest.production", Fill: func(ctx context.Context, database *store.Store) error {
	dir, err := os.MkdirTemp("", "loadtest-production-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	out := filepath.Join(dir, issueListCorpusFileName)
	corpus, counts, err := seedIssueLists(ctx, database.Pool, issuelistseed.Production, out)
	if err != nil {
		return err
	}
	file, err := os.ReadFile(out)
	if err != nil {
		return err
	}
	productionSeed.Lock()
	defer productionSeed.Unlock()
	productionSeed.corpus, productionSeed.counts, productionSeed.corpusFile = corpus, counts, file
	return nil
}}

// TestTheV2TenfoldCountsCountWhatTheFormsKeep runs routes-INFRA-7548-v2-tenfold.counts.sql on
// Production's corpus (issuelistseed.Production) in a database of its own, beside the walk reader,
// the restricted reader and the private project as the Tenfold seed writes them
// (issuelistseed.WriteLargestProjectReader, writeRestrictedReader, writePrivateProject), its
// variables as v2_totals sets them (v2TenfoldCountValues): each statement runs and answers its
// row, every check of the readers 0, the changed_after forms null and every other form a count;
// and no statement reads its walk in a subplan that scans it again for each issue it tests
// (countWalkRescans), which at ten times the data would keep v2_totals from ending.
// Fifteen forms' counts equal a count made another way: the plain list's and the project's, the
// corpus's own sizes as its layout counted them in Go, the private project's issues left out of
// the list's, and so the every priority level forms' of the token reader on both routes and of
// person-7 on the list, which keep every issue they may read; status=in_progress's, the public
// projects' issues whose newest event that carries a status says in_progress, read from the event
// log rather than the issues' rows; ancestor='s on both routes, the issues whose parent chain
// climbs to the anchor within 32 links through public projects' issues alone, a walk up from each
// issue in place of the statement's walk down; open= (the corpus's open issues of each route, the
// private project's left out of the list's); advances= as person-7 (its largest priority's list);
// pinned= as person-0 (its pins); key= (its 100 keys less the private project's); and check_in= on
// both routes, the busiest session's active and paused check-ins, the private project's left out of
// the list's, where the same statement without its rule for a removed check-in counts more. The walk
// reader's priority=none counts the same on both routes, since it reads the largest project
// alone, and on each route its four levels without none and its priority=none add up to that
// project's issues, each of which resolves to a level or to none. route_status=no_holder's
// statement takes the listener's roster: with none, every open issue with a route of a public
// project; with the role its routes name held, those routed to a session; with that role held and
// every session its routes name reached, none.
// The cut: advances= of the token reader, on both routes, counts fewer issues than the same filter
// counts over the public projects' issues with their whole stored chains, since issues of the
// largest project hang under the private project's (privateProjectStatement). priority= of the
// token reader climbs the whole stored chain, whatever its reader may read, so on both routes it
// counts what priority=0 counts over those issues with their whole chains; as its control, its
// statement with the readable filter put back in its climb's step counts fewer, so the check tells
// a cut climb from a whole one. Each check of the readers fails as its control: person-1 on the
// private project's list, person-7 off it, the largest project private as well, person-10 on the
// largest project's list, and person-11 on the private project's list each make their check 1.
// Then a Dispatch built from this tree, started on the database, answers the first page of each
// form of the mix but the changed_after, route_status and claim=takeable forms, sent as the load
// client sends it as its reader (a token line with person-0's own token, as v2_totals reads it),
// with a total equal to the form's count; the board's asks, read marks and check-ins are written as
// on Tenfold's (issuelistseed.WriteBoard), so its open_asks=, unread= and check_in= forms count some
// issues and leave others out. The Job's v2-tenfold run proves the route_status and claim=takeable
// forms first-hand, since they read the listener's roster. It is a scale test, which the Job's
// scale-tests mode runs and CI skips (requireScaleTests); TestTheV2TenfoldCountsCountWhatTheFormsKeepOnTenth
// holds the same counts on Tenth's corpus, Production's shape at a tenth of its size.
func TestTheV2TenfoldCountsCountWhatTheFormsKeep(t *testing.T) {
	requireScaleTests(t)
	db := storetest.OpenFilled(t, productionTemplate)
	productionSeed.Lock()
	corpus := productionSeed.corpus
	productionSeed.Unlock()
	tenfoldCountsCountWhatTheFormsKeep(t, db, corpus)
}

func TestTheV2TenfoldCountsCountWhatTheFormsKeepOnTenth(t *testing.T) {
	db := storetest.Open(t)
	corpus, err := issuelistseed.Seed(context.Background(), db.Pool, issuelistseed.Tenth)
	if err != nil {
		t.Fatal(err)
	}
	tenfoldCountsCountWhatTheFormsKeep(t, db, corpus)
}

func tenfoldCountsCountWhatTheFormsKeep(t *testing.T, db *store.Store, corpus issuelistseed.Corpus) {
	t.Helper()
	ctx := context.Background()
	if err := issuelistseed.WriteLargestProjectReader(ctx, db.Pool, corpus); err != nil {
		t.Fatal(err)
	}
	if _, err := writeRestrictedReader(ctx, db.Pool, corpus); err != nil {
		t.Fatal(err)
	}
	private, err := writePrivateProject(ctx, db.Pool, corpus)
	if err != nil {
		t.Fatal(err)
	}
	corpus.PrivateProject = private.Key
	if corpus, err = issuelistseed.WriteBoard(ctx, db.Pool, corpus); err != nil {
		t.Fatal(err)
	}
	t.Logf("the private project: %s, %d issues (%d open); the board: %d open asks, %d read marks, %d check-ins of %s", private.Key, private.Issues, private.Open, corpus.OpenAsks, corpus.ReadMarks, corpus.CheckIns, corpus.CheckInSession)
	values := v2TenfoldCountValues(t, corpus)
	type rowQuerier interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}
	render := func(s countStatement, values map[string]string) string {
		return psqlVariablePattern.ReplaceAllStringFunc(s.text, func(m string) string {
			return "'" + strings.ReplaceAll(values[psqlVariablePattern.FindStringSubmatch(m)[1]], "'", "''") + "'"
		})
	}
	run := func(q rowQuerier, s countStatement, values map[string]string) (string, *int64) {
		t.Helper()
		text := render(s, values)
		var row string
		var total *int64
		if err := q.QueryRow(ctx, text).Scan(&row, &total); err != nil {
			t.Fatalf("the statement of %s: %v\n%s", s.name, err, text)
		}
		return row, total
	}
	got := map[string]*int64{}
	statements := map[string]countStatement{}
	for _, s := range readCountStatements(t) {
		row, total := run(db.Pool, s, values)
		got[row], statements[row] = total, s
		switch {
		case strings.HasPrefix(row, "check:") && (total == nil || *total != 0):
			t.Errorf("%s answers %v over its corpus, want 0", row, total)
		case strings.HasSuffix(row, "-changed-after") && total != nil:
			t.Errorf("%s answers %d, want null", row, *total)
		case !strings.HasSuffix(row, "-changed-after") && total == nil:
			t.Errorf("%s answers null, want a count", row)
		}
		if total != nil {
			t.Logf("%s: %d", row, *total)
		}
		if rescans := countWalkRescans(t, ctx, db.Pool, render(s, values)); len(rescans) > 0 {
			t.Errorf("%s reads %s, a subplan Postgres does not hash at work_mem 64kB, so it scans the walk again for each issue it tests", row, strings.Join(rescans, " and "))
		}
	}
	other := func(what, statement string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := db.Pool.QueryRow(ctx, statement, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return n
	}
	byEvents := other("the public projects' issues whose newest status event says in_progress", `
		select count(*) from (
			select distinct on (e.issue_key) e.payload->>'status' as status
			from events e join issues i on i.key = e.issue_key join projects p on p.key = i.project_key
			where e.payload ? 'status' and p.visibility = 'public'
			order by e.issue_key, e.seq desc
		) newest
		where newest.status = 'in_progress'`)
	climbs := func(project string) int64 {
		return other("the issues whose chain climbs to "+corpus.LargestSubtree+" through public projects", `
			with recursive up as (
				select i.key as start, i.parent_key as above, 1 as depth
				from issues i join projects ip on ip.key = i.project_key
				where ip.visibility = 'public' and i.parent_key is not null and ($2 = '' or i.project_key = $2)
				union all
				select u.start, p.parent_key, u.depth + 1
				from up u join issues p on p.key = u.above join projects pp on pp.key = p.project_key
				where pp.visibility = 'public' and p.parent_key is not null and u.depth < 32
			)
			select count(distinct u.start) from up u join issues a on a.key = u.above join projects ap on ap.key = a.project_key
			where u.above = $1 and ap.visibility = 'public'`, corpus.LargestSubtree, project)
	}
	keysRead := 0
	for _, key := range corpus.Keys {
		if !strings.HasPrefix(key, private.Key+"-") {
			keysRead++
		}
	}
	const liveCheckIn = " and c.state <> 'removed'"
	liveCheckIns := func(which string, args ...any) int64 {
		return other("the busiest session's active and paused check-ins", `
			select count(*) from check_ins c join projects p on p.key = c.project_key
			where c.session_id = $1 and c.state = any('{active,paused}') and `+which, append([]any{corpus.CheckInSession}, args...)...)
	}
	count := func(row string) int64 {
		if got[row] == nil {
			t.Fatalf("the counts answered no count of %s", row)
		}
		return *got[row]
	}
	for _, c := range []struct {
		row  string
		want int64
	}{
		{"v2-plain", int64(corpus.Issues - private.Issues)},
		{"v2-project-plain", int64(corpus.Projects[0].Issues)},
		{"v2-priority-all", int64(corpus.Issues - private.Issues)},
		{"v2-project-priority-all", int64(corpus.Projects[0].Issues)},
		{"v2-listed-priority-all", int64(corpus.Issues)},
		{"v2-status", byEvents},
		{"v2-ancestor", climbs("")},
		{"v2-project-ancestor", climbs(corpus.LargestProject)},
		{"v2-open", int64(corpus.Open - private.Open)},
		{"v2-project-open", int64(corpus.Projects[0].Open)},
		{"v2-listed-advances", int64(corpus.Priorities[0].Issues)},
		{"v2-pinned", int64(corpus.Pinned)},
		{"v2-keys", int64(keysRead)},
		{"v2-check-in", liveCheckIns("p.visibility = 'public'")},
		{"v2-project-check-in", liveCheckIns("p.key = $2", corpus.LargestProject)},
	} {
		if n := count(c.row); n != c.want || n == 0 {
			t.Errorf("%s counts %d, and another way counts %d", c.row, n, c.want)
		}
	}
	for _, row := range []string{"v2-check-in", "v2-project-check-in"} {
		removed := statements[row]
		if removed.text = strings.Replace(removed.text, liveCheckIn, "", 1); removed.text == statements[row].text {
			t.Fatalf("%s's statement holds no rule %q", row, liveCheckIn)
		}
		if _, n := run(db.Pool, removed, values); n == nil || *n <= count(row) {
			t.Errorf("%s counts %d, and no more with the removed check-ins, so its count does not show that it leaves them out", row, count(row))
		}
	}
	if list, project := count("v2-walk-priority-none"), count("v2-project-walk-priority-none"); list != project || list == 0 {
		t.Errorf("the walk reader's priority=none counts %d on the list and %d on %s, which is all it reads", list, project, corpus.LargestProject)
	}
	for _, route := range []string{"v2-", "v2-project-"} {
		levels, none := count(route+"walk-priority-levels"), count(route+"walk-priority-none")
		if levels == 0 || levels+none != int64(corpus.Projects[0].Issues) {
			t.Errorf("the walk reader's four levels count %d and its priority=none %d on %s..., and %s holds %d issues", levels, none, route, corpus.LargestProject, corpus.Projects[0].Issues)
		}
	}

	var roles, sessions []string
	if err := db.Pool.QueryRow(ctx, `
		select coalesce(array_agg(distinct substr(route, 6)) filter (where route like 'role:%'), '{}'),
		       coalesce(array_agg(distinct substr(route, 9)) filter (where route like 'session:%'), '{}')
		from issues where route is not null`).Scan(&roles, &sessions); err != nil {
		t.Fatal(err)
	}
	if len(roles) != 1 || len(sessions) == 0 {
		t.Fatalf("the corpus routes to the roles %v and %d sessions, want one role and some sessions", roles, len(sessions))
	}
	routed := func(prefix string) int64 {
		return other("the public projects' open issues routed "+prefix, `
			select count(*) from issues i join projects p on p.key = i.project_key
			where p.visibility = 'public' and i.closed_at is null and i.route like $1 || '%'`, prefix)
	}
	held := maps.Clone(values)
	held["held_roles"] = "{" + roles[0] + "}"
	reached := maps.Clone(held)
	reached["reached_sessions"] = "{" + strings.Join(sessions, ",") + "}"
	for _, c := range []struct {
		what   string
		values map[string]string
		want   int64
	}{
		{"no roster", values, routed("")},
		{"role " + roles[0] + " held", held, routed("session:")},
		{"role " + roles[0] + " held and every session reached", reached, 0},
	} {
		if _, n := run(db.Pool, statements["v2-route-status"], c.values); n == nil || *n != c.want {
			t.Errorf("route_status=no_holder over %s counts %v, want %d", c.what, n, c.want)
		}
	}
	if routed("") == 0 || routed("session:") == 0 || routed("session:") == routed("") {
		t.Errorf("the corpus's open routed issues are %d, %d of them to a session: the roster's three cases do not differ", routed(""), routed("session:"))
	}

	whole := map[string]int64{}
	for _, project := range []string{"", corpus.LargestProject} {
		route := "v2-"
		if project != "" {
			route = "v2-project-"
		}
		whole[route+"priority"] = other("priority=0 with whole chains", `
			with recursive climb as (
				select i.key as start, i.parent_key, i.priority, 0 as depth from issues i
				union all
				select c.start, p.parent_key, p.priority, c.depth + 1
				from climb c join issues p on p.key = c.parent_key
				where c.priority is null and c.depth < 32
			)
			select count(*) from issues i join projects p on p.key = i.project_key
			where p.visibility = 'public' and ($1 = '' or i.project_key = $1) and i.key in (select start from climb where priority = 0)`, project)
		whole[route+"advances"] = other("advances= with whole chains", `
			with recursive stated as (
				select distinct on (t.from_id) t.from_id as key, t.asserted
				from priority_tuples t
				where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = $2
				order by t.from_id, t.seq desc
			), below as (
				select s.key, 0 as depth from stated s where s.asserted
				union all
				select c.key, b.depth + 1 from below b join issues c on c.parent_key = b.key where b.depth < 32
			)
			select count(*) from issues i join projects p on p.key = i.project_key
			where p.visibility = 'public' and ($1 = '' or i.project_key = $1) and i.key in (select key from below)`, project, corpus.Priorities[0].ID)
	}
	const climbStep = "where c.priority is null and c.depth < 32"
	for _, route := range []string{"v2-", "v2-project-"} {
		if row := route + "advances"; count(row) >= whole[row] {
			t.Errorf("%s counts %d, and %d with whole chains: no chain of its issues crosses the private project %s, so the count does not show the cut", row, count(row), whole[row], private.Key)
		}
		row := route + "priority"
		if n := count(row); n != whole[row] {
			t.Errorf("%s counts %d, and %d with whole chains: priority= climbs the whole stored chain, whatever its reader may read", row, n, whole[row])
		}
		cut := statements[row]
		cut.text = strings.Replace(cut.text, climbStep, climbStep+" and p.project_key in (select r.key from readable r)", 1)
		if cut.text == statements[row].text {
			t.Fatalf("%s's statement holds no climb step %q", row, climbStep)
		}
		if _, n := run(db.Pool, cut, values); n == nil || *n >= whole[row] {
			t.Errorf("%s with the readable filter back in its climb counts %v, and %d with whole chains: no chain of its issues crosses the private project %s, so the check does not tell a cut climb", row, n, whole[row], private.Key)
		}
	}

	for _, c := range []struct{ what, change, row string }{
		{"person-1 on the private project's list", `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('` + private.Key + `', 'person', 'person-1', '{"kind": "user", "id": "person-0"}')`, "check:token-readers-see-all-but-the-private-project"},
		{"person-7 off the private project's list", `delete from project_access where project_key = '` + private.Key + `' and principal = 'person-7'`,
			"check:every-project-readers-see-every-project"},
		{corpus.LargestProject + " private as well", `update projects set visibility = 'private' where key = '` + corpus.LargestProject + `'`, "check:private-projects"},
		{"person-10 on " + corpus.LargestProject + "'s list", `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('` + corpus.LargestProject + `', 'person', 'person-10', '{"kind": "user", "id": "person-0"}')`, "check:restricted-reader-reads-one-project"},
		{"person-11 on the private project's list", `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('` + private.Key + `', 'person', 'person-11', '{"kind": "user", "id": "person-0"}')`, "check:walk-reader-reads-the-largest-project-alone"},
	} {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, c.change); err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		if _, n := run(tx, statements[c.row], values); n == nil || *n != 1 {
			t.Errorf("%s with %s answers %v, want 1", c.row, c.what, n)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}

	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	if err := bindIssueList(corpus, "the test's corpus", mix); err != nil {
		t.Fatal(err)
	}
	const readers = 4
	a := newAPI(startIssueListDispatch(t, db.Pool.Config().ConnString()), issueListAgentToken, readers)
	tokens, err := mintTokens(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	var reads errgroup.Group
	reads.SetLimit(readers)
	defer func() { _ = reads.Wait() }()
	for _, aggregate := range mix.Routes {
		requests := []route{aggregate}
		if aggregate.cycle != nil {
			requests = aggregate.cycle.routes
		}
		for _, rt := range requests {
			if strings.HasSuffix(rt.Caller, "-changed-after") || strings.Contains(rt.Template, "route_status=") || strings.Contains(rt.Template, "claim=takeable") {
				continue
			}
			as := who{person: rt.person}
			if rt.Identity == identityToken {
				as = who{token: tokens[issuelistseed.Login(0)]}
			}
			path, want := rt.render(seedIssue{}, "", nil, ""), count(rt.Caller)
			reads.Go(func() error {
				res := rt.call(ctx, a, path, as, "")
				var page struct {
					Total *int64 `json:"total"`
				}
				if res.err != nil || res.status != http.StatusOK || json.Unmarshal(res.body, &page) != nil || page.Total == nil {
					t.Errorf("%s: GET %s answered %d with no total (%v): %s", rt.Caller, path, res.status, res.err, trunc(res.body))
				} else if *page.Total != want {
					t.Errorf("%s: GET %s as %s answered the total %d, and its count by SQL is %d", rt.Caller, path, rt.Identity, *page.Total, want)
				}
				return nil
			})
		}
	}
}

// TestTheIssueListMixRefusesAWrongWordByItsLine: a form's line takes an encoding of identity or
// gzip and then trees alone, and a fixed person's identity a login as the stack's people are
// named; any other word, trees before an encoding, a word past trees, person: with no login or a
// malformed one and a placeholder the issue list does not fill are refused by their line. A corpus
// that holds no value of a placeholder a line uses is refused naming it, and so is a pinned=true
// line whose person is not the one who pins the corpus's issues, or is drawn, naming both.
func TestTheIssueListMixRefusesAWrongWordByItsLine(t *testing.T) {
	for name, line := range map[string]string{
		"an unknown encoding":      "1 v1-x token GET /api/v1/issues br",
		"trees before an encoding": "1 v1-x token GET /api/v1/issues trees identity",
		"a word other than trees":  "1 v1-x token GET /api/v1/issues gzip tree",
		"a word past trees":        "1 v1-x token GET /api/v1/issues gzip trees again",
		"an unknown placeholder":   "1 v1-x token GET /api/v1/issues?project={il_huge_project} identity",
		"person: with no login":    "1 v1-x person: GET /api/v1/issues?pinned=true gzip trees",
		"a malformed login":        "1 v1-x person:Person-0 GET /api/v1/issues?pinned=true gzip trees",
		"a login with no number":   "1 v1-x person:person- GET /api/v1/issues?pinned=true gzip trees",
		"a token of a fixed login": "1 v1-x token:person-0 GET /api/v1/issues identity",
		"a cycle without offset":   "1 v2-x token GET /api/v2/issues?priority=0 identity cycle-priority",
		"a cycle with own":         "1 v2-x token GET /api/v2/issues?advances={il_largest_priority}&own=true&offset={il_page_offset} identity cycle-advances",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseRouteMix("test", "# header\n1 other agent GET /api/v1/projects\n"+line+"\n")
			var lineErr *routeMixError
			if !errors.As(err, &lineErr) || lineErr.Line != 3 {
				t.Fatalf("%q was refused with %v, want a refusal of line 3", line, err)
			}
		})
	}
	mix := mustMix(t, "1 v1-x token GET /api/v1/issues?project={il_project_2243} identity\n")
	corpus := testIssueListCorpus()
	corpus.ProjectOf2243 = ""
	if err := bindIssueList(corpus, "corpus.json", mix); err == nil || !strings.Contains(err.Error(), "{il_project_2243}") {
		t.Fatalf("a corpus with no project of 2,243 issues was bound with %v, want a refusal naming {il_project_2243}", err)
	}
	for line, reader := range map[string]string{
		"1 v1-pinned person:person-3 GET /api/v1/issues?pinned=true gzip trees\n": "person-3",
		"1 v1-pinned person GET /api/v1/issues?pinned=true gzip trees\n":          "a person drawn for each request",
	} {
		err := bindIssueList(testIssueListCorpus(), "corpus.json", mustMix(t, line))
		if err == nil || !strings.Contains(err.Error(), "the pins of "+reader) || !strings.Contains(err.Error(), `"person-0" (pinned_by)`) {
			t.Errorf("%q over a corpus person-0 pins was bound with %v, want a refusal naming %s and person-0", line, err, reader)
		}
	}
	if err := bindIssueList(testIssueListCorpus(), "corpus.json", mustMix(t, "1 v1-pinned person:person-0 GET /api/v1/issues?pinned=true gzip trees\n")); err != nil {
		t.Fatalf("the pinned line read as the corpus's pinner was refused: %v", err)
	}
}

func TestANumberedRequestOfAFormReachesBothJudges(t *testing.T) {
	t.Parallel()
	var agents []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents = append(agents, r.UserAgent())
		_, _ = w.Write([]byte(`{"items":[],"total":0,"offset":0}`))
	}))
	defer srv.Close()
	mix := mustMix(t, "1 v2-list token GET /api/v2/issues?limit=50 identity\n"+
		"1 v2-level token GET /api/v2/issues?priority=0&limit=2&offset={il_page_offset} identity cycle-priority\n")
	corpus := testIssueListCorpus()
	if err := bindIssueList(corpus, "corpus.json", mix); err != nil {
		t.Fatal(err)
	}
	a := newAPI(srv.URL, "token", 1)
	window := &requestWindow{requests: map[uint64]windowRequest{}, lines: map[string]latencyWindowRoute{}}
	for i := range mix.Routes {
		rt := mix.Routes[i].nextRequest()
		seq := uint64(i + 1)
		window.requests[seq] = windowRequest{name: rt.Name, answered: true}
		rt.send(t.Context(), a, rt.render(seedIssue{}, "", nil, ""), who{token: "dsp_token"}, "loadgen/1 issue-lists "+strconv.FormatUint(seq, 10))
	}
	forms := []string{"v2-list", "v2-level/0/0/-1/2"}
	if len(agents) != len(forms) {
		t.Fatalf("the server got %d requests, want %d", len(agents), len(forms))
	}
	for i, agent := range agents {
		if form, ok := issueListFormOf(agent); !ok || form != forms[i] {
			t.Errorf("the access log's judge reads %q as the form %q (%t), want %q", agent, form, ok, forms[i])
		}
		if in, err := window.match(requestLine{agent: agent}); err != nil || !in {
			t.Errorf("the window's judge does not count %q: in %t, %v", agent, in, err)
		}
	}
	for _, agent := range []string{"loadgen/1 issue-lists 3", "loadgen/1 issue-lists 3 " + conditionalAgent, "curl/8.5"} {
		if form, ok := issueListFormOf(agent); ok {
			t.Errorf("the access log's judge reads %q as the form %q, want none", agent, form)
		}
	}
}

// TestTheRouteMixReadsEachRowsGroupAndRefusesAMalformedMarker: a row whose last word is a group
// marker, group=<n> with n a whole number from 1 and no leading zero, is in group n, its value
// cycle's requests too, and a row with none runs throughout (group 0); the mix's weight is summed
// for each group. A marker of no number, of 0, with a leading zero or a sign, with no value, or
// anywhere but the row's last word is refused by its line, naming the marker, and a mix whose
// groups skip a number is refused, naming the group with no row, since its groups run one after
// another from group 1.
func TestTheRouteMixReadsEachRowsGroupAndRefusesAMalformedMarker(t *testing.T) {
	mix := mustMix(t, "1 v2-plain token GET /api/v2/issues?limit=250&offset={il_page_offset} identity\n"+
		"1 v2-priority token GET /api/v2/issues?priority=0&limit=250&offset={il_page_offset} identity cycle-priority group=2\n"+
		"1 v2-open token GET /api/v2/issues?open=true&limit=250&offset={il_page_offset} identity group=1\n"+
		"2 other agent GET /api/v1/projects group=2\n")
	want := map[string]int{"v2-plain": 0, "v2-priority": 2, "v2-open": 1, "other": 2}
	for _, rt := range mix.Routes {
		if rt.Group != want[rt.Caller] {
			t.Errorf("%s is in group %d, want %d", rt.Name, rt.Group, want[rt.Caller])
		}
	}
	for _, request := range mix.Routes[1].cycle.routes {
		if request.Group != 2 {
			t.Errorf("the value %s of v2-priority is in group %d, want its row's 2", request.value, request.Group)
		}
	}
	if mix.groupCount() != 2 || !slices.Equal(mix.groups, []float64{1, 1, 3}) {
		t.Errorf("the mix holds %d groups weighing %v, want 2 and [1 1 3] beside the rows throughout", mix.groupCount(), mix.groups)
	}
	for name, line := range map[string]string{
		"a marker of no number":        "1 v2-x token GET /api/v2/issues identity group=x",
		"group 0":                      "1 v2-x token GET /api/v2/issues identity group=0",
		"a leading zero":               "1 v2-x token GET /api/v2/issues identity group=01",
		"a sign":                       "1 v2-x token GET /api/v2/issues identity group=+1",
		"no value":                     "1 v2-x token GET /api/v2/issues identity group=",
		"two markers":                  "1 v2-x token GET /api/v2/issues identity group=1 group=1",
		"a marker before the encoding": "1 v2-x token GET /api/v2/issues group=1 identity",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseRouteMix("test", "# header\n1 other agent GET /api/v1/projects\n"+line+"\n")
			var lineErr *routeMixError
			if !errors.As(err, &lineErr) || lineErr.Line != 3 || !strings.Contains(lineErr.Reason, "group marker") {
				t.Fatalf("%q was refused with %v, want a refusal of line 3 naming its group marker", line, err)
			}
		})
	}
	_, err := parseRouteMix("test", "1 a agent GET /api/v1/projects group=1\n1 b agent GET /api/v1/projects/{project} group=3\n")
	if err == nil || !strings.Contains(err.Error(), "group 2 has no row") {
		t.Fatalf("a mix of groups 1 and 3 was parsed with %v, want a refusal naming group 2", err)
	}
}

// TestTheIssueListFormsCommandRendersEachFormAsTheLoadClientSendsIt holds `loadgen
// issue-list-forms` (issueListFormLines), whose lines the Job's EXPLAIN of each form sends, to the
// load client's own render over the corpus file the seed writes: a line for each form of
// routes-INFRA-7548.txt in the mix's order, at its rate; its path as route.render writes it after
// bindIssueList, with no placeholder left (the corpus's values, the 100 keys, the changed_after
// line's seed cursor, the subtree's project); its identity, with the one person of a
// person:<login> line; its encoding and trees; and the priority page's two forms marked. A corpus
// that names no cursor, or whose subtree's root holds no '-' and so names no project, is refused,
// as `loadgen run` refuses it.
func TestTheIssueListFormsCommandRendersEachFormAsTheLoadClientSendsIt(t *testing.T) {
	corpusFile := func(c issuelistseed.Corpus) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), issueListCorpusFileName)
		writeFixtureJSON(t, path, c)
		return path
	}
	forms, err := issueListFormLines(issueListMixName, corpusFile(testIssueListCorpus()))
	if err != nil {
		t.Fatal(err)
	}
	mix, err := loadRouteMix(issueListMixName)
	if err != nil {
		t.Fatal(err)
	}
	if len(forms) != len(mix.Routes) || len(forms) != len(issueListForms) {
		t.Fatalf("printed %d forms of the mix's %d lines, want one for each of the table's %d", len(forms), len(mix.Routes), len(issueListForms))
	}
	for i, got := range forms {
		f, rt := issueListForms[i], mix.Routes[i]
		ident := string(f.identity)
		if person := issueListFixedPeople[f.name]; person != "" {
			ident += ":" + person
		}
		encoding := encodingIdentity
		if f.gzip {
			encoding = encodingGzip
		}
		priorityPage := f.name == "v1-advances" || f.name == "v1-advances-open"
		if got.Form != f.name || got.Rate != rt.Weight || got.Identity != ident || got.Encoding != encoding || got.Trees != f.trees || got.PriorityPage != priorityPage {
			t.Errorf("line %d printed %+v, want the form %s at %g a second as %s in %s, trees %t, priority page %t", i, got, f.name, rt.Weight, ident, encoding, f.trees, priorityPage)
		}
		if base, _, _ := strings.Cut(f.template, "{"); strings.ContainsAny(got.Path, "{}") || !strings.HasPrefix(got.Path, base) {
			t.Errorf("%s printed the path %q, want %s's with every placeholder filled", f.name, got.Path, f.template)
		}
	}
	paths := map[string]string{}
	for _, f := range forms {
		paths[f.Form] = f.Path
	}
	for form, want := range map[string]string{
		"v1-big-poll":         "/api/v1/issues?project=P01&updated_since=2026-11-12T09%3A30%3A00Z&limit=50",
		"v1-advances":         "/api/v1/issues?advances=priority-01",
		"v2-project-ancestor": "/api/v2/projects/P02/issues?ancestor=P02-17",
		"v2-changed-after":    "/api/v2/issues?changed_after=47000",
	} {
		if paths[form] != want {
			t.Errorf("%s printed the path %q, want %q", form, paths[form], want)
		}
	}
	if got := strings.Count(paths["v2-keys"], "key="); got != 100 {
		t.Errorf("v2-keys printed %d key= pairs, want the corpus's 100", got)
	}
	noCursor, noProject := testIssueListCorpus(), testIssueListCorpus()
	noCursor.ChangedAfter, noProject.Subtree869 = 0, "P0217"
	for hole, c := range map[string]issuelistseed.Corpus{changedAfterHole: noCursor, "il_subtree_869_project": noProject} {
		if _, err := issueListFormLines(issueListMixName, corpusFile(c)); err == nil || !strings.Contains(err.Error(), "{"+hole+"}") {
			t.Errorf("a corpus with no value of {%s} printed the forms with %v, want a refusal naming it", hole, err)
		}
	}
}

// TestTheLoadClientSendsEachFormsHeadersAndReadsItsBody: against a stand-in server, an identity
// form sends no Accept-Encoding and a gzip form Accept-Encoding: gzip with Dispatch-Trees: 1, each
// with the User-Agent loadgen-issue-list/<form>, and a line of person:<login> sends every request
// as that one person in the identity header, with no bearer; each reads its body to the last byte,
// as the bytes came over the wire, and keeps none of a 2xx listing; a body that ends early is
// counted apart from a transport error and from a status, each of which the route's summary counts
// on its own; the forms' client waits above the stream's bound (issues.DefaultIssueStreamBound, read
// from its source), while every other route is sent as it always was: Go's own Accept-Encoding and
// User-Agent, its answer decoded, under 30 s.
func TestTheLoadClientSendsEachFormsHeadersAndReadsItsBody(t *testing.T) {
	listing := bytes.Repeat([]byte(`{"key":"P01-1","title":"A title of the stand-in's listing"},`), 40000)
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	if _, err := zw.Write(listing); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	type sent struct{ encoding, trees, agent, user, bearer string }
	var mu sync.Mutex
	got := map[string]sent{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got[r.URL.Path+"?"+r.URL.RawQuery] = sent{r.Header.Get("Accept-Encoding"), r.Header.Get(dispatchTreesHeader), r.Header.Get("User-Agent"),
			r.Header.Get("X-Dispatch-User"), r.Header.Get("Authorization")}
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/issues":
			if r.Header.Get("Accept-Encoding") == encodingGzip {
				w.Header().Set("Content-Encoding", encodingGzip)
				_, _ = w.Write(zipped.Bytes())
				return
			}
			_, _ = w.Write(listing)
		case "/cut":
			_, _ = w.Write(listing[:len(listing)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		case "/busy":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"busy","code":"OVERLOADED"}`))
		}
	}))
	defer srv.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().String()
	_ = listener.Close()

	mix := mustMix(t, strings.Join([]string{
		"1 v1-scripts token GET /api/v1/issues?project=P01 identity",
		"1 v1-web person:person-4 GET /api/v1/issues?pinned=true gzip trees",
		"1 v1-cut token GET /cut identity",
		"1 v1-busy token GET /busy identity",
		"1 v1-gone token GET /gone identity",
		"1 pod agent GET /api/v1/issues?project=P02",
	}, "\n"))
	a, gone := newAPI(srv.URL, "token", 4), newAPI("http://"+closed, "token", 1)
	cfg := runConfig{tokens: personTokens{}}
	for n := range routePeople {
		cfg.tokens[routePerson(n)] = "dsp_token_of_" + routePerson(n)
	}
	rng := rand.New(rand.NewPCG(3, 7))
	ctx := context.Background()
	results := map[string]callResult{}
	var recs []reqRec
	for i := range mix.Routes {
		rt := &mix.Routes[i]
		client := a
		if rt.Caller == "v1-gone" {
			client = gone
		}
		res, cursor := rt.send(ctx, client, rt.render(seedIssue{}, "", nil, ""), cfg.requestIdentity(rt, rng), "")
		if cursor != "" {
			t.Errorf("%s has no cursor, and its answer moved one: %q", rt.Name, cursor)
		}
		results[rt.Caller] = res
		recs = append(recs, requestRecord(rt, res, cursor))
	}

	for _, c := range []struct {
		path string
		want sent
	}{
		{"/api/v1/issues?project=P01", sent{encoding: "", trees: "", agent: issueListUserAgent + "v1-scripts"}},
		{"/api/v1/issues?pinned=true", sent{encoding: encodingGzip, trees: "1", agent: issueListUserAgent + "v1-web", user: "person-4"}},
		{"/cut?", sent{encoding: "", trees: "", agent: issueListUserAgent + "v1-cut"}},
		{"/api/v1/issues?project=P02", sent{encoding: encodingGzip, trees: "", agent: "Go-http-client/1.1", bearer: "Bearer token"}},
	} {
		seen := got[c.path]
		if c.want.user == "" && c.want.bearer == "" {
			if login, ok := strings.CutPrefix(seen.bearer, "Bearer dsp_token_of_"); !ok || !strings.HasPrefix(login, "person-") || seen.user != "" {
				t.Errorf("GET %s was sent as %q with bearer %q, want a person's own token and no identity header", c.path, seen.user, seen.bearer)
			}
			seen.bearer = ""
		}
		if seen != c.want {
			t.Errorf("GET %s was sent with Accept-Encoding %q, Dispatch-Trees %q, User-Agent %q, as %q with bearer %q, want %q, %q, %q, as %q with bearer %q",
				c.path, seen.encoding, seen.trees, seen.agent, seen.user, seen.bearer, c.want.encoding, c.want.trees, c.want.agent, c.want.user, c.want.bearer)
		}
	}
	for range 50 {
		if id := cfg.requestIdentity(&mix.Routes[1], rng); id != (who{person: "person-4"}) {
			t.Fatalf("a request of person:person-4 was sent as %+v, want person-4 in the identity header every time", id)
		}
	}
	if res := results["v1-scripts"]; res.err != nil || res.status != http.StatusOK || res.bytes != int64(len(listing)) || res.body != nil || res.cut {
		t.Errorf("the identity form read %d of %d bytes (status %d, %d kept, cut %t, %v), want every byte read and none kept", res.bytes, len(listing), res.status, len(res.body), res.cut, res.err)
	}
	if res := results["v1-web"]; res.err != nil || res.bytes != int64(zipped.Len()) || res.body != nil {
		t.Errorf("the gzip form read %d of the %d gzipped bytes (%d kept, %v), want every byte as it came, none kept", res.bytes, zipped.Len(), len(res.body), res.err)
	}
	if res := results["v1-cut"]; !res.cut || res.err == nil || res.status != http.StatusOK || res.bytes == 0 || res.bytes >= int64(len(listing)) {
		t.Errorf("a body cut after %d bytes read as cut %t, status %d, %d bytes, %v; want an early end after its status", len(listing)/2, res.cut, res.status, res.bytes, res.err)
	}
	if res := results["v1-busy"]; res.cut || res.status != http.StatusServiceUnavailable || res.code != "OVERLOADED" {
		t.Errorf("a 503 read as status %d, code %q, cut %t; want its status and its code", res.status, res.code, res.cut)
	}
	if res := results["v1-gone"]; res.cut || res.err == nil || res.status != 0 {
		t.Errorf("a refused dial read as status %d, cut %t, %v; want a transport error", res.status, res.cut, res.err)
	}
	if res := results["pod"]; res.err != nil || !bytes.Equal(res.body, listing) || res.bytes != 0 || res.cut {
		t.Errorf("a route that is no form kept %d of the %d decoded bytes (%d counted, %v), want its answer decoded and kept as always", len(res.body), len(listing), res.bytes, res.err)
	}

	summary := summarizeRequests(recs, 0, nil, 0, 0)
	for _, c := range []struct {
		caller                         string
		earlyEnds, transport, failures int
		status                         string
	}{
		{"v1-scripts", 0, 0, 0, "200"},
		{"v1-web", 0, 0, 0, "200"},
		{"v1-cut", 1, 0, 1, "200"},
		{"v1-busy", 0, 0, 1, "503"},
		{"v1-gone", 0, 1, 1, "0"},
	} {
		name := ""
		for _, rt := range mix.Routes {
			if rt.Caller == c.caller {
				name = rt.Name
			}
		}
		rs := summary.Routes[name]
		if rs.EarlyEnds != c.earlyEnds || rs.TransportErrors != c.transport || rs.Failures != c.failures || rs.Status[c.status] != 1 {
			t.Errorf("%s is summarized as %d early ends, %d transport errors, %d failures and status %v, want %d, %d, %d and one %s",
				name, rs.EarlyEnds, rs.TransportErrors, rs.Failures, rs.Status, c.earlyEnds, c.transport, c.failures, c.status)
		}
	}
	if summary.OK2xx != 3 {
		t.Errorf("%d answers are counted 2xx, want the two whole listings of the forms and the route's: an early end is none", summary.OK2xx)
	}

	if bound := apiissues.DefaultIssueStreamBound; a.forms.Timeout != issueListTimeout || issueListTimeout <= bound || a.client.Timeout != 30*time.Second {
		t.Fatalf("the forms' client waits %v (issueListTimeout %v) and every other route's %v, want above the stream's %v bound (api.DefaultIssueStreamBound), and 30 s", a.forms.Timeout, issueListTimeout, a.client.Timeout, bound)
	}
}

type changedAfterPage struct {
	status   int
	body     []byte
	through  int64
	complete bool
	largest  int64
}

func readChangedAfterPage(t *testing.T, name string, status int) changedAfterPage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "changedafter", name))
	if err != nil {
		t.Fatal(err)
	}
	p := changedAfterPage{status: status, body: b}
	if status != http.StatusOK {
		return p
	}
	var page struct {
		Items []struct {
			LastEventID int64 `json:"last_event_id"`
		} `json:"items"`
		ChangedThrough  int64 `json:"changed_through"`
		ChangedComplete bool  `json:"changed_complete"`
	}
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	p.through, p.complete = page.ChangedThrough, page.ChangedComplete
	for _, item := range page.Items {
		p.largest = max(p.largest, item.LastEventID)
	}
	return p
}

type pageServer struct {
	mu     sync.Mutex
	pages  []changedAfterPage
	cursor []string
	at     []time.Time
}

func (s *pageServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	page := s.pages[min(len(s.cursor), len(s.pages)-1)]
	s.cursor = append(s.cursor, r.URL.Query().Get("changed_after"))
	s.at = append(s.at, time.Now())
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(page.status)
	_, _ = w.Write(page.body)
}

func (s *pageServer) sent() ([]string, []time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cursor), slices.Clone(s.at)
}

// TestTheLoadClientSendsTheNextCursorFromChangedThrough: a changed_after line sends as each
// request's cursor the changed_through of its newest answer, the first the corpus's: over the
// pages Dispatch answered (testdata/changedafter), the next cursor is each page's changed_through,
// never its largest item's last_event_id, the horizon after the final page, and after the base's
// refusal (base-refused.json, 400 QUERY_KEY_UNKNOWN) the seed cursor again, with one refusal and
// no fault counted. Driven by the step's own generator at 1 request a second, across three
// incomplete pages and then a complete one, the line sends exactly the requests its schedule
// offers, each in its own slot and none sooner, so a read on from an incomplete page waits for
// the line's next slot as a poll does.
func TestTheLoadClientSendsTheNextCursorFromChangedThrough(t *testing.T) {
	full := readChangedAfterPage(t, "full.json", http.StatusOK)
	examinedNone := readChangedAfterPage(t, "examined-none.json", http.StatusOK)
	final := readChangedAfterPage(t, "final-with-item.json", http.StatusOK)
	incomplete := readChangedAfterPage(t, "incomplete-with-item.json", http.StatusOK)
	completeEmpty := readChangedAfterPage(t, "complete-empty.json", http.StatusOK)
	refused := readChangedAfterPage(t, "base-refused.json", http.StatusBadRequest)
	if !final.complete || final.through <= final.largest || incomplete.complete || incomplete.through <= incomplete.largest ||
		full.complete || examinedNone.complete || !completeEmpty.complete || errorCode(refused.body) != "QUERY_KEY_UNKNOWN" {
		t.Fatalf("the captured pages are not the rows they are named for: final %+v, incomplete %+v", final, incomplete)
	}
	const line = "1 v2-changed-after token GET /api/v2/issues?changed_after={il_changed_after} identity\n"
	corpus := issuelistseed.Corpus{ChangedAfter: 3000}
	seed := strconv.FormatInt(corpus.ChangedAfter, 10)
	ctx := context.Background()

	t.Run("each page's changed_through, and the seed again after a refusal", func(t *testing.T) {
		pages := []changedAfterPage{full, examinedNone, final, incomplete, completeEmpty, refused, full}
		server := &pageServer{pages: pages}
		srv := httptest.NewServer(server)
		defer srv.Close()
		mix := mustMix(t, line)
		if err := bindIssueList(corpus, "test", mix); err != nil {
			t.Fatal(err)
		}
		rt := &mix.Routes[0]
		a := newAPI(srv.URL, "token", 4)
		var recs []reqRec
		for range pages {
			res, cursor := rt.send(ctx, a, rt.render(seedIssue{}, "", nil, ""), who{token: "dsp_token_of_person-0"}, "")
			recs = append(recs, requestRecord(rt, res, cursor))
		}
		want := []string{seed}
		for _, p := range pages[:len(pages)-1] {
			next := seed
			if p.status == http.StatusOK {
				next = strconv.FormatInt(p.through, 10)
			}
			want = append(want, next)
		}
		sent, _ := server.sent()
		for i := 0; i < len(pages) && i+1 < len(sent); i++ {
			if p := pages[i]; p.largest != 0 && p.largest != p.through && sent[i+1] == strconv.FormatInt(p.largest, 10) {
				t.Errorf("after page %d the line sent its largest item's id %d, not its changed_through %d", i, p.largest, p.through)
			}
		}
		if !slices.Equal(sent, want) {
			t.Fatalf("the line sent changed_after %v, want %v: each page's changed_through, the seed cursor first and after the refusal", sent, want)
		}
		rs := summarizeRequests(recs, 0, nil, 0, 0).Routes[rt.Name]
		if rs.Cursor == nil || *rs.Cursor != (cursorSummary{Pages: 6, Refusals: 1}) || rs.Codes["400 QUERY_KEY_UNKNOWN"] != 1 || rs.TransportErrors != 0 || rs.EarlyEnds != 0 {
			t.Fatalf("the line's summary is %+v (cursor %+v), want 6 pages, the one refusal of 400 QUERY_KEY_UNKNOWN and no fault", rs, rs.Cursor)
		}
	})

	t.Run("a read on from an incomplete page takes the line's next slot", func(t *testing.T) {
		pages := []changedAfterPage{full, examinedNone, incomplete, final, completeEmpty}
		mix := mustMix(t, strings.Replace(line, " token ", " agent ", 1))
		if err := bindIssueList(corpus, "test", mix); err != nil {
			t.Fatal(err)
		}
		sf := planFixtureSeed(1)
		lg := log.New(io.Discard, "", 0)
		var cfg runConfig
		var slots []time.Duration
		for rngSeed := uint64(1); rngSeed <= 1000 && slots == nil; rngSeed++ {
			c := runConfig{sessions: 1, requests: 1, duration: 7 * time.Second, routes: mix, rngSeed: rngSeed}
			st := newStep(c, sf, lg, 0)
			st.openWindow(time.Time{})
			var at []time.Duration
			openLoopPlan(c.rngSeed, requestStream, st.ratePlan(c.requests), st.winStart, st.winEnd, func(r *rand.Rand, next time.Time, _ bool) bool {
				rt, _ := st.requestPath(st.pops[0], r, 0)
				_ = st.cfg.requestIdentity(rt, r)
				at = append(at, next.Sub(st.start))
				return true
			})
			if len(at) >= 6 {
				cfg, slots = c, at
			}
		}
		if slots == nil {
			t.Fatal("no rng seed of 1 to 1000 gives six requests in 7 s at 1 a second")
		}
		t.Logf("rng seed %d: %d slots in 7 s at 1 a second, at %v", cfg.rngSeed, len(slots), slots)
		synctest.Test(t, func(t *testing.T) {
			server := &pageServer{pages: pages}
			st := newStep(cfg, sf, lg, 0)
			p := st.pops[0]
			st.openWindow(time.Now())
			var done <-chan struct{}
			client := &http.Client{Transport: roundtrip.Handler(server)}
			p.reqs, done = st.runRequests(ctx, &api{base: "http://dispatch.example", client: client, forms: client}, p)
			<-done

			sent, at := server.sent()
			if len(sent) != len(slots) {
				t.Fatalf("the line sent %d requests over its %d slots, want one a slot: a read on from an incomplete page goes in the next slot, never beside it", len(sent), len(slots))
			}
			want := []string{seed}
			for k := 1; k < len(slots); k++ {
				want = append(want, strconv.FormatInt(pages[min(k-1, len(pages)-1)].through, 10))
			}
			if !slices.Equal(sent, want) {
				t.Fatalf("the line sent changed_after %v, want %v: the previous page's changed_through in each slot", sent, want)
			}
			for k, offset := range slots {
				if came := at[k].Sub(st.start); came != offset {
					t.Errorf("request %d came %v after the start, want it at its slot, %v", k, came, offset)
				}
			}
			rs := summarizeRequests(p.reqs.recs.snapshot(), 0, nil, 0, 0).Routes[mix.Routes[0].Name]
			if rs.Count != len(slots) || rs.Cursor == nil || *rs.Cursor != (cursorSummary{Pages: len(slots)}) {
				t.Fatalf("the window recorded %d requests (cursor %+v), want all %d, each a page", rs.Count, rs.Cursor, len(slots))
			}
		})
	})
}

const issueListAgentToken = "issue-list-agent-token-not-a-secret"

func startIssueListDispatch(t *testing.T, databaseURL string, env ...string) string {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Target: "../cmd/dispatch"})
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"TMPDIR=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_AGENT_TOKEN=" + issueListAgentToken,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST=" + home,
		"DISPATCH_NATS_DISABLED=1",
	}
	cmd.Env = append(cmd.Env, env...)
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, "Dispatch", cmd)
	base := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	return testwait.Until(t, "Dispatch to answer 200 on /healthz", func() (string, bool) {
		if response, err := client.Get(base + "/healthz"); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return base, true
			}
		}
		select {
		case <-process.Exited:
			t.Fatalf("Dispatch exited before it was healthy:\n%s", process.Output.String())
		default:
		}
		return process.Output.String(), false
	})
}

// TestTheIssueListSeedWritesProductionsShape seeds the issue list's corpus as `loadgen
// seed-issue-lists` seeds it (seedIssueLists, issuelistseed.Production, once for the binary in
// productionTemplate) and reads its counts back
// as the command does: production's 25 projects at their counts, 5,012 of 17,502 issues open, the
// largest project of 7,558 issues, 869 issues below the subtree's root (the root not counted), the
// deepest issue 6 levels below its root, and the four largest priorities' lists and open counts;
// the corpus file reads back with the values the mix's placeholders take. Through the /api/v1 list
// of the largest project, which a Dispatch built from this tree answers as the mix's line asks it,
// an issue takes 1,100 to 1,350 bytes, production's 1,250 or so. It is a scale test, which the Job's
// scale-tests mode runs and CI skips (requireScaleTests); TestTheIssueListSeedReadsBackItsCorpus
// holds the command's own counts and corpus file, and the bytes an issue, on Tenth's corpus.
func TestTheIssueListSeedWritesProductionsShape(t *testing.T) {
	requireScaleTests(t)
	db := storetest.OpenFilled(t, productionTemplate)
	productionSeed.Lock()
	corpus, counts, file := productionSeed.corpus, productionSeed.counts, productionSeed.corpusFile
	productionSeed.Unlock()
	out := filepath.Join(t.TempDir(), issueListCorpusFileName)
	if err := os.WriteFile(out, file, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, line := range counts.lines(corpus) {
		t.Logf("seed-issue-lists: %s", line)
	}
	sizes := []int{7558, 2816, 2397, 2243, 1094, 1050, 108, 49, 39, 25, 22, 22, 17, 12, 12, 9, 8, 6, 5, 4, 2, 2, 1, 1, 0}
	if len(counts.Projects) != len(sizes) || len(corpus.Projects) != len(sizes) {
		t.Fatalf("the corpus names %d projects and %d read back, want production's %d", len(corpus.Projects), len(counts.Projects), len(sizes))
	}
	for i, size := range sizes {
		if got := counts.Projects[i]; got.Issues != size || got != corpus.Projects[i] {
			t.Errorf("project %s holds %d issues (%d open), want %d, as the corpus says (%+v)", got.Key, got.Issues, got.Open, size, corpus.Projects[i])
		}
	}
	if counts.Issues != 17502 || counts.Open != 5012 || counts.Events != corpus.Events {
		t.Errorf("%d issues (%d open) and %d events read back, want 17,502 (5,012 open) and the corpus's %d", counts.Issues, counts.Open, counts.Events, corpus.Events)
	}
	if corpus.LargestProject != counts.Projects[0].Key || counts.Projects[0].Issues != 7558 {
		t.Errorf("the corpus names %s its largest project; %s holds %d issues", corpus.LargestProject, counts.Projects[0].Key, counts.Projects[0].Issues)
	}
	if counts.LargestSubtree != 869 || counts.Deepest != 6 {
		t.Errorf("%d issues stand below %s and the deepest issue %d levels below its root, want 869 and 6", counts.LargestSubtree, corpus.LargestSubtree, counts.Deepest)
	}
	largest := []issuelistseed.PriorityList{{ID: "priority-01", Issues: 3865, Open: 1086}, {ID: "priority-02", Issues: 2964, Open: 1284},
		{ID: "priority-03", Issues: 1588, Open: 677}, {ID: "priority-04", Issues: 650, Open: 426}}
	if len(counts.Priorities) < len(largest) || !slices.Equal(counts.Priorities[:len(largest)], largest) || !slices.Equal(counts.Priorities, corpus.Priorities) || counts.Advancing != 11106 {
		t.Errorf("the priorities' lists read back as %+v with %d issues advancing one, want the four largest %+v, the corpus's %+v and 11,106", counts.Priorities, counts.Advancing, largest, corpus.Priorities)
	}
	read, err := readIssueListCorpus(out)
	if err != nil {
		t.Fatal(err)
	}
	values, wantValues := issueListValues(read), issueListValues(corpus)
	if !maps.Equal(values, wantValues) || read.ChangedAfter != corpus.ChangedAfter || read.ChangedAfter <= 0 {
		t.Errorf("the corpus file reads back as %v (cursor %d), want %v (cursor %d)", values, read.ChangedAfter, wantValues, corpus.ChangedAfter)
	}
	mix, err := loadRouteMix(issueListMixName)
	if err != nil {
		t.Fatal(err)
	}
	if err := bindIssueList(read, out, mix); err != nil {
		t.Fatal(err)
	}
	holdV1BigProjectBytes(t, db, read, out, corpus, 7558)
}

func holdV1BigProjectBytes(t *testing.T, db *store.Store, read issuelistseed.Corpus, out string, corpus issuelistseed.Corpus, issues int) {
	t.Helper()
	mix, err := loadRouteMix(issueListMixName)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(mix.Routes, func(rt route) bool { return rt.Caller == "v1-big-project" })
	if i < 0 {
		t.Fatal("the mix holds no form v1-big-project")
	}
	mix.Routes = mix.Routes[i : i+1]
	if err := bindIssueList(read, out, mix); err != nil {
		t.Fatal(err)
	}
	rt := &mix.Routes[0]
	rt.form.keep = true
	base := startIssueListDispatch(t, db.Pool.Config().ConnString())
	res := rt.call(context.Background(), newAPI(base, issueListAgentToken, 4), rt.render(seedIssue{}, "", nil, ""), who{person: corpus.PinnedBy}, "")
	var items []json.RawMessage
	if res.err != nil || res.status != http.StatusOK || json.Unmarshal(res.body, &items) != nil || len(items) != issues {
		t.Fatalf("GET %s answered %d with %d issues (%v), want 200 and the %d issues", rt.render(seedIssue{}, "", nil, ""), res.status, len(items), res.err, issues)
	}
	if perIssue := res.bytes / int64(len(items)); perIssue < 1100 || perIssue > 1350 {
		t.Errorf("the /api/v1 list of %s answers %d bytes an issue (%d in all), want 1,100 to 1,350", corpus.LargestProject, perIssue, res.bytes)
	}
	t.Logf("the /api/v1 list of %s: %d bytes, %d an issue", corpus.LargestProject, res.bytes, res.bytes/int64(len(items)))
}

// TestTheIssueListSeedsPlanIsRefusedWithNoDatabase holds `loadgen seed-issue-lists -plan-only`, by
// which stack.sh asks whether a corpus can be written before it drops a seed: LOADTEST_ROOT names no
// stack, so a call that read one would fail where the plan can be written.
func TestTheIssueListSeedsPlanIsRefusedWithNoDatabase(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-issues", "178440"}, ""},
		{[]string{"-profile", "tenfold"}, ""},
		{nil, ""},
		{[]string{"-issues", "400000"}, "the most whose ranks keep their numbers' order"},
		{[]string{"-profile", "tenfold", "-issues", "178440"}, "takes no -profile tenfold"},
		{[]string{"-profile", "nosuch"}, `-profile "nosuch" is none of`},
	} {
		err := runSeedIssueLists(append([]string{"-plan-only"}, c.args...))
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("seed-issue-lists -plan-only %v ended with %v, want %q", c.args, err, c.want)
		}
	}
}

// TestTheIssueListSeedWritesTheProfileItIsAsked holds `loadgen seed-issue-lists --issues <n>`
// (issueListProfile, then seedIssueLists): with no --issues it seeds the profile -profile names,
// Production by default, with a positive count issuelistseed.ProductionAt of that count, and a
// negative count, or a count beside -profile tenfold, is refused. Seeded at --issues 1000, the
// counts it reads back by SQL hold production's 25 projects, each at its size scaled from 17,502 to
// 1,000, within one, summing to 1,000, the largest P01, as the corpus it answers and the corpus file
// it writes both say.
func TestTheIssueListSeedWritesTheProfileItIsAsked(t *testing.T) {
	production, tenfold := issuelistseed.Production.String(), issuelistseed.Tenfold.String()
	if profile, err := issueListProfile(production, 0); err != nil || profile != issuelistseed.Production {
		t.Errorf("seed-issue-lists with no --issues takes %s (%v), want Production", profile, err)
	}
	if profile, err := issueListProfile(tenfold, 0); err != nil || profile != issuelistseed.Tenfold {
		t.Errorf("seed-issue-lists -profile tenfold takes %s (%v), want Tenfold", profile, err)
	}
	if profile, err := issueListProfile(production, -1); err == nil {
		t.Errorf("seed-issue-lists --issues -1 took %s, want a refusal", profile)
	}
	if profile, err := issueListProfile(tenfold, 100); err == nil {
		t.Errorf("seed-issue-lists -profile tenfold --issues 100 took %s, want a refusal", profile)
	}
	const issues = 1000
	profile, err := issueListProfile(production, issues)
	if err != nil || profile != issuelistseed.ProductionAt(issues) {
		t.Fatalf("seed-issue-lists --issues %d takes %s (%v), want ProductionAt(%d)", issues, profile, err, issues)
	}
	ctx := context.Background()
	db := storetest.Open(t)
	out := filepath.Join(t.TempDir(), issueListCorpusFileName)
	corpus, counts, err := seedIssueLists(ctx, db.Pool, profile, out)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range counts.lines(corpus) {
		t.Logf("seed-issue-lists: %s", line)
	}
	sizes := []int{7558, 2816, 2397, 2243, 1094, 1050, 108, 49, 39, 25, 22, 22, 17, 12, 12, 9, 8, 6, 5, 4, 2, 2, 1, 1, 0}
	if len(counts.Projects) != len(sizes) || len(corpus.Projects) != len(sizes) {
		t.Fatalf("the corpus names %d projects and %d read back, want production's %d", len(corpus.Projects), len(counts.Projects), len(sizes))
	}
	for i, size := range sizes {
		got, scaled := counts.Projects[i], size*issues/17502
		if got.Issues < scaled || got.Issues > scaled+1 || got != corpus.Projects[i] {
			t.Errorf("project %s holds %d issues (%d open), want production's %d scaled to %d, within one, as the corpus says (%+v)", got.Key, got.Issues, got.Open, size, scaled, corpus.Projects[i])
		}
	}
	if counts.Issues != issues || corpus.Issues != issues || counts.Events != corpus.Events || counts.Open != corpus.Open {
		t.Errorf("%d issues (%d open) and %d events read back, want %d and the corpus's %d open and %d events", counts.Issues, counts.Open, counts.Events, issues, corpus.Open, corpus.Events)
	}
	if corpus.LargestProject != "P01" || counts.Projects[0].Key != "P01" {
		t.Errorf("the corpus names %s its largest project and %s holds the most issues, want P01", corpus.LargestProject, counts.Projects[0].Key)
	}
	read, err := readIssueListCorpus(out)
	if err != nil {
		t.Fatal(err)
	}
	if read.Profile != "production-at(1000)" || read.Issues != issues || !slices.Equal(read.Projects, corpus.Projects) {
		t.Errorf("the corpus file names the profile %q of %d issues in %+v, want production-at(1000) of %d in the corpus's %+v", read.Profile, read.Issues, read.Projects, issues, corpus.Projects)
	}
}

// TestTheIssueListSeedReadsBackItsCorpus seeds Tenth's corpus, Production's shape at a tenth of
// its size, as `loadgen seed-issue-lists` seeds a profile (seedIssueLists) and reads its counts
// back as the command does: each project's issues and open issues, every issue, the events and
// the priorities' lists equal the corpus's, and the corpus file it writes reads back with the
// corpus's values and changed_after cursor. The mix of c-v2-tenfold starts on it, so the harness can
// be tried at a tenth, where no board is written. The /api/v1 list of its largest project answers
// that project's issues at production's bytes an issue (holdV1BigProjectBytes).
func TestTheIssueListSeedReadsBackItsCorpus(t *testing.T) {
	db := storetest.Open(t)
	out := filepath.Join(t.TempDir(), issueListCorpusFileName)
	corpus, counts, err := seedIssueLists(context.Background(), db.Pool, issuelistseed.Tenth, out)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(counts.Projects, corpus.Projects) || len(counts.Projects) == 0 {
		t.Errorf("the projects read back as %+v, want the corpus's %+v", counts.Projects, corpus.Projects)
	}
	if counts.Issues != corpus.Issues || counts.Open != corpus.Open || counts.Events != corpus.Events {
		t.Errorf("%d issues (%d open) and %d events read back, want the corpus's %d (%d open) and %d",
			counts.Issues, counts.Open, counts.Events, corpus.Issues, corpus.Open, corpus.Events)
	}
	if !slices.Equal(counts.Priorities, corpus.Priorities) {
		t.Errorf("the priorities' lists read back as %+v, want the corpus's %+v", counts.Priorities, corpus.Priorities)
	}
	read, err := readIssueListCorpus(out)
	if err != nil {
		t.Fatal(err)
	}
	values, wantValues := issueListValues(read), issueListValues(corpus)
	if !maps.Equal(values, wantValues) || read.ChangedAfter != corpus.ChangedAfter || read.ChangedAfter <= 0 {
		t.Errorf("the corpus file reads back as %v (cursor %d), want %v (cursor %d)", values, read.ChangedAfter, wantValues, corpus.ChangedAfter)
	}
	mix, err := loadRouteMix(issueListV2TenfoldMixName)
	if err != nil {
		t.Fatal(err)
	}
	if err := bindIssueList(read, out, mix); err != nil {
		t.Errorf("the mix does not start on the small seed: %v", err)
	}
	largest := slices.IndexFunc(counts.Projects, func(p issuelistseed.ProjectSize) bool { return p.Key == corpus.LargestProject })
	if largest < 0 {
		t.Fatalf("the projects read back as %+v, which name no %s", counts.Projects, corpus.LargestProject)
	}
	holdV1BigProjectBytes(t, db, read, out, corpus, counts.Projects[largest].Issues)
}

// TestTheRestrictedReaderSeesItsOneProjectAlone writes the restricted reader (writeRestrictedReader)
// in a database of its own over three public projects, P01 of 100 issues, P02 of 5 and P03 of
// none, which a full member, person-0, sees all of, and resolves each person as Dispatch resolves
// a request in its identity header (access.Resolve of a person and no agent): the reader is a
// restricted member who sees P02, the smallest project that holds an issue, and no other, while
// person-0 still sees all three. A reader whose people row is a full member's already, and one
// whom P01's list names already, each sees more than its project, and is refused, naming what it
// sees, with nothing written.
func TestTheRestrictedReaderSeesItsOneProjectAlone(t *testing.T) {
	ctx := context.Background()
	db := storetest.Open(t)
	write := func(statement string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	write(`insert into people (email) values ('person-0')`)
	write(`insert into projects (key, name, default_assignee) values ('P01', 'P01', 'person-0'), ('P02', 'P02', 'person-0'), ('P03', 'P03', 'person-0')`)
	corpus := issuelistseed.Corpus{Projects: []issuelistseed.ProjectSize{{Key: "P01", Issues: 100}, {Key: "P02", Issues: 5}, {Key: "P03"}}}
	sees := func(login string) model.Viewer {
		t.Helper()
		viewer, err := access.Resolve(ctx, db.Pool, model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}})
		if err != nil {
			t.Fatal(err)
		}
		return viewer
	}
	written := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from project_access where principal = $1`, issueListRestrictedReader).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, c := range []struct{ what, before, undo, sees string }{
		{"a full member's row", `insert into people (email) values ('` + issueListRestrictedReader + `')`,
			`delete from people where email = '` + issueListRestrictedReader + `'`, "P01, P02, P03"},
		{"P01's list", `insert into project_access (project_key, principal_kind, principal, added_by) values ('P01', 'person', '` + issueListRestrictedReader + `', '{"kind": "user", "id": "person-0"}')`,
			`delete from project_access where principal = '` + issueListRestrictedReader + `'`, "P01, P02"},
	} {
		write(c.before)
		listed := written()
		if _, err := writeRestrictedReader(ctx, db.Pool, corpus); err == nil || !strings.Contains(err.Error(), "sees "+c.sees+",") {
			t.Errorf("the restricted reader beside %s was written with %v, want a refusal naming %s", c.what, err, c.sees)
		}
		if got := written(); got != listed {
			t.Errorf("the refused write beside %s left %d rows of the reader's on access lists, want %d", c.what, got, listed)
		}
		write(c.undo)
	}

	project, err := writeRestrictedReader(ctx, db.Pool, corpus)
	if err != nil {
		t.Fatal(err)
	}
	if project != corpus.Projects[1] {
		t.Errorf("the restricted reader was given %+v, want P02's %+v", project, corpus.Projects[1])
	}
	if reader := sees(issueListRestrictedReader); !reader.Restricted || !slices.Equal(reader.Sees, []string{"P02"}) {
		t.Errorf("%s resolves as restricted %t seeing %v, want a restricted member seeing P02 alone", issueListRestrictedReader, reader.Restricted, reader.Sees)
	}
	if full := sees("person-0"); full.Restricted || !slices.Equal(full.Sees, []string{"P01", "P02", "P03"}) {
		t.Errorf("person-0 resolves as restricted %t seeing %v, want a full member seeing every project", full.Restricted, full.Sees)
	}
}

// TestThePrivateProjectHidesItselfFromTheTokensAlone writes the private project
// (writePrivateProject) in a database of its own over five public projects, which person-0 owns:
// P01, the largest, of 4 issues; P02 of 3, P03 of 2 and P04 of 1, each with a root of priority 0
// that states priority-01; and P05 of 1, alike, the restricted reader's, the last that holds an
// issue. An issue of P01 with no priority of its own hangs under the root of P02, of P03 and of
// P05, and none under P04's. The project made private is P03, the smallest under whose issue an
// issue of P01 both advances priority-01 and resolves priority 0 through it: P04 holds none such,
// and P05 is the restricted reader's. With P03 private, each of the people's own tokens (an agent
// credential of person-0 to person-6 that lists no project, as access.Resolve resolves it) sees
// every project but P03, and person-0, who owns P03, and person-7, alone on its list, each in the
// identity header, see every project. Each control is refused, naming what its reader sees, with
// nothing written: person-7 a restricted member, who then sees P03 alone; person-3 a restricted
// member, whose token then sees nothing; and a corpus whose largest project, P04, hangs under no
// other project's issue.
func TestThePrivateProjectHidesItselfFromTheTokensAlone(t *testing.T) {
	ctx := context.Background()
	db := storetest.Open(t)
	write := func(statement string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	write(`insert into people (email) select 'person-' || n from generate_series(0, 7) n`)
	write(`insert into projects (key, name, default_assignee) values ('P01', 'P01', 'person-0'), ('P02', 'P02', 'person-0'),
		('P03', 'P03', 'person-0'), ('P04', 'P04', 'person-0'), ('P05', 'P05', 'person-0')`)
	write(`insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('priority', 'priority-01', 'priority', 'project', 'live',
			'{"description": "What priority-01 is for.", "owner": "person-0", "rank": "s01", "title": "Priority 01"}',
			now(), '{"kind": "user", "id": "person-0"}', 0)`)
	write(`insert into issues (key, project_key, number, title, status, created_by, rank, parent_key, priority)
		select v.key, split_part(v.key, '-', 1), split_part(v.key, '-', 2)::int, 'Issue ' || v.key, 'todo',
			'{"kind": "user", "id": "person-0"}', 'r' || split_part(v.key, '-', 2), v.parent, v.priority
		from (values ('P02-1', null, 0), ('P02-2', null, null), ('P02-3', null, null), ('P03-1', null, 0), ('P03-2', null, null),
			('P04-1', null, 0), ('P05-1', null, 0), ('P01-1', 'P02-1', null), ('P01-2', 'P03-1', null), ('P01-3', 'P05-1', null),
			('P01-4', null, null)) v (key, parent, priority)`)
	write(`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'issue', s.key, 'advances', 'priority', 'priority-01', now(), '{"kind": "user", "id": "person-0"}', 0, true
		from unnest(array['P02-1', 'P03-1', 'P04-1', 'P05-1']) as s (key)`)
	corpus := issuelistseed.Corpus{
		Projects:       []issuelistseed.ProjectSize{{Key: "P01", Issues: 4}, {Key: "P02", Issues: 3}, {Key: "P03", Issues: 2}, {Key: "P04", Issues: 1}, {Key: "P05", Issues: 1}},
		LargestProject: "P01",
		Priorities:     []issuelistseed.PriorityList{{ID: "priority-01"}},
		PinnedBy:       issuelistseed.Login(0),
	}
	sees := func(actor model.Actor) []string {
		t.Helper()
		viewer, err := access.Resolve(ctx, db.Pool, actor)
		if err != nil {
			t.Fatal(err)
		}
		return viewer.Sees
	}
	nothingWritten := func(what string) {
		t.Helper()
		var private, listed int
		if err := db.Pool.QueryRow(ctx, `select (select count(*) from projects where visibility <> 'public'), (select count(*) from project_access)`).
			Scan(&private, &listed); err != nil {
			t.Fatal(err)
		}
		if private != 0 || listed != 0 {
			t.Errorf("the refused write beside %s left %d private projects and %d access list rows, want none", what, private, listed)
		}
	}

	for _, c := range []struct{ what, before, undo, sees string }{
		{"person-7 a restricted member", `update people set member_kind = 'restricted' where email = 'person-7'`,
			`update people set member_kind = 'full' where email = 'person-7'`, "person-7 in the identity header sees P03,"},
		{"person-3 a restricted member", `update people set member_kind = 'restricted' where email = 'person-3'`,
			`update people set member_kind = 'full' where email = 'person-3'`, "person-3's own token sees ,"},
	} {
		write(c.before)
		if _, err := writePrivateProject(ctx, db.Pool, corpus); err == nil || !strings.Contains(err.Error(), c.sees) {
			t.Errorf("the private project beside %s was written with %v, want a refusal naming %q", c.what, err, c.sees)
		}
		nothingWritten(c.what)
		write(c.undo)
	}
	under := corpus
	under.LargestProject = "P04"
	if _, err := writePrivateProject(ctx, db.Pool, under); err == nil || !strings.Contains(err.Error(), "an issue of P04") {
		t.Errorf("a private project over a largest project under no other's issue was written with %v, want a refusal naming P04", err)
	}
	nothingWritten("a largest project under no other's issue")

	project, err := writePrivateProject(ctx, db.Pool, corpus)
	if err != nil {
		t.Fatal(err)
	}
	if project != corpus.Projects[2] {
		t.Errorf("the private project is %+v, want P03's %+v", project, corpus.Projects[2])
	}
	every, others := []string{"P01", "P02", "P03", "P04", "P05"}, []string{"P01", "P02", "P04", "P05"}
	for n := range routePeople {
		owner := routePerson(n)
		if got := sees(model.Actor{Kind: "session", Owner: &owner, Credential: &model.Credential{}}); !slices.Equal(got, others) {
			t.Errorf("%s's own token sees %v, want every project but P03, %v", owner, got, others)
		}
	}
	for _, login := range []string{issuelistseed.Login(0), v2EveryProjectReader.person} {
		if got := sees(model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}}); !slices.Equal(got, every) {
			t.Errorf("%s in the identity header sees %v, want every project, %v", login, got, every)
		}
	}
	var listed []string
	if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(principal order by principal), '{}') from project_access where project_key = 'P03'`).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(listed, []string{v2EveryProjectReader.person}) {
		t.Errorf("P03's list names %v, want %s alone", listed, v2EveryProjectReader.person)
	}
}

// TestTheV2TotalsCompareEachPagesTotalWithItsFormsCount holds the totals after c-v2-tenfold's
// window (loadgen issue-list-totals over the pages that job/issue-list-run.sh's v2_totals read): a
// page is equal where it answered 200 with a total that is its form's count by SQL, null for a
// changed_after form, whose count is null; a form passes when it read a page and the first page past
// its end, and every page it read is equal. The control, a form of 1,234 issues whose three pages
// and the page past its end (offset 1,250) each answered 1,234, and a changed_after form whose
// pages and the page past its end each answered a null total, passes. A form one of whose pages
// answered 1,000 (the count-cap build's total), a page answered 500, a page that gave no total, a
// changed_after page that answered a number, a page past the end that gave no total, a form that
// did not read the page past its end and a form that read no page each fail, and the table names
// the totals and statuses each form answered and whether it read the page past its end.
func TestTheV2TotalsCompareEachPagesTotalWithItsFormsCount(t *testing.T) {
	page := func(form string, k, offset int, pastEnd bool, status int, count string, total string) string {
		line := fmt.Sprintf(`{"form": %q, "page": %d, "position": "%d", "path": "/api/v2/issues?limit=250&offset=%d", "past_end": %t, "status": %d, "count": %s, "items": 250, "changed_through": null, "changed_complete": null, "error_code": null`,
			form, k, offset, offset, pastEnd, status, count)
		if total != "" {
			line += `, "has_total": true, "total": ` + total
		} else {
			line += `, "has_total": false, "total": null`
		}
		return line + "}"
	}
	control := []string{
		page("v2-plain", 0, 0, false, 200, "1234", "1234"), page("v2-plain", 1, 250, false, 200, "1234", "1234"), page("v2-plain", 2, 1000, false, 200, "1234", "1234"),
		page("v2-plain", 3, 1250, true, 200, "1234", "1234"),
		page("v2-changed-after", 0, 0, false, 200, "null", "null"), page("v2-changed-after", 1, 250, false, 200, "null", "null"),
		page("v2-changed-after", 2, 500, true, 200, "null", "null"),
	}
	forms := []string{"v2-plain", "v2-changed-after"}
	totalsOf := func(t *testing.T, forms []string, pages []string) ([]formTotals, string) {
		t.Helper()
		dir := t.TempDir()
		var formLines []string
		for _, f := range forms {
			formLines = append(formLines, fmt.Sprintf(`{"form": %q, "rate": 1, "path": "/api/v2/issues?limit=250"}`, f))
		}
		formsPath, pagesPath := filepath.Join(dir, "forms.jsonl"), filepath.Join(dir, "pages.jsonl")
		for path, lines := range map[string][]string{formsPath: formLines, pagesPath: pages} {
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		totals, err := issueListTotals(formsPath, pagesPath)
		if err != nil {
			t.Fatal(err)
		}
		var md markdown
		writeIssueListTotals(&md, totals)
		return totals, md.String()
	}
	t.Run("the control: every page's total its form's count", func(t *testing.T) {
		totals, table := totalsOf(t, forms, control)
		if len(totals) != 2 || totals[0].Form != "v2-plain" || totals[1].Form != "v2-changed-after" {
			t.Fatalf("the totals are %+v, want v2-plain and v2-changed-after in the mix's order", totals)
		}
		for _, f := range totals {
			if !f.Pass || f.PagesRead != f.PagesEqual || f.PagesRead == 0 || !f.PastEnd {
				t.Errorf("the form %s read %d pages, %d equal, the page past its end %v, pass %v, want every page equal, that page read and a pass", f.Form, f.PagesRead, f.PagesEqual, f.PastEnd, f.Pass)
			}
		}
		for _, want := range []string{"| v2-plain | 1234 | 4 | 4 | read | 1234 | 200 | pass |", "| v2-changed-after | null | 3 | 3 | read | null | 200 | pass |"} {
			if !strings.Contains(table, want) {
				t.Errorf("the table lacks %q:\n%s", want, table)
			}
		}
	})
	for _, c := range []struct {
		name, form string
		k          int
		page       string
		row        string
	}{
		{"a page whose total is capped at 1,000", "v2-plain", 1, page("v2-plain", 1, 250, false, 200, "1234", "1000"), "| v2-plain | 1234 | 4 | 3 | read | 1000, 1234 | 200 | FAIL |"},
		{"a page answered 500", "v2-plain", 1, page("v2-plain", 1, 250, false, 500, "1234", ""), "| v2-plain | 1234 | 4 | 3 | read | null, 1234 | 200, 500 | FAIL |"},
		{"a page with no total", "v2-plain", 1, page("v2-plain", 1, 250, false, 200, "1234", ""), "| v2-plain | 1234 | 4 | 3 | read | null, 1234 | 200 | FAIL |"},
		{"a changed_after page with a total", "v2-changed-after", 1, page("v2-changed-after", 1, 250, false, 200, "null", "17"), "| v2-changed-after | null | 3 | 2 | read | null, 17 | 200 | FAIL |"},
		{"the page past the end with no total", "v2-plain", 3, page("v2-plain", 3, 1250, true, 200, "1234", ""), "| v2-plain | 1234 | 4 | 3 | read | null, 1234 | 200 | FAIL |"},
		{"no page past the end", "v2-plain", 3, page("v2-plain", 3, 750, false, 200, "1234", "1234"), "| v2-plain | 1234 | 4 | 4 | not read | 1234 | 200 | FAIL |"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var pages []string
			for _, p := range control {
				var k struct {
					Form string `json:"form"`
					Page int    `json:"page"`
				}
				if err := json.Unmarshal([]byte(p), &k); err != nil {
					t.Fatal(err)
				}
				if k.Form == c.form && k.Page == c.k {
					p = c.page
				}
				pages = append(pages, p)
			}
			totals, table := totalsOf(t, forms, pages)
			for _, f := range totals {
				if f.Pass == (f.Form == c.form) {
					t.Errorf("the form %s passes %v, want only %s failing", f.Form, f.Pass, c.form)
				}
			}
			if !strings.Contains(table, c.row) {
				t.Errorf("the table lacks %q:\n%s", c.row, table)
			}
		})
	}
	t.Run("a form that read no page", func(t *testing.T) {
		totals, table := totalsOf(t, append(slices.Clone(forms), "v2-status"), control)
		if f := totals[2]; f.Form != "v2-status" || f.Pass || f.PagesRead != 0 {
			t.Errorf("the form v2-status is %+v, want no page read and no pass", f)
		}
		if want := "| v2-status | null | 0 | 0 | not read |  |  | FAIL |"; !strings.Contains(table, want) {
			t.Errorf("the table lacks %q:\n%s", want, table)
		}
	})
}

func TestTheV2FilterCyclesKeepOriginalValuesAndIndependentPages(t *testing.T) {
	for _, tc := range []struct {
		cycle, query string
		want         []string
	}{
		{"cycle-priority", "priority=0", []string{"0", "none", "0", "0,1,2,3,none", "0", "0,1,2,3", "0", "3"}},
		{"cycle-advances", "advances={il_largest_priority}", []string{"priority-01", "none"}},
	} {
		t.Run(tc.cycle, func(t *testing.T) {
			mix := mustMix(t, "1 v2-cycle token GET /api/v2/issues?"+tc.query+"&limit=2&offset={il_page_offset} identity "+tc.cycle)
			if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
				t.Fatal(err)
			}
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				value := strings.Join(q["priority"], ",")
				if value == "" {
					value = q.Get("advances")
				}
				seen = append(seen, value+"@"+q.Get("offset"))
				if !strings.HasPrefix(r.UserAgent(), "loadgen-issue-list/v2-cycle/") || strings.Contains(r.UserAgent(), "priority-01") {
					t.Errorf("request evidence is %q, want a value label without the priority ID", r.UserAgent())
				}
				total := 5
				if value == "none" {
					total = 1
				}
				offset, _ := strconv.Atoi(q.Get("offset"))
				n := max(0, min(2, total-offset))
				_, _ = fmt.Fprintf(w, `{"items":[%s],"total":%d,"limit":2}`, strings.TrimSuffix(strings.Repeat("{},", n), ","), total)
			}))
			defer srv.Close()
			a := newAPI(srv.URL, "token", 4)
			var recs []reqRec
			for range len(tc.want) * 2 {
				rt := mix.Routes[0].nextRequest()
				res, outcome := rt.send(context.Background(), a, rt.render(seedIssue{}, "", nil, ""), who{token: "dsp_token_of_person-0"}, "")
				recs = append(recs, requestRecord(rt, res, outcome))
			}
			var want []string
			offsets := map[string]int{}
			for range 2 {
				for _, value := range tc.want {
					offset := offsets[value]
					want = append(want, value+"@"+strconv.Itoa(offset))
					if value == "none" || offset == 4 {
						offsets[value] = 0
					} else {
						offsets[value] += 2
					}
				}
			}
			if !slices.Equal(seen, want) {
				t.Fatalf("sent %v, want %v", seen, want)
			}
			sum := summarizeRequests(recs, 0, nil, 1, 10)
			if sum.Sent != len(want) || len(sum.Routes) != 1 || sum.Routes[mix.Routes[0].Name].Count != len(want) {
				t.Fatalf("cycle changed the aggregate request count or name: %+v", sum)
			}
		})
	}
}

func TestTheV2FilterCycleLateResponsesUpdateOnlyTheirOwnPager(t *testing.T) {
	mix := mustMix(t, "1 v2-priority token GET /api/v2/issues?priority=0&limit=2&offset={il_page_offset} identity cycle-priority")
	if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("priority") == "0" {
			close(started)
			<-release
			_, _ = io.WriteString(w, `{"items":[{},{}],"total":5,"limit":2}`)
			return
		}
		_, _ = io.WriteString(w, `{"items":[{}],"total":1,"limit":2}`)
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "token", 4)
	first := mix.Routes[0].nextRequest()
	path := first.render(seedIssue{}, "", nil, "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		first.send(context.Background(), a, path, who{token: "dsp_token_of_person-0"}, "")
	}()
	<-started
	second := mix.Routes[0].nextRequest()
	second.send(context.Background(), a, second.render(seedIssue{}, "", nil, ""), who{token: "dsp_token_of_person-0"}, "")
	for range 6 {
		mix.Routes[0].nextRequest()
	}
	close(release)
	<-done
	if next := mix.Routes[0].nextRequest().render(seedIssue{}, "", nil, ""); !strings.Contains(next, "priority=0&") || !strings.HasSuffix(next, "offset=2") {
		t.Fatalf("late original response left its next request at %s, want priority=0 offset=2", next)
	}
	if next := mix.Routes[0].nextRequest().render(seedIssue{}, "", nil, ""); !strings.Contains(next, "priority=none&") || !strings.HasSuffix(next, "offset=0") {
		t.Fatalf("original response changed the none pager: %s", next)
	}
}

func TestTheV2FilterCyclesPreserveTheAggregateSchedule(t *testing.T) {
	draw := func(cycle bool) (arrivals, values []string) {
		line := "1 v2-priority agent GET /api/v2/issues?priority=0&limit=2&offset={il_page_offset} identity"
		if cycle {
			line += " cycle-priority"
		}
		mix := mustMix(t, line+"\n1 v2-open agent GET /api/v2/issues?open=true&limit=2&offset={il_page_offset} identity")
		if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
			t.Fatal(err)
		}
		st := newStep(runConfig{sessions: 1, requests: 2, duration: time.Minute, routes: mix, rngSeed: 41}, planFixtureSeed(1), log.New(io.Discard, "", 0), 0)
		st.openWindow(time.Time{})
		openLoopPlan(41, requestStream, st.ratePlan(2), st.winStart, st.winEnd, func(r *rand.Rand, at time.Time, _ bool) bool {
			rt, _ := st.requestPath(st.pops[0], r, 0)
			_ = st.cfg.requestIdentity(rt, r)
			arrivals = append(arrivals, fmt.Sprintf("%d %s", at.UnixNano(), rt.Name))
			if strings.HasPrefix(rt.Name, "v2-priority ") {
				values = append(values, rt.value)
			}
			return true
		})
		return arrivals, values
	}
	plain, _ := draw(false)
	cycled, values := draw(true)
	if len(plain) == 0 || !slices.Equal(plain, cycled) {
		t.Fatalf("cycling changed aggregate arrivals:\nplain %v\ncycle %v", plain, cycled)
	}
	order := []string{"0", "none", "0", "all", "0", "levels", "0", "3"}
	if len(values) < len(order) {
		t.Fatalf("the scheduler sent %d requests of the cycled form, want at least one whole cycle of %d", len(values), len(order))
	}
	for i, value := range values {
		if value != order[i%len(order)] {
			t.Fatalf("the scheduler sent value %q as the cycled form's request %d, want %q: %v", value, i, order[i%len(order)], values)
		}
	}
}

func TestTheV2FormsEnumerateConcreteValuesWithoutSchedulingThem(t *testing.T) {
	corpusPath := filepath.Join(t.TempDir(), "corpus.json")
	writeFixtureJSON(t, corpusPath, testIssueListCorpus())
	forms, err := issueListFormLines(issueListV2TenfoldMixName, corpusPath)
	if err != nil {
		t.Fatal(err)
	}
	total := 0.0
	for _, form := range forms {
		total += form.Rate
	}
	concrete := concreteIssueListForms(forms)
	if len(forms) != 104 || total != 104 || len(concrete) != 144 {
		t.Fatalf("scheduled %d forms at %g/s and enumerated %d value paths, want 104 at 104/s and 144 paths", len(forms), total, len(concrete))
	}
	paths := map[string]string{}
	for _, f := range concrete {
		paths[f.Form] = f.Path
	}
	for name, want := range map[string]string{
		"v2-priority":           "/api/v2/issues?priority=0&limit=250&offset=0",
		"v2-priority-none":      "/api/v2/issues?priority=none&limit=250&offset=0",
		"v2-priority-all":       "/api/v2/issues?priority=0&priority=1&priority=2&priority=3&priority=none&limit=250&offset=0",
		"v2-priority-levels":    "/api/v2/issues?priority=0&priority=1&priority=2&priority=3&limit=250&offset=0",
		"v2-priority-3":         "/api/v2/issues?priority=3&limit=250&offset=0",
		"v2-walk-advances":      "/api/v2/issues?advances=priority-01&limit=250&offset=0",
		"v2-walk-advances-none": "/api/v2/issues?advances=none&limit=250&offset=0",
	} {
		if paths[name] != want {
			t.Errorf("%s enumerated %q, want %q", name, paths[name], want)
		}
	}
}

func TestTheV2SetAsideRetainsVisibilityInputs(t *testing.T) {
	source, err := os.ReadFile(heapOnlyScript)
	if err != nil {
		t.Fatal(err)
	}
	definitions, _, found := strings.Cut(string(source), "# ---- main ")
	if !found {
		t.Fatal("cannot load the harness functions")
	}
	for _, tc := range []struct {
		name, output string
		status       int
		refused, why string
	}{
		{"set aside", "probe: PASS\nIS SET ASIDE\nstep issue-lists done in 1s", 0, "", "the step was set aside"},
		{"step command failed", "probe: PASS\nruntime failed", 1, "", "run-step.sh failed (step.log)"},
		{"step command failed and the bucket refused its log", "probe: PASS\nruntime failed", 1, "dispatch.log.gz", "run-step.sh failed (step.log)"},
		{"step command failed and its start state did not copy", "probe: PASS\nruntime failed", 1, "start-state.json", "run-step.sh failed (step.log)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			script := definitions + `
mode=v2-tenfold
work=$TEST_WORK
out=$work/out
bucket=gs://fixture/run
LOADTEST_ROOT=$work/root
lt=$work/runtime
events=1 sessions=1 requests=1 warmup=0 duration=0 mix=fixture
mkdir -p "$out" "$lt" "$LOADTEST_ROOT/runs/issue-lists" "$work/upload/visibility"
gcloud() {
  local destination=${@: -1} source=${@: -2:1}
  [ "$(basename "$source")" != "$TEST_REFUSED" ] || return 1
  destination=${destination#gs://fixture/run/}
  mkdir -p "$work/upload/$(dirname "$destination")"
  cp "$source" "$work/upload/$destination"
}
cp() { [[ " $* " != *"/$TEST_REFUSED "* ]] && command cp "$@"; }
disk_watch_start() { :; }
disk_watch_stop() { :; }
cgroup_reading() { echo fixture; }
cat >"$lt/run-step.sh" <<'RUNTIME'
#!/bin/bash
dir=$LOADTEST_ROOT/runs/issue-lists
printf '%s\n' '{"skipped":false,"reading":{"reading":"after the updates","at":"2026-12-20T12:00:00Z","relpages":1000,"relallvisible":400,"autovacuum_count":3}}' >"$dir/start-state.json"
printf '%s\n' '{"reading":"after the updates","at":"2026-12-20T12:00:00Z","relpages":1000,"relallvisible":400,"autovacuum_count":3}' >"$dir/visibility-start.jsonl"
for f in dispatch.log TABLES.md summary.json meta.json run.log; do echo "$f" >"$dir/$f"; done
mkdir -p "$TEST_WORK/out/visibility"
printf '%s\n' '{"reading":"window start","at":"2026-12-20T12:05:00Z","relpages":1000,"relallvisible":388,"autovacuum_count":3}' '{"reading":"window end","at":"2026-12-20T12:35:00Z","relpages":1000,"relallvisible":500,"autovacuum_count":3}' >"$TEST_WORK/out/visibility/window.jsonl"
printf '%s\n' "$TEST_OUTPUT"
exit "$TEST_STATUS"
RUNTIME
chmod +x "$lt/run-step.sh"
export LOADTEST_ROOT
load_step
`
			scriptPath := filepath.Join(work, "run.sh")
			if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", scriptPath)
			cmd.Env = append(os.Environ(), "TEST_WORK="+work, "TEST_OUTPUT="+tc.output, "TEST_STATUS="+strconv.Itoa(tc.status), "TEST_REFUSED="+tc.refused)
			output, runErr := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(runErr, &exit) || exit.ExitCode() != 4 {
				t.Fatalf("harness status %v, want infrastructure refusal 4:\n%s", runErr, output)
			}
			if !strings.Contains(string(output), "\nissue-list-run: v2-tenfold fail: "+tc.why) {
				t.Errorf("a load that is %s does not end with %q:\n%s", tc.name, tc.why, output)
			}
			for _, name := range []string{"dispatch.log.gz", "step.tgz"} {
				if name == tc.refused {
					continue
				}
				if _, err := os.Stat(filepath.Join(work, "upload", name)); err != nil {
					t.Errorf("a load that is %s lost its %s: %v\n%s", tc.name, name, err, output)
				}
			}
			if _, err := os.Stat(filepath.Join(work, "upload", "start-state.json")); err != nil && tc.refused != "start-state.json" {
				t.Fatalf("start state was lost on %s: %v\n%s", tc.name, err, output)
			}
			var rep issueListReport
			if err := rep.withVisibility(filepath.Join(work, "upload", "visibility", "readings.jsonl")); err != nil {
				t.Fatalf("retained readings cannot be judged: %v\n%s", err, output)
			}
			if pass, why := rep.recovery(); pass || !strings.Contains(why, "38.80%") {
				t.Fatalf("retained control recovery = %t (%s), want the original 38.80%% failure", pass, why)
			}
		})
	}
}

// The query-plan gate judges each page of a gate form by the median of the server times of its
// judged reads, which follow one warm-up read of the same page (v2_gate_reads, v2_explain_report).
// The reads the harness sends write their lines of Dispatch's log here by their User-Agent, so the
// report judges the reads v2_gate_reads sent: one read over the bound beside two within it passes,
// and a median over the bound fails, as do a judged read not answered 200 and a page whose judged
// reads are not all in the log. A read whose median is over 235 ms is named apart, and one at 235 ms
// is not.
func TestTheV2GateJudgesTheMedianOfEachPagesReadsAfterAWarmUp(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile(heapOnlyScript)
	if err != nil {
		t.Fatal(err)
	}
	definitions, _, found := strings.Cut(string(source), "# ---- main ")
	if !found {
		t.Fatal("cannot load the harness functions")
	}
	for _, tc := range []struct {
		name, elapsed, status, lost, verdict, referred, form string
	}{
		{"one read over the bound beside two within it", "400 250 310 260", "200", "", "pass", "1", "json"},
		{"a median at the referral line", "400 230 235 240", "200", "", "pass", "0", "json"},
		{"the median over the bound", "250 250 305 320", "200", "", "fail", "1", "json"},
		{"the median over the bound, in a base build's text lines", "250 250 305 320", "200", "", "fail", "1", "text"},
		{"a judged read not answered 200", "250 250 260 270", "500", "", "fail", "1", "json"},
		{"a judged read missing from the log", "250 250 260 270", "200", "v2-priority-all~3", "fail", "0", "json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			work := t.TempDir()
			script := definitions + `
set +e
out=$TEST_WORK/out work=$TEST_WORK dispatch_port=1 run=fixture side=head dispatch_commit=d head_commit=h
pg_locale=en_US.UTF-8 mix=$TEST_WORK/mix.txt explain_errors=0 LOADTEST_ROOT=$TEST_WORK
mkdir -p "$out/explain" "$work/tmp"
printf '{"person-0":"fixture"}' >"$LOADTEST_ROOT/tokens.json"
gate_forms=$out/gate.jsonl
printf '%s\n' '{"form":"v2-priority-all"}' '{"form":"v2-advances-none"}' >"$gate_forms"
row() {
  jq -n -c --arg f "$1" --arg p "$2" '{form: $f, mix_form: ($f | sub("-last$"; "")), page: $p, path: ("/api/v2/issues?f=" + $f),
    identity: "token", encoding: "identity", trees: false, status: 200, error_code: "", bytes: 1, total_s: 0.1, statements: []}'
}
{ row v2-priority-all first; row v2-priority-all-last last; row v2-advances-none first; row v2-plain first; } >"$out/explain/forms.jsonl"
: >"$out/explain/plans.jsonl"
curl() {
  local agent="" form n elapsed=200 status=200 times
  while (($#)); do
    if [ "$1" = -A ]; then agent=$2; shift; fi
    shift
  done
  form=${agent#loadgen-issue-list/} n=${agent##*~}
  if [[ $form == v2-priority-all~* ]]; then
    read -ra times <<<"$TEST_ELAPSED"
    elapsed=${times[n]}
    [ "$n" != 2 ] || status=$TEST_STATUS
  fi
  [ "$form" != "$TEST_LOST" ] || return 0
  if [ "$TEST_FORM" = text ]; then
    printf 'level=INFO msg="dispatch: request" method=GET user_agent=%s status=%s elapsed_ms=%s db_ms=1 db_calls=1\n' "$agent" "$status" "$elapsed" >>"$log"
  else
    printf '{"severity":"INFO","message":"dispatch: request","method":"GET","user_agent":"%s","status":%s,"elapsed_ms":%s,"db_ms":1,"db_calls":1}\n' "$agent" "$status" "$elapsed" >>"$log"
  fi
}
log=$out/explain-dispatch.log
v2_gate_reads "$out/explain"
printf '{"profile":"tenfold","issues":1,"open":1,"events":1,"largest_project":"P01","projects":[{"issues":1}],"largest_project_reader":"person-11"}' >"$out/issue-list-corpus.json"
printf 'version: PostgreSQL 18\n' >"$out/database.txt"
v2_explain_report
jq -r '[.priority_gate.reads[] | select(.referred)] | length' "$out/explain-v2.json"
jq -r .priority_gate.verdict "$out/explain-v2.json"
`
			scriptPath := filepath.Join(work, "run.sh")
			if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", scriptPath)
			cmd.Env = append(os.Environ(), "TEST_WORK="+work, "TEST_ELAPSED="+tc.elapsed, "TEST_STATUS="+tc.status, "TEST_LOST="+tc.lost, "TEST_FORM="+tc.form)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("harness: %v\n%s", err, output)
			}
			lines := strings.Split(strings.TrimSpace(string(output)), "\n")
			if verdict := lines[len(lines)-1]; verdict != tc.verdict {
				t.Fatalf("the gate's verdict %q, want %q:\n%s", verdict, tc.verdict, output)
			}
			if referred := lines[len(lines)-2]; referred != tc.referred {
				t.Fatalf("the gate named %s reads apart over 235 ms, want %s:\n%s", referred, tc.referred, output)
			}
		})
	}
}

func TestTheV2AddedValueStrideSpansTheAnswerAndShiftsItsStart(t *testing.T) {
	p := newFormPager(pageOffsetHole, 0)
	p.stride = true
	var sent []int64
	for range 36 {
		offset := p.next.Load()
		sent = append(sent, offset)
		items := min(int64(250), 163710-offset)
		body := fmt.Appendf(nil, `{"items":[%s],"total":163710,"limit":250}`, strings.TrimSuffix(strings.Repeat("{},", int(items)), ","))
		p.observe("/api/v2/issues?offset="+strconv.FormatInt(offset, 10), callResult{status: 200, body: body})
	}
	if sent[0] != 0 || sent[1] != 5250 || sent[32] != 163500 || sent[33] != 0 || sent[34] != 250 {
		t.Fatalf("stride did not span 655 pages in 33 turns then shift: %v", sent)
	}
}

func TestTheV2CycleWindowResetIsolatesWarmupResponses(t *testing.T) {
	mix := mustMix(t, "1 v2-priority agent GET /api/v2/issues?priority=0&limit=2&offset={il_page_offset} identity cycle-priority")
	if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
		t.Fatal(err)
	}
	old := mix.Routes[0].nextRequest()
	old.form.pager.next.Store(4)
	resetIssueListCycles(mix, 0)
	old.form.pager.observe("/api/v2/issues?offset=4", callResult{status: 200, body: []byte(`{"items":[{},{}],"total":20,"limit":2}`)})
	next := mix.Routes[0].nextRequest()
	if next.value != "0" || next.form.pager.next.Load() != 0 {
		t.Fatalf("warm-up reply moved the window's first request: value %s offset %d", next.value, next.form.pager.next.Load())
	}
}

// TestTheStepRunsAGroupRowOnlyInItsGroupsSpan: over routes-INFRA-7548-v2-tenfold.txt, a step whose
// warm-up and each group's warm-up are 5 s and whose window is 100 s runs its three groups one
// after another, each for 35 s, the first's warm-up the step's: each group judged over its last
// 30 s. Its request plan sends each row at its rate while the row runs, so each group's 35 s
// offers about the 14 throughout rows' and its own 30 rows' requests a second, not the mix's 104;
// a row of a group is drawn only inside its group's span, a throughout row inside every group's;
// and a request is judged (recorded) only inside a group's judged span, never in a warm-up. A
// group's row restarts its value cycle at its group's judged start, its original value first and
// its pager at offset 0, whatever its warm-up read, as a mix with no group restarts each cycle at
// the window's start.
func TestTheStepRunsAGroupRowOnlyInItsGroupsSpan(t *testing.T) {
	mix := checkIssueListMix(t, issueListV2TenfoldMixName)
	cfg := runConfig{sessions: 1, requests: 104, warmup: 5 * time.Second, groupWarmup: 5 * time.Second, duration: 100 * time.Second, routes: mix, rngSeed: 7}
	st := newStep(cfg, planFixtureSeed(1), log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Time{})
	if len(st.groups) != 3 {
		t.Fatalf("the step runs %d groups, want 3", len(st.groups))
	}
	for k, span := range st.groups {
		start := st.start.Add(time.Duration(k) * 35 * time.Second)
		if span.Group != k+1 || !span.Start.Equal(start) || !span.From.Equal(start.Add(5*time.Second)) || !span.To.Equal(start.Add(35*time.Second)) {
			t.Fatalf("group %d runs %+v, want group %d from %v, judged from %v to %v", k+1, span, k+1, start, start.Add(5*time.Second), start.Add(35*time.Second))
		}
	}
	type watch struct {
		warmed int
		first  *route
		path   string
	}
	watched := map[string]*watch{}
	for _, rt := range mix.Routes {
		if rt.cycle != nil && rt.Group > 0 {
			watched[rt.Name] = &watch{}
		}
	}
	page := fmt.Appendf(nil, `{"items":[%s],"total":163710,"limit":250}`, strings.TrimSuffix(strings.Repeat("{},", 250), ","))
	p := st.pops[0]
	picker := st.newRequestPicker(p)
	drawn, throughout := make([]int, 3), make([]int, 3)
	openLoopPlan(cfg.rngSeed, requestStream, st.requestPlan(p), st.winStart, st.winEnd, func(r *rand.Rand, at time.Time, _ bool) bool {
		rt, path, judged := picker.pick(r, at)
		k := slices.IndexFunc(st.groups, func(s groupSpan) bool { return !at.Before(s.Start) && at.Before(s.To) })
		if k < 0 {
			t.Fatalf("%s drawn at %v, outside every group's span", rt.Name, at.Sub(st.start))
		}
		drawn[k]++
		switch rt.Group {
		case 0:
			throughout[k]++
		case st.groups[k].Group:
		default:
			t.Errorf("%s of group %d drawn at %v, in group %d's span", rt.Name, rt.Group, at.Sub(st.start), st.groups[k].Group)
		}
		if want := !at.Before(st.groups[k].From); judged != want {
			t.Errorf("%s at %v judged %t, want %t: a request is judged in its group's judged span alone", rt.Name, at.Sub(st.start), judged, want)
		}
		w := watched[rt.Name]
		switch {
		case w == nil:
		case judged && w.first == nil:
			w.first, w.path = rt, path
		case !judged:
			w.warmed++
			rt.form.pager.observe(path, callResult{status: 200, body: page})
		}
		return true
	})
	for k, n := range drawn {
		if n < 1370 || n > 1710 {
			t.Errorf("group %d's 35 s drew %d requests, want about 44 a second (1,540), each row at its own rate", k+1, n)
		}
		if share := float64(throughout[k]) / float64(n); share < 0.2 || share > 0.37 {
			t.Errorf("group %d's 35 s drew %d of its %d requests on throughout rows, want about 14 in 44", k+1, throughout[k], n)
		}
	}
	later := 0
	for _, rt := range mix.Routes {
		w := watched[rt.Name]
		if w == nil || w.warmed == 0 {
			continue
		}
		if rt.Group > 1 {
			later++
		}
		if w.first == nil {
			t.Errorf("%s sent %d requests in its group's warm-up and none judged", rt.Name, w.warmed)
			continue
		}
		u, err := url.Parse(w.path)
		if err != nil {
			t.Fatal(err)
		}
		if want := rt.cycle.routes[0].value; w.first.value != want || u.Query().Get("offset") != "0" {
			t.Errorf("%s of group %d reads the value %s at offset %s first in its judged minutes, after %d requests in its warm-up; want its original value %s at offset 0", rt.Name, rt.Group, w.first.value, u.Query().Get("offset"), w.warmed, want)
		}
	}
	if later == 0 {
		t.Fatal("no cycled row of a group after the first sent a request in its group's warm-up, so no restart at a group's judged start is shown")
	}
}

func TestTheV2OriginalValuePagesInOrderWithinItsWeightedSlots(t *testing.T) {
	mix := mustMix(t, "1 v2-priority token GET /api/v2/issues?priority=0&limit=250&offset={il_page_offset} identity cycle-priority")
	if err := bindIssueList(testIssueListCorpus(), "test", mix); err != nil {
		t.Fatal(err)
	}
	own := 0
	for range 16 {
		request := mix.Routes[0].nextRequest()
		if request.value != "0" {
			continue
		}
		path := request.render(seedIssue{}, "", nil, "")
		u, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := u.Query().Get("offset"); got != strconv.Itoa(own*250) {
			t.Fatalf("original turn %d read offset %s, want %d rather than a stride", own, got, own*250)
		}
		body := fmt.Appendf(nil, `{"items":[%s],"total":163710,"limit":250}`, strings.TrimSuffix(strings.Repeat("{},", 250), ","))
		request.form.pager.observe(path, callResult{status: 200, body: body})
		own++
	}
	if own != 8 {
		t.Fatalf("original received %d of 16 slots, want 8", own)
	}
}

func TestTheV2TotalsRequirePastEndForEveryCycledValue(t *testing.T) {
	dir := t.TempDir()
	forms, pages := filepath.Join(dir, "forms.jsonl"), filepath.Join(dir, "pages.jsonl")
	if err := os.WriteFile(forms, []byte(`{"form":"v2-advances","values":[{"form":"v2-advances","value":"id","path":"/api/v2/issues?advances=fixture"},{"form":"v2-advances-none","value":"none","path":"/api/v2/issues?advances=none"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	control := `{"form":"v2-advances","page":0,"past_end":true,"status":200,"count":1,"has_total":true,"total":1}
{"form":"v2-advances-none","page":0,"past_end":true,"status":200,"count":7,"has_total":true,"total":7}
`
	for _, missing := range []bool{false, true} {
		body := control
		if missing {
			body = strings.Replace(body, `"form":"v2-advances-none","page":0,"past_end":true`, `"form":"v2-advances-none","page":0,"past_end":false`, 1)
		}
		if err := os.WriteFile(pages, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		totals, err := issueListTotals(forms, pages)
		if err != nil {
			t.Fatal(err)
		}
		if len(totals) != 2 || !totals[0].Pass || totals[1].Pass == missing || totals[1].Count == nil || *totals[1].Count != 7 {
			t.Fatalf("missing value past-end %t: totals %+v, want original pass and independent none verdict", missing, totals)
		}
	}
}

func planFixtureSeed(n int) seedFile {
	sf := seedFile{Projects: []string{"LGA"}}
	for i := range n {
		sf.Issues = append(sf.Issues, seedIssue{
			Key:                fmt.Sprintf("LGA-%03d", i+1),
			Project:            "LGA",
			ArtifactID:         fmt.Sprintf("20000000-0000-4000-8000-%012d", i+1),
			SpecName:           specName,
			SpecBytes:          4000,
			Quotes:             []string{fmt.Sprintf("Requirement LGA-%03d-R1 holds", i+1)},
			AnchoredCommentIDs: []string{fmt.Sprintf("30000000-0000-4000-8000-%012d", i+1)},
			PlainCommentIDs:    []string{fmt.Sprintf("40000000-0000-4000-8000-%012d", i+1)},
			Route:              "session:" + sessionID(i),
		})
	}
	return sf
}
