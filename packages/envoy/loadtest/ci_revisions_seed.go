package main

// loadgen ci-revisions-seed fills the copy's copy of intake's CI record for every head of
// seeded-heads.json, so each results read of the run finds its head there. It goes through
// Dispatch's own reader: it declares the revisions stream and Dispatch's durable from production's
// row (ciRevisionsStore), publishes each head's revision on its head's subject, holding the check
// runs the GitHub fake answers for that head and no status, waits until Dispatch's durable has
// acknowledged every one, and then reads the results of a sample of the heads' issues, which must
// answer from the copy. It reads and writes no table of the server's own.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/loadtest/signin"
	"github.com/sjawhar/envoy/topology"
)

// ciSeedOptions are the copy's own settings of the revisions stream, and how long the seed waits
// for Dispatch's durable to take every revision.
type ciSeedOptions struct {
	Replicas int
	MaxBytes int64
	Wait     time.Duration
}

// ciSeedResult is what the seed did: the revisions it published, the stream sequence of the last,
// and how long the publish and the wait for Dispatch's durable took.
type ciSeedResult struct {
	Published     int     `json:"published"`
	LastSequence  uint64  `json:"last_sequence"`
	PublishSecond float64 `json:"publish_seconds"`
	AppliedSecond float64 `json:"applied_seconds"`
	ReadBack      int     `json:"read_back_answers"`
}

// ciReadFailedCase is the case a results read gives a check at a head the copy holds no revision
// of (the results read's ciCaseReadFailed).
const ciReadFailedCase = "read_failed"

// ciRevisionsStore is the copy's revisions stream and Dispatch's durable: production's row
// (topology.Declared, which production's topology apply makes them from), with the copy's replica
// count and byte limit. Production's limit is sized for production's hub and is above a copy's
// whole file store, and a one-server NATS cannot hold three replicas.
func ciRevisionsStore(replicas int, maxBytes int64) (topology.Store, error) {
	if replicas < 1 || maxBytes <= 0 {
		return topology.Store{}, fmt.Errorf("the copy's revisions stream needs replicas of at least 1 and a byte limit above 0, not %d and %d", replicas, maxBytes)
	}
	for _, store := range topology.Declared() {
		if store.Stream == nil || store.Stream.Name != cievidence.RevisionsStream {
			continue
		}
		store.Stream.Replicas = replicas
		store.Stream.MaxBytes = maxBytes
		for i := range store.Consumers {
			store.Consumers[i].Config.Replicas = replicas
		}
		return store, nil
	}
	return topology.Store{}, fmt.Errorf("topology.Declared holds no stream %s", cievidence.RevisionsStream)
}

// ciHeadRevision is the revision the seed publishes for head: its first, settled and complete,
// holding the runs the fake answers for it and no commit status, which the fake answers none of.
func ciHeadRevision(head prHead, sample *githubfake.Sample) (cievidence.Revision, error) {
	owner, repo, ok := strings.Cut(head.Repo, "/")
	if !ok {
		return cievidence.Revision{}, fmt.Errorf("head %s#%d: the repository is not owner/name", head.Repo, head.Number)
	}
	runs := sample.HeadCheckRuns(head.Repo, head.SHA)
	record := cievidence.Record{
		Head:      cievidence.Head{Owner: owner, Repo: repo, SHA: head.SHA},
		CheckRuns: make([]cievidence.CheckRun, 0, len(runs)),
		Statuses:  []cievidence.Status{},
	}
	for _, run := range runs {
		record.CheckRuns = append(record.CheckRuns, cievidence.CheckRun{
			ID: run.ID, AppID: run.AppID, AppSlug: run.AppSlug, Name: run.Name,
			Status: cievidence.RunStatus(run.Status), Conclusion: cievidence.Conclusion(run.Conclusion),
			StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, URL: run.URL, CheckSuiteID: run.CheckSuiteID,
			Output: cievidence.CutOutput(run.Title, run.Summary),
		})
	}
	return cievidence.Revision{Seq: 1, LowestSeq: 1, Settled: true, Complete: true, Record: record}, nil
}

