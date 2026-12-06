package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
	"github.com/sjawhar/legion/tools/bazelci/github"
	"github.com/sjawhar/legion/tools/bazelci/s3record"
)

// ciYAML is the one workflow whose runs the upload takes.
const ciYAML = ".github/workflows/ci.yaml"

// The upload of one attempt of a run of ci.yaml (dispatch://INFRA-7803 spec, R3, R4, R5, R7 and
// R20; plan, "The upload job"). It reads the run, the attempt and the artifacts from GitHub's API,
// never from its inputs beyond the run and the attempt, and writes in this order:
//
//  1. a failure entry (bucket.FailureEntry) at ac/<D>, over any object, for each digest D of a test
//     spawn that ended with a status other than a pass on any try of any attempt, a timeout, a pass
//     on a later try and a Playwright row that failed on a try included; a failure in the daily
//     audit mode, whose spawn records no digest, takes each D the index holds for its input key;
//  2. attempt 1 only: each blob a pass entry of step 3 names, created where the bucket holds none,
//     after its bytes were checked against its name, and each one the bucket holds copied onto
//     itself, so the lifecycle rules count its days from now;
//  3. attempt 1 only: each pass entry of a spawn the invocation's compact log records as executed
//     with that digest, as a conditional create (a 412 where any entry is: the expected answer);
//     a run of a branch's own code (a pull request's, a dispatch of another branch than main or a
//     scratch/ one) takes the entries of test actions alone;
//  4. one index row for each executed test spawn with a digest (none of the audit mode);
//  5. the marker uploads/<run>-<attempt>, when nothing was refused.
//
// Each pass entry, blob and row of a pass carries the tag legion-expire=yes, which the bucket's
// lifecycle rules match; a failure entry, its row and the marker carry none. A dispatched run of a
// scratch/ branch writes into the scratch/ namespace; every other run into the shared one. A
// fork's run writes nothing.

// uploadOptions are the upload's flags.
type uploadOptions struct {
	run              int64
	attempt          int
	trigger          string
	bucket           bucketFlags
	deadline         time.Duration
	repository       string
	githubAPI        string
	audience         string
	credentialExpiry string
	retry            bucket.Retry
	writers          int
}

func newUpload(stdout io.Writer) *cobra.Command {
	o := uploadOptions{retry: bucket.UploadRetry}
	cmd := &cobra.Command{
		Use:   "upload",
		Short: "Write one attempt of a ci.yaml run into the remote cache's bucket from its invocation artifacts",
		Long: "Write one attempt of a ci.yaml run into the bucket: its failure records first, then on a first attempt its blobs and pass entries, its index rows and its marker.\n" +
			"GITHUB_TOKEN reads the run, its attempts and its artifacts; AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN, which aws-actions/configure-aws-credentials sets for the writer role, sign the writes, and each request to the bucket is recorded into --request-record.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch {
			case o.run <= 0 || o.attempt < 1:
				return usageError{fmt.Errorf("--run %d and --attempt %d: both start at 1", o.run, o.attempt)}
			case o.trigger != "workflow_run" && o.trigger != "workflow_dispatch":
				return usageError{fmt.Errorf("--trigger %q is neither workflow_run nor workflow_dispatch", o.trigger)}
			case o.bucket.missing() || o.repository == "":
				return usageError{errors.New("--bucket, --region, --request-record and --repository are required")}
			case o.writers < 1:
				return usageError{fmt.Errorf("--writers %d: at least 1", o.writers)}
			}
			return o.upload(cmd.Context(), stdout)
		},
	}
	f := cmd.Flags()
	f.Int64Var(&o.run, "run", 0, "the ci.yaml run's id")
	f.IntVar(&o.attempt, "attempt", 0, "the run's attempt")
	// --trigger is the upload workflow's own event (github.event_name), not a fact of the run it
	// uploads, which the program reads from GitHub's API alone: it decides only what a fork's run
	// gives, success with no write under workflow_run (every fork pull request's run starts an
	// upload) and a refusal under workflow_dispatch (a dispatch names a run, and a fork's is no run
	// the sweep would name), as the plan's "The upload job" gives the two routes.
	f.StringVar(&o.trigger, "trigger", "", "the upload workflow's event: workflow_run (a fork's run is skipped) or workflow_dispatch (a fork's run is refused)")
	o.bucket.register(cmd, "bazel-cache-upload")
	f.DurationVar(&o.deadline, "deadline", 15*time.Minute, "the upload's own time limit: at it the upload fails and names the run")
	f.StringVar(&o.repository, "repository", os.Getenv("GITHUB_REPOSITORY"), "the repository of the run (owner/name)")
	f.StringVar(&o.githubAPI, "github-api", github.DefaultAPI(), "GitHub's REST API")
	// sts.amazonaws.com is the audience configure-aws-credentials asks for and the one the writer
	// role's trust admits (dispatch://INFRA-7803 spec, "The bucket in the owner's AWS account").
	f.StringVar(&o.audience, "id-token-audience", "sts.amazonaws.com", "the audience of the GitHub ID token whose claims the upload prints")
	f.StringVar(&o.credentialExpiry, "credential-expiry", "", "when the AWS credentials expire (configure-aws-credentials' aws-expiration output), which the upload prints")
	f.DurationVar(&o.retry.Initial, "retry-initial", o.retry.Initial, "the wait before a write's second try")
	f.DurationVar(&o.retry.Max, "retry-max", o.retry.Max, "the longest wait between two tries")
	f.DurationVar(&o.retry.TryTimeout, "try-timeout", o.retry.TryTimeout, "the time one try waits for the bucket's answer")
	// 16 requests at once: a full run brings thousands of entries and more blobs (a blob takes a
	// read, then a create or a copy; an entry its create), and one at a time at tens of
	// milliseconds each would pass the 15-minute deadline; S3 takes thousands a second on a
	// prefix, and the job's runner has 4 cores. The downloads of a run's artifacts take the same
	// bound.
	f.IntVar(&o.writers, "writers", 16, "the requests the upload sends the bucket at once, and the artifacts it downloads at once")
	for _, hidden := range []string{"retry-initial", "retry-max", "try-timeout", "writers"} {
		_ = f.MarkHidden(hidden)
	}
	return cmd
}

