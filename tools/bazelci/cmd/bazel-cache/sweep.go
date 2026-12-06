package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// The sweep (dispatch://INFRA-7803 spec, R20; plan, "The sweep" and "R20's values"): every ten
// minutes it brings to the bucket each upload of a ci.yaml run's attempt that did not succeed,
// while that attempt keeps its results artifacts, by starting a new run of the upload workflow on
// main with only the run and the attempt as inputs, and waits for it within its own limit. It
// writes nothing itself: the upload workflow's one writer identity does every write.
//
//  1. It lists the upload workflow's runs on main of the last 90 days that ended failure,
//     cancelled, timed_out or startup_failure, and reads each one's source run and attempt from its
//     title (the upload's run-name, "cache upload of run <id> attempt <n>").
//  2. It leaves a source an upload run of which succeeded after its latest failure, or is queued
//     or running.
//  3. It reads the source run's artifacts: a source is brought while its attempt keeps an
//     unexpired bazel-results-* artifact, since the failure records come from the results alone; the
//     bazel-cache-* artifacts' state is read and printed apart, and decides nothing.
//  4. It dispatches the upload of each source, then waits for each dispatched run to end, until
//     its limit; it prints its start and each dispatched run's dispatch, start and end.
//  5. It fails, naming each upload that did not succeed within its limit.

// uploadTitle is the title of an upload run, which names its source.
var uploadTitle = regexp.MustCompile(`^cache upload of run ([0-9]+) attempt ([0-9]+)$`)

// The conclusions of an upload run the sweep brings again, and the statuses of one that may still
// succeed.
var (
	failedConclusions = []string{"failure", "cancelled", "timed_out", "startup_failure"}
	liveStatuses      = []string{"queued", "in_progress", "waiting", "requested", "pending"}
)

// source is the run and attempt an upload uploads.
type source struct {
	run     int64
	attempt int
}

func (s source) String() string { return fmt.Sprintf("run %d attempt %d", s.run, s.attempt) }

func (s source) title() string { return "cache upload of " + s.String() }

func parseTitle(title string) (source, bool) {
	m := uploadTitle.FindStringSubmatch(title)
	if m == nil {
		return source{}, false
	}
	run, err := strconv.ParseInt(m[1], 10, 64)
	attempt, aerr := strconv.Atoi(m[2])
	return source{run: run, attempt: attempt}, err == nil && aerr == nil && run > 0 && attempt > 0
}

type sweepOptions struct {
	repository string
	githubAPI  string
	workflow   string
	ref        string
	limit      time.Duration
	poll       time.Duration
	since      time.Duration
}

func newSweep(stdout io.Writer) *cobra.Command {
	var o sweepOptions
	cmd := &cobra.Command{
		Use:   "sweep",
		Short: "Bring to the bucket each upload of a ci.yaml run that did not succeed, while its results artifacts last",
		Long: "Start a new run of the upload workflow on main, with only the run and the attempt, for each upload of the last 90 days that did not succeed and has no later success or live retry, while its attempt keeps a bazel-results-* artifact; wait for each within --limit, and fail naming each that did not succeed.\n" +
			"GITHUB_TOKEN reads the runs and their artifacts and dispatches the upload (actions: write).",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.repository == "" || o.limit <= 0 || o.poll <= 0 {
				return usageError{errors.New("--repository is required, and --limit and --poll are positive")}
			}
			return o.sweep(cmd.Context(), stdout)
		},
	}
	api := os.Getenv("GITHUB_API_URL")
	if api == "" {
		api = "https://api.github.com"
	}
	f := cmd.Flags()
	f.StringVar(&o.repository, "repository", os.Getenv("GITHUB_REPOSITORY"), "the repository (owner/name)")
	f.StringVar(&o.githubAPI, "github-api", api, "GitHub's REST API")
	f.StringVar(&o.workflow, "workflow", "cache-upload.yaml", "the upload workflow's file")
	f.StringVar(&o.ref, "ref", "main", "the branch whose upload runs the sweep reads and dispatches")
	// 27 minutes: the sweep job's timeout-minutes is 30 (R20's values: the upload's 20 and a
	// runner's wait), and the checkout, the build and the listings take the rest.
	f.DurationVar(&o.limit, "limit", 27*time.Minute, "the sweep's own limit: it stops waiting at it and names each upload that has not succeeded")
	f.DurationVar(&o.poll, "poll", 15*time.Second, "the wait between two reads of the dispatched runs")
	f.DurationVar(&o.since, "since", 90*24*time.Hour, "how far back the sweep lists failed uploads")
	_ = f.MarkHidden("poll")
	return cmd
}

