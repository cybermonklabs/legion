package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

const (
	shareTree   = "github.com/sjawhar/envoy/internal/dispatch/plantshare"
	commitTree  = "github.com/sjawhar/envoy/internal/dispatch/plantcommit"
	shareFile   = "internal/dispatch/plantshare/share.go"
	stripFile   = "internal/dispatch/plantcommit/strip.go"
	stepKey     = "plantcommit.stepKey"
	stripAdvice = "take them off with plantcommit.WithoutStep before any transaction it opens, or hand it no context"
)

const shareHead = `package plantshare

import (
	"context"
	"net/http"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/plantcommit"
)

var (
	flights singleflight.Group
	once    sync.Once
	jobs    = make(chan func() error, 1)
	later   func() error
)

var _ = http.MethodGet

var _ = context.Background

var _ = plantcommit.Begin

`

const singleflightStub = `package singleflight

type Result struct {
	Val    any
	Err    error
	Shared bool
}

type Group struct{}

func (g *Group) Do(key string, fn func() (any, error)) (any, error, bool) {
	v, err := fn()
	return v, err, false
}

func (g *Group) DoChan(key string, fn func() (any, error)) <-chan Result {
	results := make(chan Result, 1)
	v, err := fn()
	results <- Result{Val: v, Err: err}
	return results
}
`

const nilStrip = `package plantcommit

import "context"

func WithoutStep(ctx context.Context) context.Context {
	return context.WithValue(ctx, stepKey{}, Step(nil))
}
`

const shareRoutesHead = `package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/plantcommit"
	"github.com/sjawhar/envoy/internal/dispatch/plantshare"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/shares", Handler: s.handleInertShares, Versions: onlyV2}
})

func (s *server) handleInertShares(w http.ResponseWriter, r *http.Request) {
	ctx := plantcommit.WithStep(r.Context(), func(context.Context) error { return nil })
	plantshare.Shared(ctx, r.WithContext(ctx))
	WriteJSON(w, http.StatusOK, nil)
}
`

func sharedTree(t *testing.T, body, strip, routes string) (tree, share string) {
	t.Helper()
	return sharedTreeAt(t, shareTree, body, strip, routes)
}

