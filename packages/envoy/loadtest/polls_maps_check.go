package main

// loadgen polls-maps-check (README.md, "The polls run"): under cookie sign-in, polls-check.sh's
// before-window check of the question maps a signed-in person reads, which the header steps'
// SQL counts do not show. It proves first that the stack's Dispatch takes no identity header,
// then signs person-seed in and reads, as that person, the question map of every id of the poll
// fixtures and of the page graph's sources, refusing the step before its window, naming the id,
// where one answers other than the seed recorded.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"

	"golang.org/x/sync/errgroup"
)

// pollsMapQuestions is what a poll fixture's question map must hold.
type pollsMapQuestions int

const (
	pollsMapAnyQuestions pollsMapQuestions = iota
	pollsMapSomeQuestion
	pollsMapNoQuestion
)

// pollsMapClasses are the six question-map placeholders of polls-seed.json, each with the source
// kind its ids are read as and what each id's map must hold: a document with blocks, and a copy
// of one, names at least one question, and a plain document none.
var pollsMapClasses = []struct {
	placeholder, kind string
	questions         pollsMapQuestions
}{
	{"qmap_doc_blocks", "artifact", pollsMapSomeQuestion},
	{"qmap_doc_copies", "artifact", pollsMapSomeQuestion},
	{"qmap_doc_plain", "artifact", pollsMapNoQuestion},
	{"qmap_comment", "comment", pollsMapAnyQuestions},
	{"qmap_ask", "ask", pollsMapAnyQuestions},
	{"qmap_message", "message", pollsMapAnyQuestions},
}

// pollsMapRead is one question map polls-maps-check reads: what it names in a refusal, the
// source kind and real id it reads, what its questions must hold, and, for a page source, the
// real id of the document its answer must name ("" for none to check).
type pollsMapRead struct {
	what, kind, id string
	questions      pollsMapQuestions
	document       string
}

