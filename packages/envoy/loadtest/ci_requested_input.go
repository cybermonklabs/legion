package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"
)

const (
	crMaxRuns     = 9999
	crMaxSuites   = 99
	crMaxStatuses = 99
)

const (
	crDefaultOpenHeads    = 1747
	crDefaultUnreadHeads  = 694
	crDefaultStampedHeads = 1053
	crHeadsSource         = "read-only census of production's public.pull_request_heads at 2026-12-06T09:42:03Z: open heads, unread (ci_read_sha null or not head_sha) and stamped"
	crHeldReference       = "two separate samples of heads_held on production's CI reconcile pass lines, not one simultaneous census: 719 on the old process at 2026-12-06T06:49:04Z and 06:57:56Z, and 469 on the new process at 2026-12-06T08:23:13.887215094Z; each is that process's own retry waits, never seeded; the unread rows above are what the real reconcile reads and holds"

	crDefaultVerifyHeadsPerHour    = 3780
	crDefaultMinimumDistinctVerify = 3615
	crVerifySource                 = "accepted chosen stress workload: 63 new verify-request heads a minute (3,780 an hour), with at least 3,615 distinct actual verify-request heads in each measured hour; chosen above the merge base's verify loop, which answers one head at a time (nominally about 22 a minute at four reads and the harness's GitHub latency), and below the head's, which answers up to 8 at once at five GitHub request starts a second (nominally 75 heads a minute at four reads a head, before pauses between passes); not a measured production arrival rate"
	crStressInterpretation         = "A stress failure alone does not establish production's cause. Counts deduplicate actual listener requests, not log lines or pushed events, by measured head: canonical repository (owner/repo, lower-cased) and lower-cased head SHA, without the pull-request number."

	crDefaultReadHeadsPerHour = 12
	crReadSource              = "not measured: the even spacing that puts two read requests in each 10-minute window"

	crDefaultGitHubLatency = 688 * time.Millisecond
	crLatencySource        = "upper end of six production check-run proxy reads of 2026-12-06 07:00Z-09:30Z (Dispatch elapsed minus database time, 281 to 688 ms): it includes some Dispatch time, so it overstates GitHub's own latency"

	crDefaultCheckRuns      = 1
	crDefaultCheckSuites    = 1
	crDefaultCommitStatuses = 0
	crShapeSource           = "not measured: one page of each listing; the harness sends check_run and check_suite webhooks but no workflow_run, so a head's first read needs four answers, including its workflow runs; production heads usually receive those workflow facts by webhook, so this fixture is harder in that respect"

	crDefaultWithheldCompleteAfter = time.Minute
	crWithheldSource               = "not measured: GitHub finishes a withheld head's run this long after its last webhook, well inside the listener's 10 quiet minutes"

	crDefaultPreparedHeads = 9
	crPreparedSource       = "not measured: chosen fixture, the first stamped seeded rows, one a minute: each head's real unfinished-run webhooks reach the listener alone, with no Dispatch process, from T0-9m to T0-1m, so its read request falls due 10 quiet minutes later, inside the first measured 10 minutes"

	crDefaultEmptySeededHeads      = 32
	crDefaultFailingSeededHeads    = 32
	crDefaultEmptyPushedPerHour    = 12
	crDefaultFailingPushedPerHour  = 12
	crDefaultInjectedFailureWindow = 90 * time.Minute
	crEmptySource                  = "not measured: chosen background cohort, the same in both arms and never a listener request target: GitHub holds no check run or suite of these heads and one pending commit status (seeded unread rows, or pull requests a real signed pull_request webhook alone pushes from T0), so the unchanged reconcile's own reads leave them waiting and then held"
	crFailingSource                = "not measured: chosen background cohort, the same in both arms and never a listener request target: GitHub holds no check run or suite of these heads and one pending commit status, and their three CI listings answer 502 inside -injected-failure-window (seeded unread rows, or pull requests a real signed pull_request webhook alone pushes from T0), so the unchanged reconcile's reads fail and wait their retry"
	crFailureWindowSource          = "not measured: chosen span from measured T0 in which the background-failing heads' CI listings answer 502; it outlasts the 10 minutes after the hour-one kill"
)