// pending is one upload the sweep dispatched.
type pending struct {
	source     source
	dispatched time.Time
	run        *apiRun
	err        error
	ended      bool
}

func (o sweepOptions) sweep(ctx context.Context, out io.Writer) error {
	logf := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
	start := time.Now().UTC()
	logf("sweep started at %s", stamp(start))
	ctx, cancel := context.WithDeadline(ctx, start.Add(o.limit))
	defer cancel()
	gh := &github{base: strings.TrimSuffix(o.githubAPI, "/"), repo: o.repository, token: os.Getenv("GITHUB_TOKEN"), http: &http.Client{}}

	since := start.Add(-o.since)
	latest := map[source]time.Time{}
	seen := map[int64]bool{}
	for _, conclusion := range failedConclusions {
		runs, err := gh.workflowRuns(ctx, o.workflow, url.Values{"status": {conclusion}, "branch": {o.ref}, "created": {">=" + stamp(since)}})
		if err != nil {
			return err
		}
		for _, r := range runs {
			seen[r.ID] = true
			if r.HeadBranch != o.ref || r.CreatedAt.Before(since) {
				continue
			}
			s, ok := parseTitle(r.DisplayTitle)
			if !ok {
				logf("upload run %d is titled %q, which names no run and attempt: left", r.ID, r.DisplayTitle)
				continue
			}
			if r.CreatedAt.After(latest[s]) {
				latest[s] = r.CreatedAt
			}
		}
	}
	if len(latest) == 0 {
		logf("no upload on %s failed since %s: nothing to bring", o.ref, stamp(since))
		return nil
	}
	earliest := start
	for _, at := range latest {
		if at.Before(earliest) {
			earliest = at
		}
	}
	later := map[source][]apiRun{}
	for _, status := range append([]string{"success"}, liveStatuses...) {
		runs, err := gh.workflowRuns(ctx, o.workflow, url.Values{"status": {status}, "branch": {o.ref}, "created": {">=" + stamp(earliest)}})
		if err != nil {
			return err
		}
		for _, r := range runs {
			seen[r.ID] = true
			if s, ok := parseTitle(r.DisplayTitle); ok && r.HeadBranch == o.ref {
				later[s] = append(later[s], r)
			}
		}
	}
	sources := make([]source, 0, len(latest))
	for s := range latest {
		sources = append(sources, s)
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].run != sources[j].run {
			return sources[i].run < sources[j].run
		}
		return sources[i].attempt < sources[j].attempt
	})
	var todo []source
	for _, s := range sources {
		if o.recovered(logf, s, latest[s], later[s]) {
			continue
		}
		artifacts, err := gh.artifacts(ctx, s.run)
		if err != nil {
			return err
		}
		var results, resultsExpired, caches, cachesExpired int
		for _, a := range artifacts {
			for family, counts := range map[string][2]*int{resultsPrefix: {&results, &resultsExpired}, cachePrefix: {&caches, &cachesExpired}} {
				if m, ok := parseMember(a, family); ok && m.attempt == s.attempt {
					if a.Expired {
						*counts[1]++
					} else {
						*counts[0]++
					}
				}
			}
		}
		logf("%s: %d results artifacts unexpired, %d expired; %d cache artifacts unexpired, %d expired", s, results, resultsExpired, caches, cachesExpired)
		switch {
		case results > 0:
			todo = append(todo, s)
		case resultsExpired > 0:
			logf("%s: its results artifacts have expired: no failure record of it is left to bring", s)
		default:
			logf("%s: it has no results artifact: nothing to upload", s)
		}
	}
	if len(todo) == 0 {
		logf("nothing to bring")
		return nil
	}

	var dispatched []*pending
	for _, s := range todo {
		p := &pending{source: s, dispatched: time.Now().UTC()}
		p.err = gh.dispatch(ctx, o.workflow, o.ref, map[string]string{"run_id": strconv.FormatInt(s.run, 10), "attempt": strconv.Itoa(s.attempt)})
		if p.err != nil {
			logf("the dispatch of the upload of %s failed: %v", s, p.err)
		} else {
			logf("dispatched the upload of %s at %s", s, stamp(p.dispatched))
		}
		dispatched = append(dispatched, p)
	}
	o.wait(ctx, gh, logf, dispatched, seen)

	var failed []string
	for _, p := range dispatched {
		switch {
		case p.err != nil:
			failed = append(failed, fmt.Sprintf("%s: its dispatch failed: %v", p.source.title(), p.err))
		case p.run == nil:
			failed = append(failed, fmt.Sprintf("%s (no upload run of the dispatch seen) did not end within the sweep's limit of %s", p.source.title(), o.limit))
		case !p.ended:
			failed = append(failed, fmt.Sprintf("%s (upload run %d, %s) did not end within the sweep's limit of %s", p.source.title(), p.run.ID, p.run.Status, o.limit))
		case p.run.Conclusion != "success":
			failed = append(failed, fmt.Sprintf("%s (upload run %d: %s)", p.source.title(), p.run.ID, p.run.Conclusion))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the sweep could not bring %d upload(s) to the bucket:\n  %s", len(failed), strings.Join(failed, "\n  "))
	}
	logf("the sweep brought %d uploads to the bucket", len(dispatched))
	return nil
}

