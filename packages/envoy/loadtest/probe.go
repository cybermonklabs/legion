package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

// probeRead is the path the probe reads once with each identity: the caller's own identity, which
// every credential reads.
const probeRead = "/api/v1/whoami"

// commitReader reads the commit rows of the given markers of the run with this nonce:
// readCommits on the stack's Postgres, a stand-in in a test.
type commitReader func(ctx context.Context, nonce int64, markers []int64) ([]commitRow, error)

// probeStep is what one probe of a step sends: one write of each kind of the step's write mix on
// the issue it names, as the run's writer sends them, and one read with each identity a route can
// have.
type probeStep struct {
	a       *api
	sf      seedFile
	mix     eventMix
	tokens  personTokens
	commits commitReader
	lg      *log.Logger
}

// probedWrite is a write of the probe that was answered 2xx: its marker and its kind. The probe
// numbers its markers in the order of eventKinds, so a slice of them is in both orders.
type probedWrite struct {
	marker int64
	kind   string
}

// run sends the probe's writes and reads and answers what failed, one line each, none when the
// step can drive and time its workload: a write that was not answered 2xx, a write answered 2xx
// whose marker has no row of its kind's primary event in public.loadtest_event_commits (so the
// step's delivery join could not time it), and a read with an identity that was not answered 2xx.
// The writes land on the first issue of seed.json as a session, each with a marker of the probe's
// own nonce, and the issue's spec is put back to the revision token the seed left (r0) after
// them, since a step's writer starts every spec at it.
func (p probeStep) run(ctx context.Context, nonce int64) []string {
	var failed []string
	w := newWriter(p.a, p.sf, nil, nonce, p.lg)
	is := p.sf.Issues[0]
	var written []probedWrite
	var marker int64
	for _, kind := range eventKinds {
		if p.mix.Weights[kind] <= 0 {
			continue
		}
		marker++
		plan := eventPlan{marker: marker, kind: kind, issue: 0, session: 0}
		switch kind {
		case kindAnchored:
			plan.quote = is.Quotes[0]
		case kindReply:
			roots := append(append([]string(nil), is.AnchoredCommentIDs...), is.PlainCommentIDs...)
			plan.replyTo = roots[0]
		}
		rec := w.do(ctx, plan)
		if rec.TransportErr != "" || rec.Status/100 != 2 {
			failed = append(failed, fmt.Sprintf("the %s write on %s was answered %d %s %s", kind, is.Key, rec.Status, rec.Code, rec.TransportErr))
			continue
		}
		written = append(written, probedWrite{marker: marker, kind: kind})
	}
	if restore := p.restoreRevision(ctx, w); restore != "" {
		failed = append(failed, restore)
	}
	if len(written) > 0 {
		markers := make([]int64, len(written))
		for index, sent := range written {
			markers[index] = sent.marker
		}
		rows, err := p.commits(ctx, nonce, markers)
		if err != nil {
			failed = append(failed, fmt.Sprintf("the commit rows of the probe's writes could not be read: %v", err))
		} else {
			byMarker := commitsByMarker(rows)
			for _, sent := range written {
				if primaryCommit(byMarker[sent.marker], primaryEventType[sent.kind]) == nil {
					failed = append(failed, fmt.Sprintf("the %s write was answered 2xx and its %s event (marker %s) has no row in public.loadtest_event_commits", sent.kind, primaryEventType[sent.kind], markerTag(nonce, sent.marker)))
				}
			}
		}
	}
	login := listseed.Login(0)
	reads := []struct {
		what string
		id   who
	}{
		{"a person's identity header (" + login + ")", who{person: login}},
		{"the stack's shared token", who{}},
		{"a personal agent token (" + login + "'s)", who{token: p.tokens[login]}},
	}
	for _, read := range reads {
		res := p.a.call(ctx, "GET", probeRead, read.id, nil)
		if !res.ok() {
			failed = append(failed, fmt.Sprintf("GET %s with %s was answered %d %s %v", probeRead, read.what, res.status, trunc(res.body), res.err))
		}
	}
	return failed
}

