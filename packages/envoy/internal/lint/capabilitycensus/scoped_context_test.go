package capabilitycensus

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	commitsFile      = "internal/dispatch/api/commits.go"
	admittedFunc     = "func (s *server) handleInertAdmitted(w http.ResponseWriter, r *http.Request) {\n"
	parkedLine       = "\tparked.ctx = plantcommit.WithStep(ctx, func(context.Context) error { return nil })"
	outlivesRun      = "stores a value under it on can outlive the run that makes it here"
	stepOutlives     = "a context plantcommit.WithStep " + outlivesRun + ", "
	parkedOutlive    = "assigned to parked.ctx"
	handedToWithStep = "handed to plantcommit.WithStep, a function of package plantcommit, whose code the census follows a context into only in package api"
	inertFile        = "internal/dispatch/api/inert.go"
)

type scopedEdit struct {
	file, old, new string
}

type scopedLine struct {
	file, marker, how string
}

func handedInto(file string, line int, function, pkg string) string {
	return reported(file, line, checkStop, "plantcommit.stepKey", stepOutlives+"handed to "+function+", a function of package "+pkg+
		", whose code the census follows a context into only in package api")
}

var everyHandlerHandsTheContextOn = []string{
	handedInto(commitsFile, 14, "plantcommit.WithStep", "plantcommit"),
	handedInto(commitsFile, 27, "plantcommit.Begin", "plantcommit"),
	handedInto(commitsFile, 27, "plantcommit.Tx.Commit", "plantcommit"),
	handedInto(commitsFile, 37, "plantcommit.WithAudit", "plantcommit"),
	handedInto(inertFile, 91, "plantinert.Bounded", "plantinert"),
	handedInto(inertFile, 94, "plantinert.Watched", "plantinert"),
	handedInto(inertFile, 107, "plantinert.Timed", "plantinert"),
	handedInto(inertFile, 110, "plantinert.TimedFrom", "plantinert"),
	handedInto(inertFile, 110, "plantinert.WithTimeouts", "plantinert"),
	handedInto(inertFile, 116, "plantinert.Relayed", "plantinert"),
	handedInto(inertFile, 180, "plantinert.Pinged", "plantinert"),
	handedInto(inertFile, 180, "plantinert.Shaped", "plantinert"),
	handedInto(inertFile, 183, "plantinert.Attempt", "plantinert"),
	handedInto(inertFile, 183, "plantinert.Released", "plantinert"),
}