func sharedTreeAt(t *testing.T, at, body, strip, routes string) (tree, share string) {
	t.Helper()
	tree = copiedTree(t, filepath.Join(analysistest.TestData(), "inert"))
	share = shareHead + body
	files := map[string]string{
		"golang.org/x/sync/singleflight/singleflight.go": singleflightStub,
		commitTree + "/strip.go":                         strip,
		at + "/share.go":                                 share,
	}
	if routes != "" {
		files[apiTree+"/share_routes.go"] = strings.Replace(shareRoutesHead, `"`+shareTree+`"`, `"`+at+`"`, 1) + routes
	}
	for path, text := range files {
		file := filepath.Join(tree, "src", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return tree, share
}

func sharedReports(t *testing.T, tree string, census Census) []string {
	t.Helper()
	return sharedReportsIn(t, tree, census, shareFile)
}

func sharedReportsIn(t *testing.T, tree string, census Census, file string) []string {
	t.Helper()
	var got []string
	for _, line := range linttest.Reported(t, tree, newAnalyzer(census), linttest.Unmatched, apiTree, commitTree) {
		_, rest, _ := strings.Cut(line, ": ")
		switch {
		case strings.HasPrefix(rest, file+":"):
			got = append(got, rest)
		case strings.Contains(rest, "Census.UnsharedWork"):
			_, message, _ := strings.Cut(rest, ": ")
			got = append(got, "api: "+message)
		}
	}
	slices.Sort(got)
	return got
}

func lineOf(t *testing.T, text, from, marker string) int {
	t.Helper()
	start := strings.Index(text, from)
	at := strings.Index(text[max(start, 0):], marker)
	if start < 0 || at < 0 {
		t.Fatalf("the planted file holds no %q after %q", marker, from)
	}
	return strings.Count(text[:start+at], "\n") + 1
}

func sharedCensus(t *testing.T) Census {
	t.Helper()
	census := inertCensus(t)
	census.RequestStrips = map[string]string{"plantcommit.WithoutStep": stepKey}
	return census
}

type spot struct{ from, marker string }

func spotAt(marker string) spot { return spot{from: marker, marker: marker} }

func spotIn(from, marker string) spot { return spot{from: from, marker: marker} }

func shareReport(t *testing.T, share string, where spot, subject, message string) string {
	t.Helper()
	return fmt.Sprintf("%s:%d: capabilitycensus: stop: %s: %s", shareFile, lineOf(t, share, where.from, where.marker), subject, message)
}

func handedOn(t *testing.T, share string, where spot, how, held string, use spot, advice string) string {
	t.Helper()
	return shareReport(t, share, where, stepKey, fmt.Sprintf("a function value %s, %s and hands it on with the steps a context holds under that "+
		"key, at %s:%d: %s", how, held, shareFile, lineOf(t, share, use.from, use.marker), advice))
}

func unfollowed(t *testing.T, share string, where spot, how, value string) string {
	t.Helper()
	return shareReport(t, share, where, stepKey, fmt.Sprintf("a function value %s, is %s, which the census cannot follow to the function literals "+
		"it holds or to a function whose code it reads", how, value))
}

func goAdvice(function string) string {
	return stripAdvice + ", or name plantshare." + function + " in Census.UnsharedWork with why that work reaches no other request, pinning its code"
}

const (
	sharedDo     = "handed to singleflight.Group.Do, which runs it once for every caller that joins its key"
	sharedDoChan = "handed to singleflight.Group.DoChan, which runs it once for every caller that joins its key"
	startedByGo  = "started by a go statement"
)

const sharedRows = `func commitShared(ctx context.Context) error {
	_, err, _ := flights.Do("shared", func() (any, error) {
		return nil, plantcommit.Begin(ctx).Commit(ctx)
	})
	return err
}

func commitStripped(ctx context.Context) error {
	_, err, _ := flights.Do("stripped", func() (any, error) {
		stripped := plantcommit.WithoutStep(ctx)
		return nil, plantcommit.Begin(stripped).Commit(stripped)
	})
	return err
}

func commitBackground(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err, _ := flights.Do("background", func() (any, error) {
		background := context.Background()
		return nil, plantcommit.Begin(background).Commit(background)
	})
	return err
}

func commitOnce(ctx context.Context) {
	once.Do(func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	})
}

func commitOwnOnce(ctx context.Context) {
	var own sync.Once
	own.Do(func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	})
}

func queueCommit(ctx context.Context) {
	jobs <- func() error {
		return plantcommit.Begin(ctx).Commit(ctx)
	}
}

func keepCommit(ctx context.Context) {
	commit := func() error {
		return plantcommit.Begin(ctx).Commit(ctx)
	}
	later = commit
}

func runCommit(ctx context.Context) error {
	var step struct{ run func() error }
	step.run = func() error {
		return plantcommit.Begin(ctx).Commit(ctx)
	}
	return step.run()
}

func commitFor(r *http.Request) error {
	result := <-flights.DoChan("request", func() (any, error) {
		return nil, plantcommit.Begin(r.Context()).Commit(r.Context())
	})
	return result.Err
}

func commitDetached(r *http.Request) error {
	result := <-flights.DoChan("detached", func() (any, error) {
		detached := plantcommit.WithoutStep(context.WithoutCancel(r.Context()))
		return nil, plantcommit.Begin(detached).Commit(detached)
	})
	return result.Err
}

type holder struct{ run func() (any, error) }

func shareLiteral(ctx context.Context) error {
	_, err, _ := flights.Do("literal", func() (any, error) {
		return nil, plantcommit.Begin(ctx).Commit(ctx)
	})
	return err
}

func shareField(ctx context.Context) error {
	h := holder{run: func() (any, error) {
		return nil, plantcommit.Begin(ctx).Commit(ctx)
	}}
	_, err, _ := flights.Do("field", h.run)
	return err
}

func shareParam(fn func() (any, error)) error {
	_, err, _ := flights.Do("param", fn)
	return err
}

func callShareParam(ctx context.Context) error {
	return shareParam(func() (any, error) {
		return nil, plantcommit.Begin(ctx).Commit(ctx)
	})
}

func committer(ctx context.Context) func() (any, error) {
	return func() (any, error) {
		return nil, plantcommit.Begin(ctx).Commit(ctx)
	}
}

func shareReturned(ctx context.Context) error {
	_, err, _ := flights.Do("returned", committer(ctx))
	return err
}

type boundCommit struct{ ctx context.Context }

func (b boundCommit) run() (any, error) {
	return nil, plantcommit.Begin(b.ctx).Commit(b.ctx)
}

func shareMethod(ctx context.Context) error {
	_, err, _ := flights.Do("method", boundCommit{ctx: ctx}.run)
	return err
}

func shareHeld(ctx context.Context) error {
	held := boundCommit{ctx: ctx}
	_, err, _ := flights.Do("held", func() (any, error) {
		return nil, plantcommit.Begin(held.ctx).Commit(held.ctx)
	})
	return err
}

type heldRequest struct{ request *http.Request }

func shareHeldRequest(r *http.Request) error {
	held := heldRequest{request: r}
	result := <-flights.DoChan("held request", func() (any, error) {
		return nil, plantcommit.Begin(held.request.Context()).Commit(held.request.Context())
	})
	return result.Err
}

func shareAlias(ctx context.Context) error {
	run := flights.Do
	_, err, _ := run("alias", func() (any, error) {
		return nil, plantcommit.Begin(ctx).Commit(ctx)
	})
	return err
}

func shareEach(runs []func() (any, error)) {
	for _, run := range runs {
		_, _, _ = flights.Do("each", run)
	}
}

type counter struct{ n int }

func (c *counter) count() (any, error) {
	c.n++
	return c.n, nil
}

func shareCounter() error {
	c := &counter{}
	_, err, _ := flights.Do("counter", c.count)
	return err
}

func loadNothing() (any, error) {
	return nil, nil
}

func shareFunction() error {
	_, err, _ := flights.Do("function", loadNothing)
	return err
}

type hooks struct{ run func() error }

var kept *hooks

func keepHooks(h *hooks) {
	kept = h
}

func Shared(ctx context.Context, r *http.Request) {
	_ = commitShared(ctx)
	_ = commitStripped(ctx)
	_ = commitBackground(ctx)
	commitOnce(ctx)
	commitOwnOnce(ctx)
	queueCommit(ctx)
	keepCommit(ctx)
	_ = runCommit(ctx)
	_ = commitFor(r)
	_ = commitDetached(r)
	_ = shareLiteral(ctx)
	_ = shareField(ctx)
	_ = callShareParam(ctx)
	_ = shareReturned(ctx)
	_ = shareMethod(ctx)
	_ = shareHeld(ctx)
	_ = shareHeldRequest(r)
	_ = shareAlias(ctx)
	shareEach(nil)
	_ = shareCounter()
	_ = shareFunction()
	keepHooks(nil)
}
`

func TestAFunctionValueARunnerCanShareTakesTheRequestsStepsOffEachContextItCaptures(t *testing.T) {
	t.Parallel()
	tree, share := sharedTree(t, sharedRows, nilStrip, "\n")
	census := sharedCensus(t)
	census.UnsharedWork = map[string]CarryEntry{
		"plantshare.shareField": {Reason: "its holder's literal commits for the request that runs it alone", Code: plantedHash(t, share, "shareField")},
		"plantshare.shareParam": {Reason: "the function it is handed commits for the request that hands it alone", Code: "0000000000000000"},
	}
	once := "handed to sync.Once.Do on once, which is not the function's own"
	want := []string{
		handedOn(t, share, spotAt(`flights.Do("shared"`), sharedDo, "captures ctx", spotIn(`flights.Do("shared"`, "plantcommit.Begin(ctx)"), stripAdvice),
		handedOn(t, share, spotAt("once.Do("), once, "captures ctx", spotIn("once.Do(", "plantcommit.Begin(ctx)"), stripAdvice),
		handedOn(t, share, spotAt("jobs <- "), "sent on jobs", "captures ctx", spotIn("jobs <- ", "plantcommit.Begin(ctx)"), stripAdvice),
		handedOn(t, share, spotAt("later = "), "stored in later", "captures ctx", spotIn("commit := func", "plantcommit.Begin(ctx)"), stripAdvice),
		handedOn(t, share, spotAt(`flights.DoChan("request"`), sharedDoChan, "captures r",
			spotIn(`flights.DoChan("request"`, "plantcommit.Begin(r.Context())"), stripAdvice),
		handedOn(t, share, spotAt(`flights.Do("literal"`), sharedDo, "captures ctx", spotIn(`flights.Do("literal"`, "plantcommit.Begin(ctx)"),
			stripAdvice),
		unfollowed(t, share, spotAt(`flights.Do("param"`), sharedDo, "fn"),
		shareReport(t, share, spotAt("func shareParam"), "plantshare.shareParam", "its entry of Census.UnsharedWork pins its code as 0000000000000000, and "+
			"that code now hashes to "+plantedHash(t, share, "shareParam")),
		unfollowed(t, share, spotAt(`flights.Do("returned"`), sharedDo, "committer(ctx)"),
		handedOn(t, share, spotAt(`flights.Do("method"`), sharedDo, "receives its receiver boundCommit{…}",
			spotIn("func (b boundCommit) run", "plantcommit.Begin(b.ctx)"), stripAdvice),
		handedOn(t, share, spotAt(`flights.Do("held"`), sharedDo, "captures held", spotIn(`flights.Do("held"`, "plantcommit.Begin(held.ctx)"),
			stripAdvice),
		handedOn(t, share, spotAt(`flights.DoChan("held request"`), sharedDoChan, "captures held",
			spotIn(`flights.DoChan("held request"`, "plantcommit.Begin(held.request.Context())"), stripAdvice),
		shareReport(t, share, spotAt("run := flights.Do"), stepKey, "it takes singleflight.Group.Do as a value, flights.Do, whose calls the census "+
			"cannot follow to the function values they hand it: call the runner where it is named"),
		unfollowed(t, share, spotAt(`flights.Do("each"`), sharedDo, "run"),
		fmt.Sprintf("%s:%d: capabilitycensus: unread: plantshare.runCommit: it calls step.run, a func value the census cannot follow, so a rule or a "+
			"write beneath it is unread: call the function itself, or store only functions the program names where it calls through (on the installer "+
			"walk)", shareFile, lineOf(t, share, "func runCommit", "return step.run()")),
	}
	slices.Sort(want)
	linttest.Expect(t, sharedReports(t, tree, census), want...)
}

const goRows = `func goCaptured(ctx context.Context) {
	go func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	}()
}

func goReceived(ctx context.Context) {
	go commitWith(ctx)
}

func commitWith(ctx context.Context) {
	_ = plantcommit.Begin(ctx).Commit(ctx)
}

func goDetached(ctx context.Context) {
	go func() {
		detached := context.WithoutCancel(ctx)
		_ = plantcommit.Begin(detached).Commit(detached)
	}()
}

func goStripped(ctx context.Context) {
	go func() {
		stripped := plantcommit.WithoutStep(ctx)
		_ = plantcommit.Begin(stripped).Commit(stripped)
	}()
}

func goReceivedStripped(ctx context.Context) {
	go commitWith(plantcommit.WithoutStep(ctx))
}

func goBackground() {
	go func() {
		background := context.Background()
		_ = plantcommit.Begin(background).Commit(background)
	}()
}

type job struct{ ctx context.Context }

func (j *job) commit() {
	_ = plantcommit.Begin(j.ctx).Commit(j.ctx)
}

func goReceiver(ctx context.Context) {
	j := &job{ctx: ctx}
	go j.commit()
}

func goAudit(ctx context.Context) {
	go plantcommit.Audit(ctx)
}

func goParam(fn func()) {
	go fn()
}

func goWork(ctx context.Context) {
	work := func() {
		stripped := plantcommit.WithoutStep(ctx)
		_ = plantcommit.Begin(stripped).Commit(stripped)
	}
	go work()
}

type pending struct {
	done chan struct{}
	err  error
}

var reads = map[string]*pending{}

func sharePending(ctx context.Context, key string) error {
	read, joined := reads[key]
	if !joined {
		read = &pending{done: make(chan struct{})}
		reads[key] = read
		go func() {
			readCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			defer cancel()
			read.err = plantcommit.Begin(readCtx).Commit(readCtx)
			close(read.done)
		}()
	}
	<-read.done
	return read.err
}

func sharePendingStripped(ctx context.Context, key string) error {
	read, joined := reads[key]
	if !joined {
		read = &pending{done: make(chan struct{})}
		reads[key] = read
		go func() {
			readCtx, cancel := context.WithCancel(context.WithoutCancel(plantcommit.WithoutStep(ctx)))
			defer cancel()
			read.err = plantcommit.Begin(readCtx).Commit(readCtx)
			close(read.done)
		}()
	}
	<-read.done
	return read.err
}

func goPinned(ctx context.Context) {
	go func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	}()
}

func goStale(ctx context.Context) {
	go func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	}()
}

func Outside(ctx context.Context) {
	go func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	}()
}

func Elsewhere(ctx context.Context) {
	go func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	}()
}

func Shared(ctx context.Context, r *http.Request) {
	goCaptured(ctx)
	goReceived(ctx)
	goDetached(ctx)
	goStripped(ctx)
	goReceivedStripped(ctx)
	goBackground()
	goReceiver(ctx)
	goAudit(ctx)
	goParam(func() {})
	goWork(ctx)
	_ = sharePending(ctx, "pending")
	_ = sharePendingStripped(ctx, "stripped")
	goPinned(ctx)
	goStale(ctx)
}
`

const goRoutes = `
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/shares/plain", Handler: s.handleInertSharesPlain, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/shares/installed", Handler: s.handleInertSharesInstalled, Versions: onlyV2}
})

func (s *server) handleInertSharesPlain(w http.ResponseWriter, r *http.Request) {
	plantshare.Outside(r.Context())
	plantshare.Elsewhere(r.Context())
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) handleInertSharesInstalled(w http.ResponseWriter, r *http.Request) {
	plantshare.Elsewhere(installShareStep(r.Context()))
	WriteJSON(w, http.StatusOK, nil)
}

func installShareStep(ctx context.Context) context.Context {
	return plantcommit.WithStep(ctx, func(context.Context) error { return nil })
}
`

func plantedHash(t *testing.T, text, function string) string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "share.go", text, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, declared := range file.Decls {
		if decl, ok := declared.(*ast.FuncDecl); ok && decl.Name.Name == function {
			return declarationHash(fset, &ast.FuncDecl{Recv: decl.Recv, Name: decl.Name, Type: decl.Type, Body: decl.Body})
		}
	}
	t.Fatalf("the planted file declares no %s", function)
	return ""
}

func TestAGoStatementTakesTheRequestsStepsOffTheContextItsFunctionGets(t *testing.T) {
	t.Parallel()
	tree, share := sharedTree(t, goRows, nilStrip, goRoutes)
	census := sharedCensus(t)
	census.UnsharedWork = map[string]CarryEntry{
		"plantshare.goPinned":     {Reason: "its literal's commit reaches no other request", Code: plantedHash(t, share, "goPinned")},
		"plantshare.goStale":      {Reason: "its literal's commit reaches no other request", Code: "0000000000000000"},
		"plantshare.goBackground": {Reason: "it captures no context", Code: plantedHash(t, share, "goBackground")},
		"plantshare.goNowhere":    {Reason: "it starts nothing", Code: "0000000000000000"},
	}
	goLiteral := "go func() {"
	want := []string{
		handedOn(t, share, spotIn("func goCaptured", goLiteral), startedByGo, "captures ctx", spotIn("func goCaptured", "plantcommit.Begin(ctx)"),
			goAdvice("goCaptured")),
		handedOn(t, share, spotAt("go commitWith(ctx)"), startedByGo, "receives ctx", spotIn("func commitWith", "plantcommit.Begin(ctx)"),
			goAdvice("goReceived")),
		handedOn(t, share, spotIn("func goDetached", goLiteral), startedByGo, "captures ctx", spotIn("func goDetached", "context.WithoutCancel(ctx)"),
			goAdvice("goDetached")),
		handedOn(t, share, spotAt("go j.commit()"), startedByGo, "receives its receiver j", spotIn("func (j *job) commit", "plantcommit.Begin(j.ctx)"),
			goAdvice("goReceiver")),
		shareReport(t, share, spotAt("go plantcommit.Audit(ctx)"), stepKey, "a function value started by a go statement, hands ctx to "+
			"plantcommit.Audit, whose code the census does not read in this package: "+goAdvice("goAudit")),
		unfollowed(t, share, spotAt("go fn()"), startedByGo, "fn"),
		handedOn(t, share, spotIn("func sharePending(", goLiteral), startedByGo, "captures ctx", spotIn("func sharePending(", "context.WithoutCancel(ctx)"),
			goAdvice("sharePending")),
		handedOn(t, share, spotIn("func goStale", goLiteral), startedByGo, "captures ctx", spotIn("func goStale", "plantcommit.Begin(ctx)"),
			goAdvice("goStale")),
		shareReport(t, share, spotAt("func goStale"), "plantshare.goStale", "its entry of Census.UnsharedWork pins its code as 0000000000000000, and "+
			"that code now hashes to "+plantedHash(t, share, "goStale")),
		handedOn(t, share, spotIn("func Elsewhere", goLiteral), startedByGo, "captures ctx", spotIn("func Elsewhere", "plantcommit.Begin(ctx)"),
			goAdvice("Elsewhere")),
		"api: capabilitycensus: stop: plantshare.goBackground: Census.UnsharedWork names it, and no fault of it is on the walk of a route that " +
			"installs a request's steps: take the entry off",
		"api: capabilitycensus: stop: plantshare.goNowhere: Census.UnsharedWork names it, and no fault of it is on the walk of a route that " +
			"installs a request's steps: take the entry off",
	}
	slices.Sort(want)
	linttest.Expect(t, sharedReports(t, tree, census), want...)
}

const checkedStrips = `package plantcommit

import "context"

func WithoutStep(ctx context.Context) context.Context {
	return context.WithValue(ctx, stepKey{}, Step(nil))
}

func WithoutStepOrAudit(ctx context.Context) context.Context {
	return context.WithValue(WithoutStep(ctx), auditKey{}, Step(nil))
}

func WithoutStepThenAudit(ctx context.Context) context.Context {
	return context.WithValue(context.WithValue(ctx, auditKey{}, Step(nil)), stepKey{}, Step(nil))
}

func WithStepKept(ctx context.Context) context.Context {
	return context.WithValue(ctx, stepKey{}, Step(func(context.Context) error { return nil }))
}

func WithStepRestored(ctx context.Context) context.Context {
	var restored any = stepKey{}
	return context.WithValue(context.WithValue(ctx, stepKey{}, Step(nil)), restored, Step(func(context.Context) error { return nil }))
}

func WithStepCommitted(ctx context.Context) context.Context {
	_ = Begin(ctx).Commit(ctx)
	return context.WithValue(ctx, stepKey{}, Step(nil))
}
`

func TestARequestStripAnswersNilUnderItsKeyAndHandsItsContextNowhereElse(t *testing.T) {
	t.Parallel()
	tree, _ := sharedTree(t, "", checkedStrips, "")
	census := sharedCensus(t)
	for _, strip := range []string{"WithoutStepOrAudit", "WithoutStepThenAudit", "WithStepKept", "WithStepRestored", "WithStepCommitted"} {
		census.RequestStrips["plantcommit."+strip] = stepKey
	}
	var want []string
	for _, strip := range []string{"WithStepCommitted", "WithStepKept", "WithStepRestored"} {
		want = append(want, fmt.Sprintf("internal/dispatch/plantcommit: %s:%d: capabilitycensus: stop: plantcommit.%s: Census.RequestStrips names it for "+
			"%s, and a return of it answers no context that holds nil under that key, or it hands the context it is handed to more than that return",
			stripFile, lineOf(t, checkedStrips, "func "+strip, "func "+strip), strip, stepKey))
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, tree, newAnalyzer(census), linttest.Unmatched, shareTree, commitTree), want...)
}