// restoreRevision puts the probed issue's spec back to the revision token the seed left, r0, after
// the probe's edit and upload moved it: the step's writer starts every spec at r0, and a spec at
// another token would refuse its first edit there. It answers what failed, "" when nothing did.
func (p probeStep) restoreRevision(ctx context.Context, w *writer) string {
	if p.mix.Weights[kindEdit] <= 0 && p.mix.Weights[kindUpload] <= 0 {
		return ""
	}
	res, markdown, _ := w.specText(ctx, 0, who{})
	n, ok := currentRevision(markdown)
	if !ok {
		return fmt.Sprintf("the spec of %s could not be read back after the probe's writes: %d %s %v", p.sf.Issues[0].Key, res.status, trunc(res.body), res.err)
	}
	if n == 0 {
		return ""
	}
	body := map[string]any{
		"ops":     []map[string]any{{"op": "replace", "find": revisionToken(n), "with": revisionToken(0)}},
		"summary": "probe: back to the seed's revision token",
		"actor":   sessionActor(sessionID(0)),
	}
	res = p.a.call(ctx, "POST", "/api/v1/artifacts/"+p.sf.Issues[0].ArtifactID+"/edits", who{}, body)
	if !res.ok() {
		return fmt.Sprintf("the spec of %s could not be put back to %s: %d %s %v", p.sf.Issues[0].Key, revisionToken(0), res.status, trunc(res.body), res.err)
	}
	return ""
}

// runProbe is `loadgen probe`, which `run-step.sh --probe` runs between the step's reset and its
// `loadgen run`, on the clone the step measures: one write of each kind of the step's write mix,
// each with a marker, and one read with each identity (a person's header, the shared token, a
// personal token). It exits 1, naming each failure, when any of them was not answered 2xx or a
// marked write left no commit row, so a step that could not drive and time its workload ends
// before it measures.
func runProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	var ef endpointFlags
	ef.register(fs)
	seedPath := fs.String("seed", "", "seed.json path (default $LOADTEST_ROOT/seed.json)")
	mixFlag := fs.String("event-mix", defaultEventMix, "the step's write mix: a preset ("+eventMixPresetNames()+") or kind=weight,...; the probe writes each kind it gives a weight")
	tokensPath := fs.String("tokens", "", "the people's agent tokens (default $LOADTEST_ROOT/"+tokensFileName+", which loadgen seed-lists writes)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *seedPath == "" {
		*seedPath = filepath.Join(loadtestRoot(), "seed.json")
	}
	if *tokensPath == "" {
		*tokensPath = filepath.Join(loadtestRoot(), tokensFileName)
	}
	mix, err := parseEventMix(*mixFlag)
	if err != nil {
		return err
	}
	sf, err := readSeed(*seedPath)
	if err != nil {
		return err
	}
	if err := checkSeedMix(sf, mix, *seedPath); err != nil {
		return err
	}
	tokens, err := readTokens(*tokensPath)
	if err != nil {
		return err
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	p := probeStep{a: newAPI(ep.dispatch, ep.token, 4), sf: sf, mix: mix, tokens: tokens,
		commits: func(ctx context.Context, nonce int64, markers []int64) ([]commitRow, error) {
			return readCommits(ctx, ep.pg, nonce, markers)
		},
		lg: log.New(os.Stderr, "probe: ", 0)}
	return p.report(ctx, newMarkerNonce(), os.Stdout)
}

// report runs the probe and prints its verdict to out: PASS, or each failure and an error that
// counts them, joined with the write's own error where out refused the lines.
func (p probeStep) report(ctx context.Context, nonce int64, out io.Writer) error {
	failed := p.run(ctx, nonce)
	if len(failed) == 0 {
		_, err := fmt.Fprintf(out, "probe: PASS: each write of the mix %s committed with its marker, and each identity read 2xx\n", p.mix.Name)
		return err
	}
	var b strings.Builder
	for _, line := range failed {
		fmt.Fprintf(&b, "probe: FAIL: %s\n", line)
	}
	_, err := io.WriteString(out, b.String())
	return errors.Join(fmt.Errorf("%d probe failure(s): the step cannot drive and time its workload", len(failed)), err)
}