func TestAScopedContextStaysInTheRunThatMakesIt(t *testing.T) {
	t.Parallel()
	admittedCalls := func(call string) scopedEdit {
		return scopedEdit{file: controllerFile, old: admittedFunc, new: admittedFunc + "\t" + call + "\n"}
	}
	parkSteps := func(body string) scopedEdit {
		return scopedEdit{file: commitsFile, old: parkedLine, new: body}
	}
	const kept = "\n\nfunc keepStepped(ctx context.Context) {\n\tparked.ctx = ctx\n}\n\nvar later func()\n\nfunc runLater(f func()) {\n\tlater = f\n}\n"
	const cache = "\n\ntype contextCache struct{ last context.Context }\n\nvar sharedCache = &contextCache{}\n\n" +
		"func (c *contextCache) remember(ctx context.Context) {\n\tc.last = ctx\n}\n"
	base := []scopedLine{
		{commitsFile, parkedLine, parkedOutlive},
		{commitsFile, parkedLine, handedToWithStep},
	}
	for _, row := range []struct {
		name    string
		edit    scopedEdit
		helpers string
		want    []scopedLine
	}{
		{
			name: "a closure that captures the request, handed to a singleflight-style group that keeps it in a map",
			edit: admittedCalls(`sharedFlights.do("admitted", func() { _ = r.Context() })`),
			helpers: "\n\ntype flightGroup struct {\n\tcalls map[string]func()\n}\n\nvar sharedFlights = &flightGroup{calls: map[string]func(){}}\n\n" +
				"func (g *flightGroup) do(key string, fn func()) {\n\tif _, ok := g.calls[key]; ok {\n\t\treturn\n\t}\n\tg.calls[key] = fn\n\tfn()\n}\n",
			want: append(slices.Clone(base), scopedLine{commitsFile, "\tg.calls[key] = fn", "assigned to g.calls[key]"}),
		},
		{
			name:    "a closure that captures the request, sent on a channel to a shared worker",
			edit:    admittedCalls(`s.enqueue(func() { _ = r.Context() })`),
			helpers: "\n\nvar sharedJobs = make(chan func(), 1)\n\nfunc (s *server) enqueue(job func()) {\n\tsharedJobs <- job\n}\n",
			want:    append(slices.Clone(base), scopedLine{commitsFile, "\tsharedJobs <- job", "sent on sharedJobs"}),
		},
		{
			name:    "the request's context stored in a field of a value that outlives the request",
			edit:    admittedCalls(`sharedCache.remember(r.Context())`),
			helpers: cache,
			want:    append(slices.Clone(base), scopedLine{commitsFile, "\tc.last = ctx", "assigned to c.last"}),
		},
		{
			name: "the request's context made into a request by WithContext and stored in a field of a value that outlives the request",
			edit: admittedCalls(`sharedRequests.remember(r.Context(), r)`),
			helpers: "\n\ntype requestCache struct{ last *http.Request }\n\nvar sharedRequests = &requestCache{}\n\n" +
				"func (c *requestCache) remember(ctx context.Context, r *http.Request) {\n\tc.last = r.WithContext(ctx)\n}\n",
			want: append(slices.Clone(base), scopedLine{commitsFile, "\tc.last = r.WithContext(ctx)", "assigned to c.last"}),
		},
		{
			name: "the request of an admitting route the capability census does not cover, its context stored in a field that outlives it",
			edit: scopedEdit{file: "internal/dispatch/api/routes_table.go", new: "\nvar _ = declareRow(func(s *server) routeRow {\n\treturn routeRow{" +
				"Method: http.MethodGet, Pattern: \"/inert/uncovered\", Handler: s.handleInertUncovered, Versions: onlyV2, OAuthAlternative: controllerRule}\n})\n"},
			helpers: "\n\nfunc (s *server) handleInertUncovered(w http.ResponseWriter, r *http.Request) {\n\tsharedCache.remember(r.Context())\n" +
				"\tWriteJSON(w, http.StatusOK, nil)\n}" + cache,
			want: append(slices.Clone(base), scopedLine{commitsFile, "\tc.last = ctx", "assigned to c.last"}),
		},
		{
			name:    "the request's context captured by a go statement's function literal",
			edit:    admittedCalls(`s.finishLater(r.Context())`),
			helpers: "\n\nfunc (s *server) finishLater(ctx context.Context) {\n\tgo func() {\n\t\t_ = ctx\n\t}()\n}\n",
			want:    append(slices.Clone(base), scopedLine{commitsFile, "\tgo func() {", "given to a go statement"}),
		},
		{
			name: "a request-local helper that derives a context and keeps it in a local value",
			edit: admittedCalls(`_ = requestTag(r.Context())`),
			helpers: "\n\ntype requestTagKey struct{}\n\nfunc requestTag(ctx context.Context) string {\n" +
				"\theld := struct{ ctx context.Context }{ctx: context.WithValue(ctx, requestTagKey{}, \"admitted\")}\n" +
				"\tif held.ctx == nil {\n\t\treturn \"\"\n\t}\n\treturn \"admitted\"\n}\n",
			want: base,
		},
		{
			name:    "the returned request handed on and returned again",
			edit:    admittedCalls(`r = requestWithTag(r)`),
			helpers: "\n\nfunc requestWithTag(r *http.Request) *http.Request {\n\treturn r.WithContext(r.Context())\n}\n",
			want:    base,
		},
		{
			name:    "a stepped context handed to a callee that keeps it",
			edit:    parkSteps("\tstepped := plantcommit.WithStep(ctx, func(context.Context) error { return nil })\n\tkeepStepped(stepped)"),
			helpers: kept,
			want: []scopedLine{
				{commitsFile, "\tstepped := plantcommit.WithStep(ctx,", handedToWithStep},
				{commitsFile, "\tparked.ctx = ctx", parkedOutlive},
			},
		},
		{
			name:    "a stepped context captured by a closure a callee keeps",
			edit:    parkSteps("\tstepped := plantcommit.WithStep(ctx, func(context.Context) error { return nil })\n\trunLater(func() { keepStepped(stepped) })"),
			helpers: kept,
			want: []scopedLine{
				{commitsFile, "\tstepped := plantcommit.WithStep(ctx,", handedToWithStep},
				{commitsFile, "\tparked.ctx = ctx", parkedOutlive},
				{commitsFile, "\tlater = f", "assigned to later"},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := copiedTree(t, filepath.Join(analysistest.TestData(), "inert"))
			editTree(t, dir, row.edit.file, row.edit.old, row.edit.new)
			editTree(t, dir, commitsFile, "", row.helpers)
			census := inertCensus(t)
			census.Implementers = map[string][]string{"plantinert.Pinger": nil}
			var got []string
			for _, line := range linttest.Reported(t, dir, newAnalyzer(census), linttest.Unmatched, apiTree) {
				if strings.Contains(line, outlivesRun) {
					got = append(got, line)
				}
			}
			var want []string
			for _, line := range row.want {
				want = append(want, reported(line.file, lineOf(t, dir, line.file, line.marker), checkStop, "plantcommit.stepKey", stepOutlives+line.how))
			}
			slices.Sort(want)
			missing, extra := linesApart(got, want)
			if len(missing)+len(extra) > 0 {
				t.Errorf("the context a scoped setter answers:\nmissing\n\t%s\nunexpected\n\t%s", strings.Join(missing, "\n\t"), strings.Join(extra, "\n\t"))
			}
		})
	}
}