func runPollsMapsCheck(args []string) error {
	fs := flag.NewFlagSet("polls-maps-check", flag.ExitOnError)
	var ef endpointFlags
	ef.register(fs)
	pollsSeedPath := fs.String("polls-seed", "", "polls-seed.json path (default $LOADTEST_ROOT/polls-seed.json)")
	out := fs.String("out", "", "the step's directory, where its sign-in is recorded in signins.json (required)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *out == "" {
		return fmt.Errorf("-out is required: the step's directory, where signins.json records the sign-in")
	}
	if *pollsSeedPath == "" {
		*pollsSeedPath = filepath.Join(loadtestRoot(), "polls-seed.json")
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	signin, err := readSignInMode(ep.stack, ef.allowForeign)
	if err != nil {
		return err
	}
	if signin != signInCookie {
		return fmt.Errorf("stack.json's signin is %s: polls-maps-check reads the maps as a person signed in by cookie, so it runs on a stack started with LOADTEST_SIGNIN=%s alone", signin, signInCookie)
	}
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	ps, err := readPollsSeed(*pollsSeedPath)
	if err != nil {
		return err
	}
	summary, err := pollsMapsCheck(ctx, newAPI(ep.dispatch, ep.token, 2*pollsWorkers), ps, *out)
	if err != nil {
		return err
	}
	fmt.Println(summary)
	return nil
}

// pollsMapsCheck is polls-maps-check against a's Dispatch with the seed ps, recording its
// sign-in in dir's signins.json, and returns its one-line summary. It refuses, naming why: a GET
// /auth/whoami that names person-seed in the identity header alone answered other than 401; a
// sign-in of person-seed that fails (signIn); and, read as that person, a question map of an id
// of the six placeholders or of a page source that answers other than 200, a document with
// blocks or a copy that names no question, a plain document that names one, and a page source
// that names another document than map-page-seed.json binds it to.
func pollsMapsCheck(ctx context.Context, a *api, ps *pollsSeed, dir string) (string, error) {
	if err := refuseHeaderIdentity(ctx, a); err != nil {
		return "", err
	}
	graph, err := parsePageGraph(pageGraphJSON)
	if err != nil {
		return "", err
	}
	if ps.Page == nil {
		return "", fmt.Errorf("polls-seed.json has no page key: reseed with stack.sh seed --force --polls")
	}
	if err := ps.Page.check(graph, pageGraphJSON); err != nil {
		return "", err
	}
	var reads []pollsMapRead
	counts := make([]string, 0, len(pollsMapClasses)+1)
	for _, class := range pollsMapClasses {
		ids := pollsSourceOf(class.placeholder).values(ps)
		if len(ids) == 0 {
			return "", fmt.Errorf("polls-seed.json lists no %s", class.placeholder)
		}
		for _, id := range ids {
			reads = append(reads, pollsMapRead{what: class.placeholder, kind: class.kind, id: id, questions: class.questions})
		}
		counts = append(counts, fmt.Sprintf("%s %d", class.placeholder, len(ids)))
	}
	sources := 0
	for _, w := range graph.Writes {
		if w.Binds == nil {
			continue
		}
		sources++
		reads = append(reads, pollsMapRead{what: "page source " + w.ID, kind: w.Kind, id: ps.Page.IDs[w.ID],
			document: w.Binds.Document})
	}
	counts = append(counts, fmt.Sprintf("page sources %d", sources))

	people, recs, err := signInPeople(ctx, a, []string{seedPerson})
	if err != nil {
		return "", err
	}
	if err := recordSignIns(dir, recs); err != nil {
		return "", err
	}
	a.people = people

	var read atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(pollsWorkers)
	for _, r := range reads {
		g.Go(func() error {
			if err := checkPollsMap(gctx, a, r, ps.Page.IDs); err != nil {
				return err
			}
			read.Add(1)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return "", err
	}
	return fmt.Sprintf("polls-maps-check: ok: GET /auth/whoami with the identity header alone answered 401; signed in %s; %d question maps read as that person (%s)",
		recs[0].Login, read.Load(), strings.Join(counts, ", ")), nil
}

// refuseHeaderIdentity refuses a Dispatch whose GET /auth/whoami answers other than 401 to a
// request that names person-seed in the identity header and carries no cookie: one that takes
// the header admits people no sign-in admitted.
func refuseHeaderIdentity(ctx context.Context, a *api) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/auth/whoami", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Dispatch-User", seedPerson)
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("GET /auth/whoami with X-Dispatch-User %s and no cookie: %w", seedPerson, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("GET /auth/whoami with X-Dispatch-User %s and no cookie answered %d %s, want 401: the stack's Dispatch takes the identity header, so its people are not cookie-signed",
			seedPerson, resp.StatusCode, trunc(body))
	}
	return nil
}

// checkPollsMap reads r's question map as person-seed and refuses an answer other than r says,
// naming r; ids maps a page source's bound document to its real id.
func checkPollsMap(ctx context.Context, a *api, r pollsMapRead, ids map[string]string) error {
	path := "/api/v1/references/questions?kind=" + r.kind + "&id=" + url.QueryEscape(r.id)
	res := a.callRetry(ctx, http.MethodGet, path, who{person: seedPerson}, nil)
	if !res.ok() {
		return fmt.Errorf("%s %s: GET %s as %s answered %d %s %v, want 200", r.what, r.id, path, signInLogin(seedPerson), res.status, trunc(res.body), res.err)
	}
	var qm pollsQuestionMapAnswer
	if err := json.Unmarshal(res.body, &qm); err != nil {
		return fmt.Errorf("%s %s: decode its question map: %w", r.what, r.id, err)
	}
	switch {
	case r.questions == pollsMapSomeQuestion && len(qm.Questions) == 0:
		return fmt.Errorf("%s %s: its question map names no question, and the seed gave it at least one", r.what, r.id)
	case r.questions == pollsMapNoQuestion && len(qm.Questions) > 0:
		return fmt.Errorf("%s %s: its question map names %d questions, and the seed gave it none", r.what, r.id, len(qm.Questions))
	case r.document != "" && qm.Document != ids[r.document]:
		return fmt.Errorf("%s %s: its question map names document %q, want %s (%s), the document map-page-seed.json binds it to", r.what, r.id, qm.Document, r.document, ids[r.document])
	}
	return nil
}