const (
	crPrepareFirst              = 9 * time.Minute
	crPrepareLast               = time.Minute
	crMinInjectedFailureWindow  = 75 * time.Minute
	crColdMinimumDistinctVerify = 1808
	crMinDrain                  = 31 * time.Minute
)

func (in crInputs) departures() []string {
	const seed = `"Seed Dispatch's stored rows at production's counts of 2026-12-06: 1,747 open heads, 694 of them unread and 1,053 stamped"`
	var out []string
	for _, f := range []struct {
		flag      string
		got, want any
		words     string
	}{
		{"-open-heads", in.OpenHeads, crDefaultOpenHeads, seed},
		{"-unread-heads", in.UnreadHeads, crDefaultUnreadHeads, seed},
		{"-stamped-heads", in.StampedHeads, crDefaultStampedHeads, seed},
		{"-verify-heads-per-hour", in.VerifyHeadsPerHour, float64(crDefaultVerifyHeadsPerHour), `"push new heads whose CI settles on the fake, at 63 distinct heads a minute", and in the appended workload "use the same rate"`},
		{"-min-distinct-verify-heads-per-hour", in.MinimumDistinctVerifyPerHour, crDefaultMinimumDistinctVerify, `"Require at least 3,615 distinct verify-request heads in minutes 0 to 60 and at least 3,615 in minutes 60 to 120"`},
		{"-prepared-heads", in.PreparedHeads, crDefaultPreparedHeads, `"send nine new withheld heads through the same real signed webhook path"`},
		{"-injected-failure-window", in.InjectedFailureWindow, crDefaultInjectedFailureWindow, `"the 502 injection ends at minute 90"`},
		{"-withheld-complete-after", in.WithheldCompleteAfter, crDefaultWithheldCompleteAfter, `"GitHub finishes each run one minute after its actual last webhook"`},
	} {
		if f.got != f.want {
			out = append(out, fmt.Sprintf("%s is %v, not Verification v28's %v: v28 says %s, and a scored verdict needs v28's values", f.flag, f.got, f.want, f.words))
		}
	}
	const cohorts = `"for a part of the seeded and pushed heads it answers the read with no check run and no suite that holds the head … and for another part it answers 502 for a time"`
	for _, c := range []struct {
		flag string
		size float64
	}{
		{"-empty-seeded-heads", float64(in.EmptySeededHeads)},
		{"-failing-seeded-heads", float64(in.FailingSeededHeads)},
		{"-empty-pushed-heads-per-hour", in.EmptyPushedPerHour},
		{"-failing-pushed-heads-per-hour", in.FailingPushedPerHour},
	} {
		if c.size <= 0 {
			out = append(out, fmt.Sprintf("%s is %v, so that cohort is absent: Verification v28 says %s, so a scored run needs an empty and a failing cohort among both the seeded and the pushed heads, of any size", c.flag, c.size, cohorts))
		}
	}
	return out
}

type crInputs struct {
	OpenHeads, UnreadHeads, StampedHeads int
	HeldReferenceMin, HeldReferenceMax   int
	VerifyHeadsPerHour                   float64
	MinimumDistinctVerifyPerHour         int
	ReadHeadsPerHour                     float64
	GitHubLatency                        time.Duration
	CheckRuns, CheckSuites               int
	CommitStatuses                       int
	WithheldCompleteAfter                time.Duration
	PreparedHeads                        int
	EmptySeededHeads, FailingSeededHeads int
	EmptyPushedPerHour                   float64
	FailingPushedPerHour                 float64
	InjectedFailureWindow                time.Duration
	LatencyInputFile                     string
	LatencyInputSHA256                   string
	LatencyMeasurement                   string
	LatencyInputSource                   string
}

type crShape struct {
	Runs, Suites, Statuses int
}

func (in crInputs) shape() crShape {
	return crShape{Runs: in.CheckRuns, Suites: in.CheckSuites, Statuses: in.CommitStatuses}
}