func TestAScopedContextsEntryHoldsOnlyAPlaceItsPinnedCodeMakes(t *testing.T) {
	t.Parallel()
	census := inertCensus(t)
	census.Implementers = map[string][]string{"plantinert.Pinger": nil}
	begin := SiteKey{Function: "api.server.handleInertInstalls", Form: "plantcommit.Begin", Ordinal: 1}
	census.ScopedContexts[begin] = CarryEntry{Reason: census.ScopedContexts[begin].Reason, Code: "0123456789abcdef"}
	delete(census.ScopedContexts, SiteKey{Function: "api.stampAdmitted", Form: "plantcommit.WithStep", Ordinal: 1})
	census.ScopedContexts[SiteKey{Function: "api.server.gone", Form: "plantcommit.Begin", Ordinal: 1}] = CarryEntry{Reason: "a test entry", Code: "0123456789abcdef"}
	census.ScopedContexts[SiteKey{Function: "api.server.handleInertPlain", Form: "plantcommit.Begin", Ordinal: 1}] = CarryEntry{Reason: "a test entry",
		Code: "0123456789abcdef"}
	want := append(slices.Clone(inertReports),
		reported(commitsFile, 13, checkStop, "api.server.handleInertInstalls", `the entry of Census.ScopedContexts at its site "plantcommit.Begin" #1 `+
			"pins the code of api.server.handleInertInstalls as 0123456789abcdef, and that code now hashes to "+
			inertScopedContexts[begin].Code),
		reported(commitsFile, 25, checkStop, "api.server.handleInertPlain", `the entry of Census.ScopedContexts at its site "plantcommit.Begin" #1 `+
			"names no place where a context a scoped setter answers leaves its run as the census follows it"),
		reported("internal/dispatch/api/census.go", 4, checkStop, "api.server.gone", `Census.ScopedContexts at its site "plantcommit.Begin" #1 names `+
			"it, and the program holds no such function"),
		reported(controllerFile, 46, checkStop, "plantcommit.stepKey", stepOutlives+handedToWithStep))
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "inert"), newAnalyzer(census), linttest.Unmatched, apiTree), want...)
}