// recovered says a source needs no new upload: an upload run of it succeeded after its latest
// failure, or one is queued or running.
func (o sweepOptions) recovered(logf func(string, ...any), s source, failedAt time.Time, later []apiRun) bool {
	for _, r := range later {
		switch {
		case r.Status != "completed":
			logf("%s: upload run %d of it is %s: left to it", s, r.ID, r.Status)
			return true
		case r.Conclusion == "success" && r.CreatedAt.After(failedAt):
			logf("%s: recovered by upload run %d, which succeeded after the failure of %s", s, r.ID, stamp(failedAt))
			return true
		}
	}
	return false
}

// wait reads the dispatched uploads until each ended or the context ends: it finds each one's run
// among the upload workflow's dispatched runs by its title, and reads it until it completes.
func (o sweepOptions) wait(ctx context.Context, gh *github, logf func(string, ...any), dispatched []*pending, seen map[int64]bool) {
	var first time.Time
	for _, p := range dispatched {
		if p.err == nil && (first.IsZero() || p.dispatched.Before(first)) {
			first = p.dispatched
		}
	}
	for {
		open := false
		for _, p := range dispatched {
			open = open || p.err == nil && !p.ended
		}
		if !open {
			return
		}
		if o.findRuns(ctx, gh, logf, dispatched, seen, first) {
			for _, p := range dispatched {
				if p.err != nil || p.run == nil || p.ended {
					continue
				}
				r, err := gh.run(ctx, p.run.ID)
				if err != nil {
					if ctx.Err() == nil {
						logf("the read of upload run %d failed, read again later: %v", p.run.ID, err)
					}
					continue
				}
				p.run = r
				if r.Status == "completed" {
					p.ended = true
					logf("upload run %d of %s ended at %s: %s", r.ID, p.source, stamp(r.UpdatedAt), r.Conclusion)
				}
			}
		}
		timer := time.NewTimer(o.poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// findRuns finds the run of each dispatch that has none yet: the earliest dispatched run of the
// upload workflow with its title that the sweep had not seen before. It says whether it could read
// the list.
func (o sweepOptions) findRuns(ctx context.Context, gh *github, logf func(string, ...any), dispatched []*pending, seen map[int64]bool, first time.Time) bool {
	missing := false
	for _, p := range dispatched {
		missing = missing || p.err == nil && p.run == nil
	}
	if !missing {
		return true
	}
	runs, err := gh.workflowRuns(ctx, o.workflow, url.Values{"event": {"workflow_dispatch"}, "branch": {o.ref}, "created": {">=" + stamp(first.Add(-time.Minute))}})
	if err != nil {
		if ctx.Err() == nil {
			logf("the list of dispatched upload runs failed, read again later: %v", err)
		}
		return false
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].ID < runs[j].ID })
	for _, p := range dispatched {
		if p.err != nil || p.run != nil {
			continue
		}
		for i := range runs {
			r := &runs[i]
			if seen[r.ID] || r.DisplayTitle != p.source.title() || r.CreatedAt.Before(p.dispatched.Add(-time.Minute)) {
				continue
			}
			seen[r.ID] = true
			p.run = r
			started := r.RunStartedAt
			if started.IsZero() {
				started = r.CreatedAt
			}
			logf("upload run %d of %s started at %s", r.ID, p.source, stamp(started))
			break
		}
	}
	return true
}