// seedCIRevisions declares the copy's revisions stream and Dispatch's durable (ciRevisionsStore),
// publishes each head's revision with a message id of its subject, so a second seed is taken as a
// duplicate, and waits until Dispatch's durable has acknowledged every revision.
func seedCIRevisions(ctx context.Context, conn *natsgo.Conn, heads []prHead, sample *githubfake.Sample, opts ciSeedOptions) (ciSeedResult, error) {
	var result ciSeedResult
	store, err := ciRevisionsStore(opts.Replicas, opts.MaxBytes)
	if err != nil {
		return result, err
	}
	if _, err := reconcile.Apply(ctx, conn, []topology.Store{store}, reconcile.FixedNames); err != nil {
		return result, fmt.Errorf("declare %s and its durable %s: %w", cievidence.RevisionsStream, cievidence.DispatchDurable, err)
	}
	js, err := conn.JetStream()
	if err != nil {
		return result, err
	}
	start := time.Now()
	var acks []natsgo.PubAckFuture
	for _, head := range heads {
		rev, err := ciHeadRevision(head, sample)
		if err != nil {
			return result, err
		}
		data, err := cievidence.EncodeRevision(rev)
		if err != nil {
			return result, err
		}
		subject := cievidence.HeadSubject(rev.Head())
		ack, err := js.PublishAsync(subject, data, natsgo.MsgId(subject+"@1"))
		if err != nil {
			return result, fmt.Errorf("publish the revision of %s: %w", rev.Head(), err)
		}
		acks = append(acks, ack)
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-ctx.Done():
		return result, ctx.Err()
	}
	for _, ack := range acks {
		select {
		case got := <-ack.Ok():
			result.LastSequence = max(result.LastSequence, got.Sequence)
		case err := <-ack.Err():
			return result, fmt.Errorf("publish a revision on %s: %w", ack.Msg().Subject, err)
		}
	}
	result.Published = len(acks)
	result.PublishSecond = time.Since(start).Seconds()

	deadline := time.Now().Add(opts.Wait)
	for {
		info, err := js.ConsumerInfo(cievidence.RevisionsStream, cievidence.DispatchDurable)
		if err != nil {
			return result, fmt.Errorf("read Dispatch's durable %s: %w", cievidence.DispatchDurable, err)
		}
		if info.AckFloor.Stream >= result.LastSequence && info.NumAckPending == 0 && info.NumPending == 0 {
			break
		}
		if time.Now().After(deadline) {
			return result, fmt.Errorf("the durable %s of Dispatch acknowledged up to stream sequence %d of %d within %s (%d pending, %d unacknowledged): no reader took the revisions, so the server keeps no copy of intake's record",
				cievidence.DispatchDurable, info.AckFloor.Stream, result.LastSequence, opts.Wait, info.NumPending, info.NumAckPending)
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	result.AppliedSecond = time.Since(start).Seconds()
	return result, nil
}

// ciResultsAnswer is the part of GET /api/v1/issues/{key}/results the read-back reads: each check's
// CI answer, its case and the commit it stands at.
type ciResultsAnswer struct {
	Checks []ciResultsCheck `json:"checks"`
}

type ciResultsCheck struct {
	CI *ciResultsCI `json:"ci"`
}

type ciResultsCI struct {
	Case   string `json:"case"`
	Commit string `json:"commit"`
	Detail string `json:"detail"`
}

// ciReadBackVerdict passes when the results reads answered a head the seed published from the copy
// and answered none of them read_failed, the answer of a head the copy holds no revision of; it
// fails when no answer named a published head, which shows nothing of the copy.
func ciReadBackVerdict(published map[string]bool, answers []ciResultsAnswer) error {
	answered := 0
	unread := map[string]bool{}
	for _, a := range answers {
		for _, check := range a.Checks {
			if check.CI == nil || !published[check.CI.Commit] {
				continue
			}
			if check.CI.Case == ciReadFailedCase {
				unread[check.CI.Commit] = true
				continue
			}
			answered++
		}
	}
	if len(unread) > 0 {
		heads := make([]string, 0, len(unread))
		for sha := range unread {
			heads = append(heads, sha)
		}
		sort.Strings(heads)
		return fmt.Errorf("the results read answered %d published heads read_failed, the copy holding no revision of them: %s", len(heads), strings.Join(heads, ", "))
	}
	if answered == 0 {
		return fmt.Errorf("none of %d results reads named a head the seed published, so they show nothing of the copy: read the issues of heads whose checks carry ci_check", len(answers))
	}
	return nil
}

// ciReadBack reads the results of up to limit issues of heads, the seeded ones first, and judges
// them (ciReadBackVerdict).
func ciReadBack(ctx context.Context, client *http.Client, dispatch, token string, heads []prHead, limit int) (int, error) {
	published := make(map[string]bool, len(heads))
	var issues []string
	seen := map[string]bool{}
	ordered := append([]prHead(nil), heads...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Seeded && !ordered[j].Seeded })
	for _, h := range ordered {
		published[h.SHA] = true
		if h.IssueKey != "" && !seen[h.IssueKey] && len(issues) < limit {
			seen[h.IssueKey] = true
			issues = append(issues, h.IssueKey)
		}
	}
	answers := make([]ciResultsAnswer, 0, len(issues))
	for _, key := range issues {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(dispatch, "/")+"/api/v1/issues/"+url.PathEscape(key)+"/results", nil)
		if err != nil {
			return 0, err
		}
		// Without a token, the read is the person loadgen copy writes the probe projects as.
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		} else if err := setPerson(ctx, req.Header, dispatch, copyDefaultServiceUser, false); err != nil {
			return 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, fmt.Errorf("the results of %s: %w", key, err)
		}
		var a ciResultsAnswer
		err = json.NewDecoder(resp.Body).Decode(&a)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil {
			return 0, fmt.Errorf("the results of %s answered %d (%v)", key, resp.StatusCode, err)
		}
		answers = append(answers, a)
	}
	if err := ciReadBackVerdict(published, answers); err != nil {
		return 0, err
	}
	answered := 0
	for _, a := range answers {
		for _, c := range a.Checks {
			if c.CI != nil && published[c.CI.Commit] {
				answered++
			}
		}
	}
	return answered, nil
}