func TestAnInnerLayerThatKeepsTheStepsContextIsReportedAndAnOuterOneIsNot(t *testing.T) {
	t.Parallel()
	const (
		layersFile = "internal/dispatch/api/route_layers.go"
		scopedFile = "internal/dispatch/api/scoped.go"
	)
	dir := copiedTree(t, filepath.Join(analysistest.TestData(), "layertable"))
	editTree(t, dir, layersFile, "var routeLayerTable = []routeLayer{\n", "var routeLayerTable = []routeLayer{\n"+
		"\t{applies: everyRoute, wrap: (*server).wrapKeepsBefore, judge: (*server).judgesNothing},\n"+
		"\t{applies: everyRoute, wrap: (*server).wrapInstalls, judge: (*server).judgesNothing},\n"+
		"\t{applies: everyRoute, wrap: (*server).wrapKeepsAfter, judge: (*server).judgesNothing},\n")
	if err := os.WriteFile(filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath), filepath.FromSlash(scopedFile)), []byte(`package api

import (
	"context"
	"net/http"
)

type stepKey struct{}

func withStep(ctx context.Context, step func() error) context.Context {
	return context.WithValue(ctx, stepKey{}, step)
}

var keptBefore, keptAfter context.Context

func (s *server) wrapKeepsBefore(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		keptBefore = r.Context()
		next(w, r)
	}
}

func (s *server) wrapInstalls(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(withStep(r.Context(), func() error { return nil })))
	}
}

func (s *server) wrapKeepsAfter(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		keptAfter = r.Context()
		next(w, r)
	}
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	census := held(t, Census{StatusAnswerers: answerers}, "layertable")
	census.RequestScoped = map[string]string{"api.stepKey": "wrapInstalls stores the request's own step on its context"}
	census.ContextLocal = map[string]string{"net/http.Request.Context": "it answers the context the request holds"}
	var got []string
	for _, line := range linttest.Reported(t, dir, newAnalyzer(census), linttest.Unmatched, apiTree) {
		if strings.Contains(line, outlivesRun) {
			got = append(got, line)
		}
	}
	stepped := "a context api.withStep " + outlivesRun + ", assigned to "
	after := reported(scopedFile, lineOf(t, dir, scopedFile, "keptAfter = r.Context()"), checkStop, "api.stepKey", stepped+"keptAfter")
	if !slices.ContainsFunc(got, func(line string) bool { return strings.HasPrefix(line, after) }) {
		t.Errorf("no report that the layer inside the one that installs the step keeps its context, %s; the context's reports:\n\t%s", after, strings.Join(got, "\n\t"))
	}
	if slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, "keptBefore") }) {
		t.Errorf("a report that the layer outside the one that installs the step keeps its context; the context's reports:\n\t%s", strings.Join(got, "\n\t"))
	}
}

func editTree(t *testing.T, dir, file, old, replacement string) {
	t.Helper()
	path := filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath), filepath.FromSlash(file))
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source := string(text) + replacement
	if old != "" {
		if strings.Count(string(text), old) != 1 {
			t.Fatalf("%s holds %q %d times, not once", file, old, strings.Count(string(text), old))
		}
		source = strings.Replace(string(text), old, replacement, 1)
	}
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
}

func lineOf(t *testing.T, dir, file, marker string) int {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath), filepath.FromSlash(file)))
	if err != nil {
		t.Fatal(err)
	}
	var at []int
	for number, line := range strings.Split(string(text), "\n") {
		if strings.Contains(line, marker) {
			at = append(at, number+1)
		}
	}
	if len(at) != 1 {
		t.Fatalf("%s holds %q on lines %v, not on one", file, marker, at)
	}
	return at[0]
}

func linesApart(got, want []string) (missing, extra []string) {
	rest := slices.Clone(got)
	for _, line := range want {
		at := slices.IndexFunc(rest, func(each string) bool { return strings.HasPrefix(each, line) })
		if at < 0 {
			missing = append(missing, line)
			continue
		}
		rest = slices.Delete(rest, at, at+1)
	}
	return missing, rest
}