// scope is what a run's upload takes, and where it writes it.
type scope struct {
	namespace bucket.Namespace
	// every says it takes every first-attempt entry; otherwise the entries of test actions alone.
	every bool
	what  string
}

// classify reads a run's scope from GitHub's record of it (R3).
func classify(run *github.Run) scope {
	switch {
	case run.Event == "merge_group":
		return scope{bucket.Shared, true, "a merge group's run"}
	case run.HeadBranch == "main" && (run.Event == "schedule" || run.Event == "workflow_dispatch" || run.Event == "push"):
		return scope{bucket.Shared, true, "a run on main"}
	case namespaceOf(run.Event, run.HeadBranch) == bucket.Scratch:
		return scope{bucket.Scratch, true, "a drill's dispatched run of a scratch/ branch"}
	}
	return scope{bucket.Shared, false, "a run of a branch's own code"}
}

// namespaceOf is the namespace a run of the event on the branch reads and writes (R3): a drill's
// dispatched run of a scratch/ branch has the scratch/ one, every other run the shared one. The
// upload reads the two from GitHub's record of the run, the daily comparison from its own job.
func namespaceOf(event, branch string) bucket.Namespace {
	if event == "workflow_dispatch" && strings.HasPrefix(branch, "scratch/") {
		return bucket.Scratch
	}
	return bucket.Shared
}

// fork says the run's head repository is another than the repository's own.
func fork(run *github.Run) bool {
	return run.HeadRepository == nil || run.HeadRepository.ID != run.Repository.ID || run.HeadRepository.FullName != run.Repository.FullName
}

// lineLog writes whole lines to out, one writer at a time.
type lineLog struct {
	mu  sync.Mutex
	out io.Writer
}

func (l *lineLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.out, format+"\n", args...)
}

// uploader is one upload's state.
type uploader struct {
	o uploadOptions
	// lineLog's mutex guards problems too.
	lineLog

	gh    *github.Client
	b     bucket.Bucket
	run   *github.Run
	att   *github.Run
	scope scope
	now   time.Time
	work  string

	problems []string
	missing  []string

	failures, blobsWritten, blobsFound, passes, existed, refused, rows atomic.Int64
}

func (u *uploader) problem(format string, args ...any) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.problems = append(u.problems, fmt.Sprintf(format, args...))
}

// bucketError is a write or read the bucket did not answer within the deadline, or refused.
type bucketError struct{ err error }

func (e bucketError) Error() string { return e.err.Error() }

func (e bucketError) Unwrap() error { return e.err }

// bucketFlags say which bucket a command reaches, and where it records each request it sends
// there: the upload's and the daily comparison's flags alike.
type bucketFlags struct {
	name, region, endpoint string
	// record is the directory of the request record, and recordName its file's name there.
	record, recordName string
}

// register adds the flags to cmd; recordName names the command's record file, apart from the
// record of bazel-remote's requests (bazel-s3proxy's) that a job keeps in the same directory.
func (b *bucketFlags) register(cmd *cobra.Command, recordName string) {
	b.recordName = recordName
	f := cmd.Flags()
	f.StringVar(&b.name, "bucket", "", "the bucket")
	f.StringVar(&b.region, "region", os.Getenv("AWS_REGION"), "the bucket's AWS region")
	f.StringVar(&b.endpoint, "endpoint", "", "the base URL of a stand-in of S3 to reach instead of AWS's endpoint of --region")
	f.StringVar(&b.record, "request-record", "", "the directory that keeps the record of every request sent to the bucket, in "+recordName+s3record.FileSuffix+" (tools/bazelci/s3record), made where absent")
	_ = f.MarkHidden("endpoint")
}