func (in *crInputs) register(fs *flag.FlagSet) {
	fs.IntVar(&in.OpenHeads, "open-heads", crDefaultOpenHeads, "open pull_request_heads rows seeded before measured T0, with no Dispatch process (must be unread plus stamped)")
	fs.IntVar(&in.UnreadHeads, "unread-heads", crDefaultUnreadHeads, "seeded rows whose ci_read_sha is null: the heads the reconcile pass must read and holds")
	fs.IntVar(&in.StampedHeads, "stamped-heads", crDefaultStampedHeads, "seeded rows whose ci_read_sha is their head_sha")
	fs.IntVar(&in.HeldReferenceMin, "held-heads-reference-min", 469, "measured reconcile heads_held reference minimum; reported only, never a seeded listener count")
	fs.IntVar(&in.HeldReferenceMax, "held-heads-reference-max", 719, "measured reconcile heads_held reference maximum; real retry state derives from unread rows")
	fs.Float64Var(&in.VerifyHeadsPerHour, "verify-heads-per-hour", crDefaultVerifyHeadsPerHour, "settled heads an hour whose webhooks have the listener ask Dispatch to verify them")
	fs.IntVar(&in.MinimumDistinctVerifyPerHour, "min-distinct-verify-heads-per-hour", crDefaultMinimumDistinctVerify, "required distinct actual listener verify-request heads in EACH measured hour, not pushed events or retry lines")
	fs.Float64Var(&in.ReadHeadsPerHour, "read-heads-per-hour", crDefaultReadHeadsPerHour, "heads an hour with a run GitHub finishes and no webhook reports, so the listener asks Dispatch to read them")
	fs.DurationVar(&in.GitHubLatency, "github-latency", crDefaultGitHubLatency, "how long the fake GitHub waits before each check-runs, check-suites and status answer")
	fs.StringVar(&in.LatencyInputFile, "latency-input", "", "measured JSON input with source, measurement and samples[].non_db_ms; github-latency must select a sample")
	fs.IntVar(&in.CheckRuns, "check-runs-per-head", crDefaultCheckRuns, "check runs GitHub holds for each head")
	fs.IntVar(&in.CheckSuites, "check-suites-per-head", crDefaultCheckSuites, "GitHub Actions check suites GitHub holds for each head")
	fs.IntVar(&in.CommitStatuses, "commit-statuses-per-head", crDefaultCommitStatuses, "commit statuses GitHub holds for each head")
	fs.DurationVar(&in.WithheldCompleteAfter, "withheld-complete-after", crDefaultWithheldCompleteAfter, "how long after a withheld head's last webhook GitHub finishes its run, sending no webhook (under 10m)")
	fs.IntVar(&in.PreparedHeads, "prepared-heads", crDefaultPreparedHeads, "stamped seeded rows whose unfinished-run webhooks reach the listener alone before T0, evenly from T0-9m to T0-1m")
	fs.IntVar(&in.EmptySeededHeads, "empty-seeded-heads", crDefaultEmptySeededHeads, "unread seeded rows GitHub holds no check run or suite of and one pending commit status")
	fs.IntVar(&in.FailingSeededHeads, "failing-seeded-heads", crDefaultFailingSeededHeads, "unread seeded rows GitHub holds no check run or suite of and one pending commit status, whose CI listings answer 502 inside -injected-failure-window")
	fs.Float64Var(&in.EmptyPushedPerHour, "empty-pushed-heads-per-hour", crDefaultEmptyPushedPerHour, "pull requests an hour a pull_request webhook alone pushes from T0, GitHub holding no check run or suite of them and one pending commit status")
	fs.Float64Var(&in.FailingPushedPerHour, "failing-pushed-heads-per-hour", crDefaultFailingPushedPerHour, "pull requests an hour a pull_request webhook alone pushes from T0, whose CI listings answer 502 inside -injected-failure-window")
	fs.DurationVar(&in.InjectedFailureWindow, "injected-failure-window", crDefaultInjectedFailureWindow, "how long from measured T0 the background-failing heads' CI listings answer 502 (75m to 2h)")
}

