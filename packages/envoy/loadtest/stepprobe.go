package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const stepProbeRead = "/api/v1/whoami"

type commitReader func(ctx context.Context, nonce int64, markers []int64) ([]commitRow, error)

type probeStep struct {
	a       *api
	sf      seedFile
	mix     eventMix
	tokens  personTokens
	commits commitReader
	lg      *log.Logger
}

type probedWrite struct {
	marker int64
	kind   string
}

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
	reads := []struct {
		what string
		id   who
	}{
		{"a person's identity header (" + routePerson(0) + ")", who{person: routePerson(0)}},
		{"the stack's shared token", who{}},
		{"a personal agent token (" + routePerson(0) + "'s)", who{token: p.tokens[routePerson(0)]}},
	}
	for _, read := range reads {
		res := p.a.call(ctx, "GET", stepProbeRead, read.id, nil)
		if !res.ok() {
			failed = append(failed, fmt.Sprintf("GET %s with %s was answered %d %s %v", stepProbeRead, read.what, res.status, trunc(res.body), res.err))
		}
	}
	return failed
}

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

func runProbe(args []string) error {
	fs := newCommandFlagSet("probe", "[flags]",
		"Makes one write of each kind of a step's write mix and one read with each identity on the database the step measures.\nExits 1 on a write or read that was not answered 2xx, or a marked write with no commit row.")
	var ef endpointFlags
	ef.register(fs)
	seedPath := fs.String("seed", "", "seed.json path (default $LOADTEST_ROOT/seed.json)")
	mixFlag := fs.String("event-mix", defaultEventMix, "the step's write mix: a preset ("+eventMixPresetNames()+") or kind=weight,...; the probe writes each kind it gives a weight")
	tokensPath := fs.String("tokens", "", "the people's agent tokens (default $LOADTEST_ROOT/"+tokensFileName+", which loadgen seed-lists writes)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *seedPath == "" {
		*seedPath = filepath.Join(loadtestRoot(), "seed.json")
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	if *tokensPath, err = personalTokenPath(ep, ef.allowForeign, *tokensPath, "-tokens"); err != nil {
		return err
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