// missing says a flag the bucket needs is empty.
func (b *bucketFlags) missing() bool {
	return b.name == "" || b.region == "" || b.record == ""
}

// openBucket is the S3 client of the bucket b names, signed with the credentials
// aws-actions/configure-aws-credentials leaves in the environment for the job's role (the
// writer's for the upload, the reader's for the daily comparison), and the close of its request
// record. The client sends each request through s3record's Transport, which records it where it
// leaves the job, with its method and the bytes of its answer, for the cost reading
// (dispatch://INFRA-7803 spec, R10). It is the one place that builds the bucket's client: the
// upload and the daily comparison reach the bucket through the bucket.Bucket it answers alone.
func openBucket(b bucketFlags) (bucket.Bucket, func() error, error) {
	creds, err := bucket.EnvironmentCredentials()
	if err != nil {
		return nil, nil, err
	}
	rec, err := s3record.Open(b.record, b.recordName)
	if err != nil {
		return nil, nil, err
	}
	// s3record's own upstream: it uses no proxy, so a request leaves the job here and is recorded
	// once, beside bazel-remote's requests that bazel-s3proxy records, and it asks for no
	// compression, so an answer's bytes are the ones S3 sent.
	client := bucket.NewS3(bucket.S3Options{
		Bucket: b.name, Region: b.region, Endpoint: b.endpoint, Credentials: creds,
		HTTPClient: &http.Client{Transport: s3record.Transport(s3record.DefaultUpstream(), rec)},
	})
	return client, rec.Close, nil
}

func (o uploadOptions) upload(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, o.deadline)
	defer cancel()
	u := &uploader{o: o, lineLog: lineLog{out: out}, now: time.Now().UTC().Truncate(time.Millisecond)}
	u.gh = github.NewClient(o.githubAPI, o.repository, os.Getenv("GITHUB_TOKEN"))
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("upload of run %d attempt %d: %s; nothing written", o.run, o.attempt, fmt.Sprintf(format, args...))
	}
	run, err := u.gh.Run(ctx, o.run)
	if errors.Is(err, github.ErrNotFound) {
		return refuse("%s has no run %d", o.repository, o.run)
	}
	if err != nil {
		return refuse("%v", err)
	}
	u.run = run
	if run.Path != ciYAML {
		return refuse("run %d is a run of %s, and the upload takes runs of %s alone", run.ID, run.Path, ciYAML)
	}
	if fork(run) {
		head := "none"
		if run.HeadRepository != nil {
			head = run.HeadRepository.FullName
		}
		what := fmt.Sprintf("run %d is a fork's run (head repository %s)", run.ID, head)
		if o.trigger == "workflow_run" {
			u.logf("%s: nothing to upload", what)
			return nil
		}
		return refuse("%s", what)
	}
	att, err := u.gh.Attempt(ctx, o.run, o.attempt)
	if errors.Is(err, github.ErrNotFound) {
		return refuse("run %d has no attempt %d", o.run, o.attempt)
	}
	if err != nil {
		return refuse("%v", err)
	}
	if att.Status != "completed" {
		return refuse("attempt %d of run %d is %s, not completed", o.attempt, o.run, att.Status)
	}
	u.att = att
	u.scope = classify(run)
	takes := "takes every first-attempt entry"
	switch {
	case o.attempt > 1:
		takes = fmt.Sprintf("takes failures only, since attempt %d is no first attempt", o.attempt)
	case !u.scope.every:
		takes = "takes test entries only"
	}
	u.logf("upload of run %d attempt %d: %s on %s at %s, ended %s (%s); namespace %s; %s", run.ID, o.attempt, run.Event, run.HeadBranch, run.HeadSHA, att.Conclusion, u.scope.what, u.scope.namespace, takes)

	list, err := u.gh.Artifacts(ctx, o.run)
	if err != nil {
		return refuse("%v", err)
	}
	sel := selectAttempt(list, run.ID, o.attempt, att.RunStartedAt, att.UpdatedAt)
	u.problems = sel.problems
	if len(sel.pairs) == 0 && len(sel.problems) == 0 {
		if sel.any {
			u.logf("no invocation artifacts of attempt %d: nothing written", o.attempt)
		} else {
			u.logf("no invocation artifacts: nothing written")
		}
		return nil
	}
	u.printCredentials(ctx)

	b, closeRecord, err := openBucket(o.bucket)
	if err != nil {
		return refuse("%v", err)
	}
	retry := o.retry
	retry.Log = u.logf
	u.b = bucket.WithRetry(b, retry)
	if u.work, err = os.MkdirTemp("", "bazel-cache-upload-"); err != nil {
		return errors.Join(err, closeRecord())
	}
	err = u.write(ctx, sel.pairs)
	err = errors.Join(err, os.RemoveAll(u.work), closeRecord())
	var unanswered bucketError
	if errors.As(err, &unanswered) {
		return fmt.Errorf("upload of run %d attempt %d did not reach the bucket: %w", o.run, o.attempt, err)
	}
	if err != nil {
		return fmt.Errorf("upload of run %d attempt %d: %w", o.run, o.attempt, err)
	}
	u.logf("upload of run %d attempt %d: %d failure records, %d blobs written and %d found, %d pass entries written, %d entries that existed, %d refused, %d index rows",
		o.run, o.attempt, u.failures.Load(), u.blobsWritten.Load(), u.blobsFound.Load(), u.passes.Load(), u.existed.Load(), u.refused.Load(), u.rows.Load())
	if len(u.problems) > 0 {
		// The artifacts are downloaded and read at once, so the problems come in no set order.
		slices.Sort(u.problems)
		return fmt.Errorf("upload of run %d attempt %d refused what it cannot trust, and wrote no marker:\n  %s", o.run, o.attempt, strings.Join(u.problems, "\n  "))
	}
	return nil
}

