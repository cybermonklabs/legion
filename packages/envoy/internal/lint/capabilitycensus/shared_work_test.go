package capabilitycensus

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	shareTree  = "github.com/sjawhar/envoy/internal/dispatch/plantshare"
	commitTree = "github.com/sjawhar/envoy/internal/dispatch/plantcommit"
	shareFile  = "internal/dispatch/plantshare/share.go"
	stripFile  = "internal/dispatch/plantcommit/strip.go"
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

func sharedTree(t *testing.T, body, strip string) (tree, share string) {
	t.Helper()
	tree = copiedTree(t, filepath.Join(analysistest.TestData(), "inert"))
	share = shareHead + body
	for path, text := range map[string]string{
		"golang.org/x/sync/singleflight/singleflight.go": singleflightStub,
		commitTree + "/strip.go":                         strip,
		shareTree + "/share.go":                          share,
	} {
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
	census.RequestStrips = map[string]string{"plantcommit.WithoutStep": "plantcommit.stepKey"}
	return census
}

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
`

func TestAFunctionValueARunnerCanShareTakesTheRequestsStepsOffEachContextItCaptures(t *testing.T) {
	t.Parallel()
	tree, share := sharedTree(t, sharedRows, nilStrip)
	var want []string
	for _, fault := range []struct {
		at, from, use, how, captured string
	}{
		{at: `flights.Do("shared"`, use: "plantcommit.Begin(ctx)", captured: "ctx",
			how: "handed to singleflight.Group.Do, which runs it once for every caller that joins its key"},
		{at: "once.Do(", use: "plantcommit.Begin(ctx)", captured: "ctx", how: "handed to sync.Once.Do on once, which is not the function's own"},
		{at: "jobs <- ", use: "plantcommit.Begin(ctx)", captured: "ctx", how: "sent on jobs"},
		{at: "later = ", from: "commit := func", use: "plantcommit.Begin(ctx)", captured: "ctx", how: "stored in later"},
		{at: `flights.DoChan("request"`, use: "plantcommit.Begin(r.Context())", captured: "r",
			how: "handed to singleflight.Group.DoChan, which runs it once for every caller that joins its key"},
	} {
		from := cmp.Or(fault.from, fault.at)
		want = append(want, fmt.Sprintf("internal/dispatch/plantshare: %s:%d: capabilitycensus: stop: plantcommit.stepKey: a function value %s, captures %s "+
			"and hands it on with the steps a context holds under that key, at %s:%d: take them off with plantcommit.WithoutStep before any "+
			"transaction it opens, or capture no context", shareFile, lineOf(t, share, fault.at, fault.at), fault.how, fault.captured, shareFile,
			lineOf(t, share, from, fault.use)))
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, tree, newAnalyzer(sharedCensus(t)), linttest.Unmatched, shareTree, commitTree), want...)
}

func TestARequestStripAnswersNilUnderItsKey(t *testing.T) {
	t.Parallel()
	strip := strings.Replace(nilStrip, "Step(nil)", "Step(func(context.Context) error { return nil })", 1)
	tree, _ := sharedTree(t, "", strip)
	linttest.Expect(t, linttest.Reported(t, tree, newAnalyzer(sharedCensus(t)), linttest.Unmatched, shareTree, commitTree),
		fmt.Sprintf("internal/dispatch/plantcommit: %s:%d: capabilitycensus: stop: plantcommit.WithoutStep: Census.RequestStrips names it for "+
			"plantcommit.stepKey, and a return of it answers no context that holds nil under that key", stripFile, lineOf(t, strip, "func WithoutStep", "func WithoutStep")))
}