const (
	outsideShareTree = "github.com/sjawhar/envoy/internal/plantshare"
	outsideShareFile = "internal/plantshare/share.go"
)

const outsideRows = `func Elsewhere(ctx context.Context) {
	go func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	}()
}

func flightElsewhere(ctx context.Context) error {
	_, err, _ := flights.Do("elsewhere", func() (any, error) {
		return nil, plantcommit.Begin(ctx).Commit(ctx)
	})
	return err
}

func Shared(ctx context.Context, r *http.Request) {
	_ = flightElsewhere(ctx)
}
`

func TestASharedRunnerOutsideTheDispatchPackagesTakesTheRequestsStepsOff(t *testing.T) {
	t.Parallel()
	tree, share := sharedTreeAt(t, outsideShareTree, outsideRows, nilStrip, goRoutes[:strings.Index(goRoutes, "\nfunc (s *server) handleInertSharesPlain")]+`
func (s *server) handleInertSharesPlain(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) handleInertSharesInstalled(w http.ResponseWriter, r *http.Request) {
	plantshare.Elsewhere(installShareStep(r.Context()))
	WriteJSON(w, http.StatusOK, nil)
}

func installShareStep(ctx context.Context) context.Context {
	return plantcommit.WithStep(ctx, func(context.Context) error { return nil })
}
`)
	at := func(from, marker string) int { return lineOf(t, share, from, marker) }
	want := []string{
		fmt.Sprintf("%s:%d: capabilitycensus: stop: %s: a function value started by a go statement, captures ctx and hands it on with the steps a "+
			"context holds under that key, at %s:%d: %s, or name plantshare.Elsewhere in Census.UnsharedWork with why that work reaches no other "+
			"request, pinning its code", outsideShareFile, at("func Elsewhere", "go func() {"), stepKey, outsideShareFile,
			at("func Elsewhere", "plantcommit.Begin(ctx)"), stripAdvice),
		fmt.Sprintf("%s:%d: capabilitycensus: stop: %s: a function value %s, captures ctx and hands it on with the steps a context holds under "+
			"that key, at %s:%d: %s", outsideShareFile, at("func flightElsewhere", "flights.Do("), stepKey, sharedDo, outsideShareFile,
			at("func flightElsewhere", "plantcommit.Begin(ctx)"), stripAdvice),
	}
	slices.Sort(want)
	linttest.Expect(t, sharedReportsIn(t, tree, sharedCensus(t), outsideShareFile), want...)
}