// invocationFacts is one pair whose results artifact validated.
type invocationFacts struct {
	pair  pair
	facts *facts
	// payload is the extracted cache artifact; empty where it has none the upload takes.
	payload payload
}

// write downloads and reads the selected pairs and writes the bucket in the order of the
// package's comment.
func (u *uploader) write(ctx context.Context, pairs []pair) error {
	read := make([]*invocationFacts, len(pairs))
	for i, p := range pairs {
		read[i] = &invocationFacts{pair: p}
	}
	err := parallel(ctx, u.o.writers, read, func(ctx context.Context, inv *invocationFacts) error {
		var err error
		inv.facts, err = u.readResults(ctx, inv.pair)
		return err
	})
	if err != nil {
		return err
	}
	var invocations []*invocationFacts
	for _, inv := range read {
		if inv.facts != nil {
			invocations = append(invocations, inv)
		}
	}
	failed, err := u.writeFailures(ctx, invocations)
	if err != nil {
		return err
	}
	if u.o.attempt == 1 {
		if err := u.readPayloads(ctx, invocations); err != nil {
			return err
		}
		entries, err := u.prepare(ctx, invocations, failed)
		if err != nil {
			return err
		}
		if err := u.writeBlobs(ctx, entries); err != nil {
			return err
		}
		if err := u.writePasses(ctx, entries); err != nil {
			return err
		}
	}
	if err := u.writeRows(ctx, invocations); err != nil {
		return err
	}
	if len(u.missing) > 0 {
		if len(u.missing) == len(invocations) {
			u.logf("failure records complete; source cache payload missing; no pass entries uploaded")
		} else {
			u.logf("failure records complete; source cache payload missing for %s; no pass entries of them uploaded", strings.Join(u.missing, ", "))
		}
	}
	if len(u.problems) > 0 {
		return nil
	}
	marker, err := json.Marshal(map[string]any{
		"schema_version": 1, "run": u.o.run, "attempt": u.o.attempt, "namespace": u.scope.namespace.String(),
		"failures": u.failures.Load(), "passes": u.passes.Load(), "blobs_written": u.blobsWritten.Load(), "rows": u.rows.Load(),
	})
	if err != nil {
		return err
	}
	return u.bucketCall(u.b.Put(ctx, u.scope.namespace.Marker(u.o.run, u.o.attempt), bucket.Bytes(append(marker, '\n')), u.meta(bucket.KindMarker, false)))
}

// bucketCall marks a bucket's error as one, for the upload's message.
func (u *uploader) bucketCall(err error) error {
	if err == nil {
		return nil
	}
	return bucketError{err}
}

func (u *uploader) meta(kind bucket.Kind, expire bool) bucket.Meta {
	return bucket.Meta{Kind: kind, Run: u.o.run, Attempt: u.o.attempt, Expire: expire}
}