func runCIRevisionsSeed(args []string) error {
	fs := newCommandFlagSet("ci-revisions-seed", "", "")
	natsURL := fs.String("nats", "", "the copy's NATS URL (required)")
	headsPath := fs.String("heads", "", "seeded-heads.json of loadgen pr-heads: every head of the copy (required)")
	replicas := fs.Int("replicas", 3, "the copy's replicas of the revisions stream and Dispatch's durable: 3 on the cluster copy's three NATS servers, 1 on one")
	maxBytes := fs.Int64("max-bytes", 8<<30, "the copy's byte limit of the revisions stream, below its NATS file store")
	wait := fs.Duration("wait", 30*time.Minute, "how long the seed waits for Dispatch's durable to acknowledge every revision")
	dispatch := fs.String("dispatch", "", "Dispatch's URL, whose results reads of the heads' issues must answer from the copy (required)")
	tokenFile := fs.String("token-file", "", "the file of a Dispatch token the results reads carry; without it they are the person "+copyDefaultServiceUser+"'s (in the X-Dispatch-User header, or signed in with "+signin.IssuerEnv+" set)")
	readBack := fs.Int("read-back", 200, "how many issues of the heads, the seeded ones first, the read-back reads")
	out := fs.String("out", "", "where ci-revisions-seed.json is written (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen ci-revisions-seed -nats <url> -heads seeded-heads.json -dispatch <url> -out <file> [-token-file <file>] [-replicas 3] [-max-bytes N] [-wait 30m] [-read-back 200]")
		_, _ = fmt.Fprintln(fs.Output(), "Declares "+cievidence.RevisionsStream+" and Dispatch's durable from production's row with the copy's replicas")
		_, _ = fmt.Fprintln(fs.Output(), "and byte limit, publishes each head's revision with the check runs the GitHub fake answers, waits until")
		_, _ = fmt.Fprintln(fs.Output(), "Dispatch's durable took every one, and reads the results of a sample of the heads' issues from the copy.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *natsURL == "" || *headsPath == "" || *dispatch == "" || *out == "":
		return errors.New("-nats, -heads, -dispatch and -out are required")
	}
	var heads seededHeads
	b, err := os.ReadFile(*headsPath)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &heads); err != nil {
		return fmt.Errorf("%s is not seeded-heads.json: %w", *headsPath, err)
	}
	token := ""
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return fmt.Errorf("-token-file: %w", err)
		}
		token = strings.TrimSpace(string(b))
	}
	sample, err := githubfake.DefaultSample()
	if err != nil {
		return err
	}
	conn, err := natsgo.Connect(*natsURL, natsgo.Name("loadgen ci-revisions-seed"))
	if err != nil {
		return fmt.Errorf("connect to %s: %w", *natsURL, err)
	}
	defer conn.Close()
	ctx := context.Background()
	lg := newLogger("ci-revisions-seed")
	result, err := seedCIRevisions(ctx, conn, heads.Heads, sample, ciSeedOptions{Replicas: *replicas, MaxBytes: *maxBytes, Wait: *wait})
	if err != nil {
		return err
	}
	lg.Printf("published %d revisions in %.1f s; Dispatch's durable took them all %.1f s after the first publish", result.Published, result.PublishSecond, result.AppliedSecond)
	result.ReadBack, err = ciReadBack(ctx, shortClient, *dispatch, token, heads.Heads, *readBack)
	if err != nil {
		return err
	}
	lg.Printf("the results reads answered %d checks at published heads from the copy", result.ReadBack)
	return writeIndentedJSON(*out, result)
}