func (in *crInputs) check() error {
	switch {
	case in.OpenHeads < 0 || in.UnreadHeads < 0 || in.StampedHeads < 0:
		return fmt.Errorf("-open-heads, -unread-heads and -stamped-heads must be 0 or more, not %d, %d and %d", in.OpenHeads, in.UnreadHeads, in.StampedHeads)
	case in.UnreadHeads+in.StampedHeads != in.OpenHeads:
		return fmt.Errorf("-open-heads (%d) is not -unread-heads (%d) plus -stamped-heads (%d): every open head is one or the other", in.OpenHeads, in.UnreadHeads, in.StampedHeads)
	case in.HeldReferenceMin < 0 || in.HeldReferenceMax < in.HeldReferenceMin:
		return errors.New("-held-heads-reference-min must be nonnegative and at most -held-heads-reference-max")
	case !finite(in.VerifyHeadsPerHour) || in.VerifyHeadsPerHour <= 0 || in.VerifyHeadsPerHour > 36_000:
		return fmt.Errorf("-verify-heads-per-hour must be above 0 and at most 36000, not %v: every window needs a verify request", in.VerifyHeadsPerHour)
	case in.MinimumDistinctVerifyPerHour < 1:
		return errors.New("-min-distinct-verify-heads-per-hour must be positive")
	case !finite(in.ReadHeadsPerHour) || in.ReadHeadsPerHour <= 0 || in.ReadHeadsPerHour > 36_000:
		return fmt.Errorf("-read-heads-per-hour must be above 0 and at most 36000, not %v: every window needs a read request", in.ReadHeadsPerHour)
	case in.GitHubLatency < 0 || in.GitHubLatency > time.Minute:
		return fmt.Errorf("-github-latency must be 0 to 1m, not %s", in.GitHubLatency)
	case in.CheckRuns < 1 || in.CheckRuns > crMaxRuns:
		return fmt.Errorf("-check-runs-per-head must be 1 to %d, not %d", crMaxRuns, in.CheckRuns)
	case in.CheckSuites < 1 || in.CheckSuites > crMaxSuites || in.CheckSuites > in.CheckRuns:
		return fmt.Errorf("-check-suites-per-head must be 1 to %d and at most -check-runs-per-head, not %d", crMaxSuites, in.CheckSuites)
	case in.CommitStatuses < 0 || in.CommitStatuses > crMaxStatuses:
		return fmt.Errorf("-commit-statuses-per-head must be 0 to %d, not %d", crMaxStatuses, in.CommitStatuses)
	case in.WithheldCompleteAfter <= 0 || in.WithheldCompleteAfter >= 10*time.Minute:
		return errors.New("-withheld-complete-after must be above 0 and under 10m: GitHub must finish the run before the listener's first read request")
	case in.PreparedHeads < 1 || in.PreparedHeads > in.StampedHeads:
		return fmt.Errorf("-prepared-heads must be 1 to -stamped-heads (%d), not %d: the first measured 10 minutes need a read request", in.StampedHeads, in.PreparedHeads)
	case in.EmptySeededHeads < 0 || in.FailingSeededHeads < 0 || in.EmptySeededHeads > in.UnreadHeads-in.FailingSeededHeads:
		return fmt.Errorf("-empty-seeded-heads (%d) and -failing-seeded-heads (%d) must be 0 or more and together at most -unread-heads (%d)", in.EmptySeededHeads, in.FailingSeededHeads, in.UnreadHeads)
	case !finite(in.EmptyPushedPerHour) || in.EmptyPushedPerHour < 0 || in.EmptyPushedPerHour > 36_000:
		return fmt.Errorf("-empty-pushed-heads-per-hour must be 0 to 36000, not %v", in.EmptyPushedPerHour)
	case !finite(in.FailingPushedPerHour) || in.FailingPushedPerHour < 0 || in.FailingPushedPerHour > 36_000:
		return fmt.Errorf("-failing-pushed-heads-per-hour must be 0 to 36000, not %v", in.FailingPushedPerHour)
	case in.InjectedFailureWindow < crMinInjectedFailureWindow || in.InjectedFailureWindow > crMeasuredDuration:
		return fmt.Errorf("-injected-failure-window must be %s to %s, not %s: the failures must last through the 10 minutes after the hour-one kill", crMinInjectedFailureWindow, crMeasuredDuration, in.InjectedFailureWindow)
	}
	if in.LatencyInputFile != "" {
		raw, err := os.ReadFile(in.LatencyInputFile)
		if err != nil {
			return err
		}
		var input struct {
			Source      string `json:"source"`
			Measurement string `json:"measurement"`
			Samples     []struct {
				NonDBMs *float64 `json:"non_db_ms"`
			} `json:"samples"`
		}
		if err := json.Unmarshal(raw, &input); err != nil {
			return fmt.Errorf("-latency-input: %w", err)
		}
		found := false
		for _, sample := range input.Samples {
			if sample.NonDBMs == nil || !finite(*sample.NonDBMs) || *sample.NonDBMs < 0 || *sample.NonDBMs > 60_000 {
				return errors.New("-latency-input contains an invalid non_db_ms sample")
			}
			if time.Duration(*sample.NonDBMs*float64(time.Millisecond)) == in.GitHubLatency {
				found = true
			}
		}
		if input.Source == "" || input.Measurement == "" || !found {
			return errors.New("-latency-input needs source, measurement, and a non_db_ms sample equal to -github-latency; latency is never increased automatically")
		}
		in.LatencyInputSHA256 = sha256Hex(raw)
		in.LatencyInputSource, in.LatencyMeasurement = input.Source, input.Measurement
	}
	return nil
}