// readResults downloads and validates a pair's results artifact, whose origin must be the
// selected run and attempt as GitHub's API names them. It answers nil, with a problem, for one
// it cannot trust.
func (u *uploader) readResults(ctx context.Context, p pair) (*facts, error) {
	dir := filepath.Join(u.work, p.results.Name)
	archive := dir + ".zip"
	if err := u.gh.Download(ctx, p.results.Artifact, archive); err != nil {
		return nil, err
	}
	_, err := extract(archive, dir, extraction{})
	if rerr := os.Remove(archive); rerr != nil {
		return nil, rerr
	}
	if err != nil {
		u.problem("the results artifact %s (%d): %v", p.results.Name, p.results.ID, err)
		return nil, nil
	}
	a, err := bep.ReadArtifact(dir)
	if err != nil {
		u.problem("the results artifact %s (%d) does not validate: %v", p.results.Name, p.results.ID, err)
		return nil, nil
	}
	if o := a.Manifest.Origin; o.RunID != u.run.ID || o.Attempt != u.o.attempt || o.Repository != u.run.Repository.FullName {
		u.problem("the results artifact %s (%d) names run %d attempt %d of %s, and GitHub lists it for run %d attempt %d of %s", p.results.Name, p.results.ID, o.RunID, o.Attempt, o.Repository, u.run.ID, u.o.attempt, u.run.Repository.FullName)
		return nil, nil
	}
	return analyze(a), nil
}

// failure is one digest's failure record and why.
type failure struct {
	exitCode int32
	where    []string
}

