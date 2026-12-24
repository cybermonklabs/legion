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
)

type scopedEdit struct {
	file, old, new string
}

type scopedLine struct {
	file, marker, how string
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
			name: "a closure that captures the request, sent on a channel to a shared worker",
			edit: admittedCalls(`s.enqueue(func() { _ = r.Context() })`),
			helpers: "\n\nvar sharedJobs = make(chan func(), 1)\n\nfunc (s *server) enqueue(job func()) {\n\tsharedJobs <- job\n}\n",
			want:    append(slices.Clone(base), scopedLine{commitsFile, "\tsharedJobs <- job", "sent on sharedJobs"}),
		},
		{
			name: "the request's context stored in a field of a value that outlives the request",
			edit: admittedCalls(`sharedCache.remember(r.Context())`),
			helpers: "\n\ntype contextCache struct{ last context.Context }\n\nvar sharedCache = &contextCache{}\n\n" +
				"func (c *contextCache) remember(ctx context.Context) {\n\tc.last = ctx\n}\n",
			want: append(slices.Clone(base), scopedLine{commitsFile, "\tc.last = ctx", "assigned to c.last"}),
		},
		{
			name:    "the request's context captured by a go statement's function literal",
			edit:    admittedCalls(`s.finishLater(r.Context())`),
			helpers: "\n\nfunc (s *server) finishLater(ctx context.Context) {\n\tgo func() {\n\t\t_ = ctx\n\t}()\n}\n",
			want:    append(slices.Clone(base), scopedLine{commitsFile, "\tgo func() {", "given to a go statement"}),
		},
		{
			name: "a request-local helper that reads the context and keeps it in a local value",
			edit: admittedCalls(`_ = requestTag(r.Context())`),
			helpers: "\n\ntype requestTagKey struct{}\n\nfunc requestTag(ctx context.Context) string {\n\tholder := struct{ ctx context.Context }{ctx: ctx}\n" +
				"\ttag, _ := holder.ctx.Value(requestTagKey{}).(string)\n\treturn tag\n}\n",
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
			editTree(t, dir, row.edit.file, row.edit.old, row.edit.new, "")
			editTree(t, dir, commitsFile, "", "", row.helpers)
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

func editTree(t *testing.T, dir, file, old, replacement, appended string) {
	t.Helper()
	path := filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath), filepath.FromSlash(file))
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source := string(text)
	if old != "" {
		if strings.Count(source, old) != 1 {
			t.Fatalf("%s holds %q %d times, not once", file, old, strings.Count(source, old))
		}
		source = strings.Replace(source, old, replacement, 1)
	}
	if err := os.WriteFile(path, []byte(source+appended), 0o644); err != nil {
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