const spellingRows = `func commitAndCancel(ctx context.Context, cancel context.CancelFunc) {
	defer cancel()
	_ = plantcommit.Begin(ctx).Commit(ctx)
}

func goSpread(ctx context.Context) {
	go commitAndCancel(context.WithCancel(ctx))
}

func goSpreadStripped(ctx context.Context) {
	go commitAndCancel(context.WithCancel(plantcommit.WithoutStep(ctx)))
}

func pair(ctx context.Context) (string, func() (any, error)) {
	return "pair", func() (any, error) {
		return nil, plantcommit.Begin(ctx).Commit(ctx)
	}
}

func sharePair(ctx context.Context) error {
	_, err, _ := flights.Do(pair(ctx))
	return err
}

func stepped(ctx context.Context) (string, func() error) {
	return "stepped", func() error {
		return plantcommit.Begin(ctx).Commit(ctx)
	}
}

func keepStepped(ctx context.Context) {
	_, later = stepped(ctx)
}

type embedded struct{ context.Context }

func (e embedded) commit() {
	_ = plantcommit.Begin(e.Context).Commit(e.Context)
}

func goEmbedded(ctx context.Context) {
	e := embedded{Context: ctx}
	go func() {
		e.commit()
	}()
}

func goEmbeddedErr(ctx context.Context) {
	e := embedded{Context: ctx}
	go func() {
		_ = e.Err()
	}()
}

type committing interface {
	context.Context
	Commit() error
}

func goCommitting(c committing) {
	go func() {
		_ = c.Commit()
	}()
}

func onceExpression(ctx context.Context) {
	(*sync.Once).Do(&once, func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	})
}

func onceOwnExpression(ctx context.Context) {
	var own sync.Once
	(*sync.Once).Do(&own, func() {
		_ = plantcommit.Begin(ctx).Commit(ctx)
	})
}

type started struct{ ctx context.Context }

func (s *started) commitWith(label string) {
	_ = plantcommit.Begin(s.ctx).Commit(s.ctx)
}

func goExpression(ctx context.Context) {
	s := &started{ctx: ctx}
	go (*started).commitWith(s, "label")
}

func Shared(ctx context.Context, r *http.Request) {
	goSpread(ctx)
	goSpreadStripped(ctx)
	_ = sharePair(ctx)
	keepStepped(ctx)
	goEmbedded(ctx)
	goEmbeddedErr(ctx)
	goCommitting(nil)
	onceExpression(ctx)
	onceOwnExpression(ctx)
	goExpression(ctx)
}
`