// writeFailures writes step 1, and answers the digests it recorded.
func (u *uploader) writeFailures(ctx context.Context, invocations []*invocationFacts) (map[string]*failure, error) {
	ns := u.scope.namespace
	failed := map[string]*failure{}
	add := func(digest string, g *testGroup, how string) {
		f := failed[digest]
		if f == nil {
			f = &failure{exitCode: g.exitCode}
			failed[digest] = f
		}
		f.where = append(f.where, fmt.Sprintf("%s%s: %s", g.describe(), how, strings.Join(g.why, "; ")))
	}
	for _, inv := range invocations {
		for _, g := range inv.facts.tests {
			switch {
			case !g.failed:
			case g.digest != nil:
				add(g.digest.Hash, g, "")
			case g.keyErr != nil:
				u.logf("the audit-mode failure of %s has no input key, so no digest: %v", g.describe(), g.keyErr)
			default:
				list, err := u.b.List(ctx, ns.IndexKey(g.key))
				if err != nil {
					return nil, u.bucketCall(err)
				}
				digests := map[string]bool{}
				for _, a := range list {
					if d, _, ok := strings.Cut(strings.TrimPrefix(a.Name, ns.IndexKey(g.key)), "/"); ok {
						digests[d] = true
					}
				}
				if len(digests) == 0 {
					u.logf("the audit-mode failure of %s matches no index row of its input key %s: no failure recorded", g.describe(), g.key)
				}
				for d := range digests {
					add(d, g, " in the audit mode, by its input key "+g.key)
				}
			}
		}
	}
	err := parallel(ctx, u.o.writers, slices.Sorted(maps.Keys(failed)), func(ctx context.Context, d string) error {
		f := failed[d]
		if err := u.b.Put(ctx, ns.AC(d), bucket.Bytes(bucket.FailureEntry(f.exitCode)), u.meta(bucket.KindFailure, false)); err != nil {
			return u.bucketCall(err)
		}
		u.failures.Add(1)
		u.logf("failure %s: %s", ns.AC(d), strings.Join(f.where, "; "))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return failed, nil
}

// readPayloads downloads and extracts the cache artifact of each pair whose results validated,
// after checking its invocation-id.txt against the results' Bazel UUID, and refuses every blob of
// a run whose blobs pass maxRunBlobBytes. Each archive is removed once it is extracted, so the
// runner's disk holds no archive beside its payload.
func (u *uploader) readPayloads(ctx context.Context, invocations []*invocationFacts) error {
	terminal := u.att.Conclusion == "failure" || u.att.Conclusion == "cancelled" || u.att.Conclusion == "timed_out"
	// download is one cache artifact's archive and the bytes of blobs its headers give.
	type download struct {
		inv     *invocationFacts
		archive string
		blobs   uint64
	}
	var downloads []*download
	for _, inv := range invocations {
		if inv.pair.cache == nil {
			name := github.CachePrefix + inv.pair.results.Suffix
			if terminal {
				u.missing = append(u.missing, name)
			} else {
				u.problem("the results artifact %s has no cache artifact %s, and attempt %d ended %s: no pass of it is uploaded", inv.pair.results.Name, name, u.o.attempt, u.att.Conclusion)
			}
			continue
		}
		downloads = append(downloads, &download{inv: inv})
	}
	err := parallel(ctx, u.o.writers, downloads, func(ctx context.Context, d *download) error {
		c := d.inv.pair.cache
		archive := filepath.Join(u.work, c.Name+".zip")
		if err := u.gh.Download(ctx, c.Artifact, archive); err != nil {
			return err
		}
		n, err := casBytes(archive)
		if err != nil {
			u.problem("the cache artifact %s (%d): %v", c.Name, c.ID, err)
			return os.Remove(archive)
		}
		d.archive, d.blobs = archive, n
		return nil
	})
	if err != nil {
		return err
	}
	var total uint64
	for _, d := range downloads {
		total += d.blobs
	}
	if total > maxRunBlobBytes {
		u.logf("refused every blob and pass entry of the run: its cache artifacts hold %d bytes of blobs, over the %d a run may bring", total, uint64(maxRunBlobBytes))
		u.refused.Add(1)
		return nil
	}
	for _, d := range downloads {
		if d.archive == "" {
			continue
		}
		inv, c := d.inv, d.inv.pair.cache
		dir := filepath.Join(u.work, c.Name)
		skipped, err := extract(d.archive, dir, extraction{skip: func(name string, size uint64) string {
			switch {
			case !strings.HasPrefix(name, "bazel-new/ac/") && !strings.HasPrefix(name, "bazel-new/cas/") && name != "invocation-id.txt":
				return "ignored " + name
			case size > maxBlobBytes:
				return fmt.Sprintf("refused the blob %s: %d bytes, over the %d one blob may hold", filepath.Base(name), size, maxBlobBytes)
			}
			return ""
		}})
		if rerr := os.Remove(d.archive); rerr != nil {
			return rerr
		}
		if err != nil {
			u.problem("the cache artifact %s (%d): %v", c.Name, c.ID, err)
			continue
		}
		for _, why := range skipped {
			if strings.HasPrefix(why, "refused") {
				u.logf("%s in %s", why, c.Name)
			}
		}
		id, err := os.ReadFile(filepath.Join(dir, "invocation-id.txt"))
		want := inv.facts.artifact.Manifest.Origin.BazelUUID
		if err != nil || string(id) != want+"\n" {
			u.problem("the cache artifact %s names the invocation %s, and its results artifact %s is the invocation %s: no pass of it is uploaded", c.Name, strings.TrimSpace(string(id)), inv.pair.results.Name, want)
			continue
		}
		inv.payload = payload{dir: dir}
	}
	return nil
}

// blob is one blob a pass entry names: its digest and, where the payload holds it with the bytes
// its name says, its file.
type blob struct {
	digest bucket.Digest
	path   string
	// written says the bucket holds it now; why says why not.
	ok  bool
	why string
}

// entry is one pass entry the upload may write.
type entry struct {
	digest   string
	file     string
	label    string
	mnemonic string
	blobs    []*blob
	refusal  string
}

func (e *entry) refuse(u *uploader, why string) {
	if e.refusal != "" {
		return
	}
	e.refusal = why
	u.refused.Add(1)
	u.logf("refused %s of %s (%s): %s", u.scope.namespace.AC(e.digest), e.label, e.mnemonic, why)
}

// testEntry says why an entry is no test action's (R3's rule for a run of a branch's own code):
// its spawn must be a TestRunner spawn and each output it names one of that spawn's outputs under
// a testlogs directory (test.xml, the undeclared outputs and their manifest; test.log is the
// entry's standard output).
//
// Why both, where the spec's words ("action results whose output files are a test action's
// outputs") name the outputs alone: the outputs' shape is what Bazel itself checks (it refuses an
// entry that lacks the action's declared outputs, so a test-shaped entry cannot stand in for a
// link), and the spawn's mnemonic, from the same invocation's compact log, also keeps out a
// test-shaped entry planted under a build action's digest, which Bazel would refuse but which the
// upload need not carry at all.
func testEntry(s *execlog.Spawn, a *bucket.ActionResult) string {
	if s.Mnemonic != execlog.TestRunnerMnemonic {
		return fmt.Sprintf("a run of a branch's own code uploads the entries of test actions alone, and this is a %s action's", s.Mnemonic)
	}
	outputs := map[string]bool{}
	for _, o := range s.Outputs {
		outputs[o] = true
	}
	for _, p := range a.Paths() {
		parts := strings.Split(p, "/")
		if len(parts) < 4 || parts[0] != "bazel-out" || parts[2] != "testlogs" || !outputs[p] {
			return fmt.Sprintf("a run of a branch's own code uploads the entries of test actions alone, and the entry's output %s is no test output of its spawn", p)
		}
	}
	return ""
}

// prepare reads each candidate pass entry of the payloads and the blobs it names, checks each
// blob the payload holds against its name, and answers the entries, refused ones marked.
func (u *uploader) prepare(ctx context.Context, invocations []*invocationFacts, failed map[string]*failure) ([]*entry, error) {
	var entries []*entry
	seen := map[string]bool{}
	checked := map[string]string{}
	for _, inv := range invocations {
		if inv.payload.dir == "" {
			continue
		}
		var spawns []*execlog.Spawn
		for _, g := range inv.facts.tests {
			if !g.failed && g.digest != nil {
				spawns = append(spawns, g.tries[len(g.tries)-1])
			}
		}
		spawns = append(spawns, inv.facts.passes...)
		for _, s := range spawns {
			d := s.Digest.Hash
			if failed[d] != nil || seen[d] {
				continue
			}
			seen[d] = true
			file, err := inv.payload.path("ac", d)
			if err != nil {
				continue
			}
			e := &entry{digest: d, file: file, label: s.TargetLabel, mnemonic: s.Mnemonic}
			data, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			a, err := bucket.ParseActionResult(data)
			if err != nil {
				e.refuse(u, fmt.Sprintf("its entry is no ActionResult: %v", err))
				entries = append(entries, e)
				continue
			}
			if a.ExitCode != 0 {
				continue
			}
			entries = append(entries, e)
			if !u.scope.every {
				if why := testEntry(s, a); why != "" {
					e.refuse(u, why)
					continue
				}
			}
			if err := u.blobsOf(ctx, e, a, inv.payload, checked); err != nil {
				return nil, err
			}
		}
	}
	return entries, nil
}

// blobsOf lists the blobs an entry names, each output directory's files among them, and refuses
// the entry for a blob it cannot trust.
func (u *uploader) blobsOf(ctx context.Context, e *entry, a *bucket.ActionResult, p payload, checked map[string]string) error {
	var digests []bucket.Digest
	for _, f := range a.Files {
		if !f.Inline {
			digests = append(digests, f.Digest)
		}
	}
	for _, d := range []*bucket.Digest{a.StdoutDigest, a.StderrDigest} {
		if d != nil {
			digests = append(digests, *d)
		}
	}
	for _, dir := range a.Directories {
		digests = append(digests, dir.TreeDigest)
		if dir.RootDigest != nil {
			digests = append(digests, *dir.RootDigest)
		}
		var tree []byte
		if file, err := p.path("cas", dir.TreeDigest.Hash); err == nil {
			if why := verify(file, dir.TreeDigest, checked); why != "" {
				e.refuse(u, why)
				return nil
			}
			if tree, err = os.ReadFile(file); err != nil {
				return err
			}
		} else {
			tree, err = u.b.Read(ctx, u.scope.namespace.CAS(dir.TreeDigest.Hash))
			if errors.Is(err, bucket.ErrNotExist) {
				e.refuse(u, fmt.Sprintf("it names the tree %s of %s, which neither the cache artifact nor the bucket holds", dir.TreeDigest.Hash, dir.Path))
				return nil
			}
			if err != nil {
				return u.bucketCall(err)
			}
		}
		files, err := bucket.TreeFiles(tree)
		if err != nil {
			e.refuse(u, fmt.Sprintf("its tree %s of %s: %v", dir.TreeDigest.Hash, dir.Path, err))
			return nil
		}
		digests = append(digests, files...)
	}
	for _, d := range digests {
		// The Remote Execution API takes the empty blob to exist in every CAS: an entry may name
		// it, and no store need hold it.
		if d.Hash == execlog.EmptySHA256 && d.SizeBytes == 0 {
			continue
		}
		if d.SizeBytes > maxBlobBytes {
			e.refuse(u, fmt.Sprintf("it names the blob %s of %d bytes, over the %d one blob may hold", d.Hash, d.SizeBytes, maxBlobBytes))
			return nil
		}
		b := &blob{digest: d}
		if file, err := p.path("cas", d.Hash); err == nil {
			if why := verify(file, d, checked); why != "" {
				e.refuse(u, why)
				return nil
			}
			b.path = file
		}
		e.blobs = append(e.blobs, b)
	}
	return nil
}

// verify says why the payload's file is not the blob d: another size, or bytes whose SHA-256 is
// not its name. checked keeps each file's answer.
func verify(file string, d bucket.Digest, checked map[string]string) string {
	if why, ok := checked[file]; ok {
		return why
	}
	why := ""
	switch sum, n, err := bep.FileDigest(file); {
	case err != nil:
		why = fmt.Sprintf("its blob %s cannot be read: %v", d.Hash, err)
	case sum != d.Hash || n != d.SizeBytes:
		why = fmt.Sprintf("the blob %s in the cache artifact holds %d bytes whose SHA-256 is %s, and the entry names %d bytes", d.Hash, n, sum, d.SizeBytes)
	}
	checked[file] = why
	return why
}

// parallel calls fn for each item with at most n calls at once, and answers the first error,
// after which it starts no more.
func parallel[T any](ctx context.Context, n int, items []T, fn func(context.Context, T) error) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(n)
	for _, item := range items {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error { return fn(ctx, item) })
	}
	return g.Wait()
}