type crInputLine struct {
	Flag    string `json:"flag"`
	Value   string `json:"value"`
	Default string `json:"default"`
	Source  string `json:"source"`
}

func (in crInputs) lines() []crInputLine {
	line := func(name string, value, def any, source string) crInputLine {
		v, d := fmt.Sprint(value), fmt.Sprint(def)
		if v != d {
			source = "set by flag: not the recorded reading (" + source + ")"
		}
		return crInputLine{Flag: "-" + name, Value: v, Default: d, Source: source}
	}
	return []crInputLine{
		line("open-heads", in.OpenHeads, crDefaultOpenHeads, crHeadsSource),
		line("unread-heads", in.UnreadHeads, crDefaultUnreadHeads, crHeadsSource),
		line("stamped-heads", in.StampedHeads, crDefaultStampedHeads, crHeadsSource),
		line("held-heads-reference-min", in.HeldReferenceMin, 469, crHeldReference),
		line("held-heads-reference-max", in.HeldReferenceMax, 719, crHeldReference),
		line("verify-heads-per-hour", in.VerifyHeadsPerHour, float64(crDefaultVerifyHeadsPerHour), crVerifySource),
		line("min-distinct-verify-heads-per-hour", in.MinimumDistinctVerifyPerHour, crDefaultMinimumDistinctVerify, crVerifySource),
		line("read-heads-per-hour", in.ReadHeadsPerHour, float64(crDefaultReadHeadsPerHour), crReadSource),
		line("github-latency", in.GitHubLatency, crDefaultGitHubLatency, crLatencySource),
		{Flag: "-latency-input", Value: in.LatencyInputFile, Source: in.LatencyInputSource + "; " + in.LatencyMeasurement + "; sha256=" + in.LatencyInputSHA256},
		line("check-runs-per-head", in.CheckRuns, crDefaultCheckRuns, crShapeSource),
		line("check-suites-per-head", in.CheckSuites, crDefaultCheckSuites, crShapeSource),
		line("commit-statuses-per-head", in.CommitStatuses, crDefaultCommitStatuses, crShapeSource),
		line("withheld-complete-after", in.WithheldCompleteAfter, crDefaultWithheldCompleteAfter, crWithheldSource),
		line("prepared-heads", in.PreparedHeads, crDefaultPreparedHeads, crPreparedSource),
		line("empty-seeded-heads", in.EmptySeededHeads, crDefaultEmptySeededHeads, crEmptySource),
		line("failing-seeded-heads", in.FailingSeededHeads, crDefaultFailingSeededHeads, crFailingSource),
		line("empty-pushed-heads-per-hour", in.EmptyPushedPerHour, float64(crDefaultEmptyPushedPerHour), crEmptySource),
		line("failing-pushed-heads-per-hour", in.FailingPushedPerHour, float64(crDefaultFailingPushedPerHour), crFailingSource),
		line("injected-failure-window", in.InjectedFailureWindow, crDefaultInjectedFailureWindow, crFailureWindowSource),
	}
}