func TestARunnerIsReadByTheTypesOfEveryArgumentTupleResultAndReceiverItIsHanded(t *testing.T) {
	t.Parallel()
	tree, share := sharedTree(t, spellingRows, nilStrip, "\n")
	want := []string{
		handedOn(t, share, spotAt("go commitAndCancel(context.WithCancel(ctx))"), startedByGo, "receives result 1 of context.WithCancel(ctx)",
			spotIn("func commitAndCancel", "plantcommit.Begin(ctx)"), goAdvice("goSpread")),
		unfollowed(t, share, spotAt("flights.Do(pair(ctx))"), sharedDo, "result 2 of pair(ctx)"),
		unfollowed(t, share, spotAt("_, later = stepped(ctx)"), "stored in later", "result 2 of stepped(ctx)"),
		handedOn(t, share, spotIn("func goEmbedded(", "go func() {"), startedByGo, "captures e", spotIn("func goEmbedded(", "e.commit()"),
			goAdvice("goEmbedded")),
		handedOn(t, share, spotIn("func goCommitting", "go func() {"), startedByGo, "captures c", spotIn("func goCommitting", "c.Commit()"),
			goAdvice("goCommitting")),
		handedOn(t, share, spotAt("(*sync.Once).Do(&once"), "handed to sync.Once.Do on &once, which is not the function's own", "captures ctx",
			spotIn("func onceExpression", "plantcommit.Begin(ctx)"), stripAdvice),
		handedOn(t, share, spotAt("go (*started).commitWith(s"), startedByGo, "receives its receiver s",
			spotIn("func (s *started) commitWith", "plantcommit.Begin(s.ctx)"), goAdvice("goExpression")),
	}
	slices.Sort(want)
	linttest.Expect(t, sharedReports(t, tree, sharedCensus(t)), want...)
}