// writeBlobs writes step 2: each blob of an entry not refused, once.
func (u *uploader) writeBlobs(ctx context.Context, entries []*entry) error {
	byHash := map[string]*blob{}
	var blobs []*blob
	for _, e := range entries {
		if e.refusal != "" {
			continue
		}
		for i, b := range e.blobs {
			if have, ok := byHash[b.digest.Hash]; ok {
				if have.path == "" {
					have.path = b.path
				}
				e.blobs[i] = have
				continue
			}
			byHash[b.digest.Hash] = b
			blobs = append(blobs, b)
		}
	}
	ns := u.scope.namespace
	err := parallel(ctx, u.o.writers, blobs, func(ctx context.Context, b *blob) error {
		name := ns.CAS(b.digest.Hash)
		a, err := u.b.Attrs(ctx, name)
		if err == nil {
			// A blob the lifecycle rules delete between the read and the copy is gone: it is
			// written again from the payload below, as one the bucket never held.
			if err = u.refresh(ctx, a); err == nil {
				b.ok = true
				u.blobsFound.Add(1)
				return nil
			}
		}
		switch {
		case !errors.Is(err, bucket.ErrNotExist):
			return u.bucketCall(err)
		case b.path == "":
			b.why = fmt.Sprintf("it names the blob %s, which neither the cache artifact nor the bucket holds", b.digest.Hash)
			return nil
		}
		err = u.b.Create(ctx, name, bucket.File(b.path), u.meta(bucket.KindBlob, true))
		switch {
		case err == nil:
			b.ok = true
			u.blobsWritten.Add(1)
			return nil
		case errors.Is(err, bucket.ErrExists):
			// Another upload created it after this one's read, so after this upload began: the
			// rules count its days from then, and it needs no copy.
			b.ok = true
			u.blobsFound.Add(1)
			return nil
		}
		return u.bucketCall(err)
	})
	if err != nil {
		return err
	}
	for _, e := range entries {
		for _, b := range e.blobs {
			if !b.ok && e.refusal == "" {
				e.refuse(u, b.why)
			}
		}
	}
	return nil
}

// refresh copies a blob the bucket holds onto itself, whose attributes a are as the upload read
// them, so the lifecycle rules count its days from now and it outlives the pass entry that names
// it: the rules count from an object's creation, and the copy is a new object. A blob written
// since the upload began needs no copy.
func (u *uploader) refresh(ctx context.Context, a bucket.Attrs) error {
	if !a.Modified.Before(u.now) {
		return nil
	}
	return u.b.CopyOntoItself(ctx, a)
}

// writePasses writes step 3: each entry not refused, as a conditional create that the bucket
// refuses (412) where it holds an entry of the digest.
func (u *uploader) writePasses(ctx context.Context, entries []*entry) error {
	var todo []*entry
	for _, e := range entries {
		if e.refusal == "" {
			todo = append(todo, e)
		}
	}
	ns := u.scope.namespace
	return parallel(ctx, u.o.writers, todo, func(ctx context.Context, e *entry) error {
		name := ns.AC(e.digest)
		err := u.b.Create(ctx, name, bucket.File(e.file), u.meta(bucket.KindPass, true))
		if errors.Is(err, bucket.ErrExists) {
			u.existed.Add(1)
			u.logf("entry exists at %s (412 on its create): the pass of %s (%s) is not written", name, e.label, e.mnemonic)
			return nil
		}
		if err != nil {
			return u.bucketCall(err)
		}
		u.passes.Add(1)
		u.logf("pass %s (%s %s)", name, e.mnemonic, e.label)
		return nil
	})
}

// writeRows writes step 4.
func (u *uploader) writeRows(ctx context.Context, invocations []*invocationFacts) error {
	type item struct {
		name string
		row  row
	}
	var items []item
	ns := u.scope.namespace
	for _, inv := range invocations {
		origin := inv.facts.artifact.Manifest.Origin
		for _, g := range inv.facts.tests {
			switch {
			case g.digest == nil:
				continue
			case g.keyErr != nil:
				u.logf("no index row for %s: it has no input key: %v", g.describe(), g.keyErr)
				continue
			}
			r := row{
				InputKey: g.key, Digest: g.digest.Hash, DigestSize: g.digest.SizeBytes, Status: g.status(), Target: g.label,
				Shard: g.shard, BazelRun: g.bazelRun, Run: u.run.ID, Attempt: u.o.attempt, Job: origin.Job,
				Invocation: origin.Invocation, InvocationID: origin.BazelUUID, HeadSHA: u.run.HeadSHA,
			}
			items = append(items, item{name: ns.IndexRow(g.key, g.digest.Hash, u.run.ID, u.o.attempt, origin.BazelUUID, g.shard), row: r})
		}
	}
	return parallel(ctx, u.o.writers, items, func(ctx context.Context, it item) error {
		data, err := it.row.encode()
		if err != nil {
			return err
		}
		if err := u.b.Put(ctx, it.name, bucket.Bytes(data), u.meta(bucket.KindRow, it.row.Status == statusPass)); err != nil {
			return u.bucketCall(err)
		}
		u.rows.Add(1)
		return nil
	})
}