const contextValueRows = `var (
	cancelled context.CancelFunc
	stopped   func() bool
	held      func()
)

func keepCancel(ctx context.Context) {
	_, cancelled = context.WithCancel(ctx)
	stopped = context.AfterFunc(ctx, func() {})
}

func makeStop(ctx context.Context) func() {
	return func() { _ = plantcommit.Begin(ctx).Commit(ctx) }
}

func keepStop(ctx context.Context) {
	held = makeStop(ctx)
}

func Shared(ctx context.Context, r *http.Request) {
	keepCancel(ctx)
	keepStop(ctx)
}
`

func TestAFuncValueOfPackageContextRunsContextsCodeAndAModuleFuncValueStillFaults(t *testing.T) {
	t.Parallel()
	tree, share := sharedTree(t, contextValueRows, nilStrip, "\n")
	linttest.Expect(t, sharedReports(t, tree, sharedCensus(t)),
		unfollowed(t, share, spotAt("held = makeStop(ctx)"), "stored in held", "makeStop(ctx)"))
	t.Run("tuple parent effects and unknown origins", func(t *testing.T) {
		const path = "github.com/sjawhar/envoy/internal/contextcallbacks"
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/callbacks.go": `package contextcallbacks
import "context"
var opaque func()
var supplier = context.WithCancel
type custom struct { context.Context }
func (c custom) Err() error { opaque(); return nil }
func accept(_ context.Context, cancel context.CancelFunc) { defer cancel() }
func modulePair(ctx context.Context) (context.Context, context.CancelFunc) { return ctx, opaque }
func parent(ctx context.Context) { accept(context.WithCancel(custom{ctx})) }
func module(ctx context.Context) { accept(modulePair(ctx)) }
func indirect(ctx context.Context) { accept(supplier(ctx)) }
`})
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		inspect := &analysis.Analyzer{
			Name:     "tuplecontextcallbacks",
			Doc:      "checks tuple cancellation callbacks retain parent effects and unknown origins",
			Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
				r := &reader{
					pass: pass, prog: prog, nodes: map[*program.Func]*node{}, named: map[string][]*node{},
					funcsRead: map[funcsKey]funcs{}, storedNames: map[string]string{},
				}
				r.declare(nil)
				for _, n := range r.all {
					r.readCalls(n)
				}
				for _, row := range []struct {
					caller string
					method bool
					unread bool
				}{
					{caller: "parent", method: true},
					{caller: "module", unread: true},
					{caller: "indirect", unread: true},
				} {
					caller := r.nodes[prog.Func(path, row.caller)]
					if caller == nil {
						t.Fatalf("the summary omitted contextcallbacks.%s", row.caller)
					}
					var found bool
					for _, c := range caller.calls {
						if c.site.Callee.Path != path || c.site.Callee.Name != "accept" {
							continue
						}
						found = true
						got := r.argumentFuncs(caller, c, 1)
						wantFunctions := 0
						if row.method {
							wantFunctions = 1
						}
						if got.unread != row.unread || got.inert != !row.unread || len(got.fns) != wantFunctions {
							t.Errorf("%s callback origins = %+v, want %d function(s), unread %t and inert %t",
								row.caller, got, wantFunctions, row.unread, !row.unread)
						}
						if row.method && len(got.fns) == 1 && got.fns[0].fn != prog.Func(path, "custom.Err") {
							t.Errorf("%s callback runs %s, want custom.Err", row.caller, got.fns[0].name)
						}
						for _, index := range []int{-1, 0, 2} {
							if got := r.funcArgument(caller, c, index); got.kind != program.ReadUnread {
								t.Errorf("%s callback slot %d = %v, want ReadUnread", row.caller, index, got.kind)
							}
						}
					}
					if !found {
						t.Errorf("%s has no summarized accept call", row.caller)
					}
				}
				return nil, nil
			},
		}
		analysistest.Run(t, dir, inspect, path)
	})
}
