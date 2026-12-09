package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// render writes the record, services-pilot.md (the services plan's "The record").
func render(rec *record) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	var ids []string
	for _, run := range rec.Runs {
		ids = append(ids, run.name())
	}
	line("# services-pilot.md: the services pilot (R4)")
	line("")
	line("Written by `%s`", rec.Command)
	line("at the reader's commit %s,", rec.Commit)
	line("from the runs %s.", strings.Join(ids, ", "))
	line("")
	line("A target is each test action that Bazel runs: each shard has a line of its own.")
	line("A result is one executed BEP TestResult attempt (`testAttemptDurationMillis`), failed and retried attempts among them; the reader refuses a cached one.")
	line("Each result counts once, however many snapshots of the runs hold a copy of its Bazel invocation, and only under the job whose run holds it (\"Artifacts read once or not at all\" names each copy left out).")
	line("A configuration is the job's `--config` values other than `ci` (`plain` for none) and its runner's CPU.")
	line("A target's configurations are each one a `bazel test` command of the runs selected it in, by its BEP (its `targetConfigured`, `targetCompleted`, `testSummary` or a `testResult`), whether or not an attempt of it ran there; a `bazel build` command selects no test.")
	line("A median is over the results in one configuration: on the job's servers, or with its start, on its own servers.")
	line("An owned configuration/shard needs starts from at least %d original CI rounds before either moves or waits can set a bar.", minOwnedRounds)
	line("A round is the resolved original job's `(run_id, run_attempt)`, not a job ID, snapshot alias, Bazel invocation, run number or retry attempt.")
	line("All distinct executed attempts stay in the median, failed retries included; missing original job identity supplies no qualifying round.")
	line("Its start is, for Postgres, `initdb` + `healthy` + `template` (`start` is the part of `healthy` before the server first answers),")
	line("For NATS, launch is `nats-start` + `nats-jetstream` + launch `nats-ready`. Constructor admission, constructor cluster readiness and `nats-accounts` also count once.")
	line("Admission and cluster readiness cannot replace launch readiness. Later restarts, readiness calls and pool reuse write no startup rows.")
	line("For each server started as a process, its start is `process-start` + `process-ready`, with each `process-prepare` counted once.")
	line("Process pairs use service, server when present, PID and observation order from `services-start.jsonl`.")
	line("Those are separate servers and separate times, so each line counts once: a second server and a restart are starts of their own, and no start is averaged with another.")
	line("The reader refuses a `process-start` with no `process-ready` of its service and pid, or one with no `process-start`.")
	line("A target that starts its servers itself and takes no Postgres or NATS server measured its start only in a result where a server started; a `process-prepare` alone readies none.")
	line("A result that measured no start has none: it is not a start of 0.")
	line("A result's `services-start.jsonl` must hold the start of each server it is shown to have started: each `itest_service` that svcinit's `Starting` line in its `test.log` names, by the pid of svcinit's health check (its `initdb`, `start` and `healthy`, or its `process-start` and `process-ready`),")
	line("and, for each test whose target declares `starts-process:<service>:<test>` and that passed in its `test.xml`, a `process-start` and `process-ready` of a `<service>` server that no `itest_service` started; the reader refuses a result that misses one, naming it.")
	line("The limit is 60 s for `small` and 300 s for `medium` (a target that declares no size is `medium`), and the bar is half of it.")
	line("A configuration/shard with fewer than %d qualifying owned CI rounds is not measured: its target neither moves nor waits.", minOwnedRounds)
	line("A member tagged `no-test-services` (the inventory's no-service class) needs no service: it starts and measures no server, takes no server URL and is in no ranking.")
	line("The tag empties every server URL in its env and says nothing of its job, so it needs no service once each configuration selected with that tag has %d results that ran with it in a job whose workflow declares no `services:`", minNoServiceResults)
	line("and whose jobs API shows no `Initialize containers` step (no service container was declared or started on the job's GitHub surface; the reader reads no job script),")
	line("and passed with a case run, none skipped for want of a service or failed, and no line in its `services-start.jsonl`.")
	line("Historical untagged configurations remain diagnostic; they neither establish the current required configurations nor supply no-service proof. Their startup lines or wrappers still contradict a no-service claim.")
	line("Exit 0 means a diagnostic record was written and its kept file agrees, not that every target qualified. Check the deciding record separately for completeness.")
	line("")

	line("## Runs")
	line("")
	line("Each run's cache state is what the two restores of the `Set up Bazel` step found, from the log of each job that ran a member.")
	line("")
	line("| run | attempt | head | Bazel jobs whose log was read | disk cache | repository cache |")
	line("| --- | --- | --- | --- | --- | --- |")
	for _, run := range rec.Runs {
		var disk, repository []string
		for _, state := range run.Cache {
			disk = append(disk, state.Disk)
			repository = append(repository, state.Repository)
		}
		line("| %s | %d | %s | %d | %s | %s |", run.name(), run.attempt(), short(run.head()), len(run.Cache), diskState(disk), cacheSummary(repository))
	}
	line("")

	line("## Suites")
	line("")
	line("A suite is the targets that one ci.yaml job runs.")
	line("Its work path is the longest chain of its jobs' run times (start to the end of the last step) through their `needs`, from the run's jobs API.")
	line("A run is before the move when no target of the suite ran on its own servers in it, and with the move otherwise.")
	line("A run in which a job of the suite failed, was cancelled or had not ended reads no work path: its row keeps the jobs API's times, which stop short, and the rule uses none of them.")
	line("A job-only re-run's later attempt of a job replaces its earlier one in the attempt that re-ran it.")
	line("The comparison uses the shortest before-move path and the longest with-move path. An average cannot hide a path over 480 s.")
	line("")
	line("| suite | run | work path (s) | longest chain | the run |")
	line("| --- | --- | --- | --- | --- |")
	for _, sr := range rec.SuiteRuns {
		var jobs []string
		for _, job := range sr.Path.Jobs {
			jobs = append(jobs, job.Name)
		}
		when := "before the move"
		if sr.Moved {
			when = "with the move"
		}
		if len(sr.Path.Unfinished) > 0 {
			when += "; not measured, its suite did not finish: " + strings.Join(sr.Path.Unfinished, "; ")
		}
		line("| %s | %s | %s | %s | %s |", sr.Suite, sr.Run.name(), integer(sr.Path.Seconds), dash(strings.Join(jobs, ", ")), when)
	}
	line("")
	line("| suite | work path before the move (s) | with the move (s) | rule |")
	line("| --- | --- | --- | --- |")
	for _, rule := range rec.Rules {
		before, with := "—", "—"
		if len(rule.Before) > 0 {
			before = integer(rule.before())
		}
		if len(rule.With) > 0 {
			with = integer(rule.with())
		}
		line("| %s | %s | %s | %s |", rule.Suite, before, with, rule.Text)
	}
	line("")

	line("## Added start of each suite over 480 s")
	line("")
	line("S is the sum of the measured starts the suite's moved targets add to the job of its longest chain, the servers their tests started themselves among them;")
	line("a waiting Postgres target adds what its results on the job's Postgres started in their tests, its NATS in its process and the servers it started as processes, the state it keeps.")
	line("When the cohort has no retained-state sample for that action and configuration, S derives those components from its M' owned samples.")
	line("Shared Postgres `initdb`, `start`, `healthy` and `template` do not enter that derivation.")
	line("Measured retained samples take precedence. Derived amounts are not measurements at F'.")
	line("B = S / J + max(s), a diagnostic: J is that job's test concurrency and max(s) the largest single start.")
	line("J is the `--local_test_jobs` of the job's BEP, else the CPU count its log's `servicespilot: runner_cpus=` line gives (.github/actions/setup-bazel);")
	line("a job with neither, such as a run from before the action printed that line, has J and B unknown.")
	line("")
	line("| suite | run | job of the longest chain | S (s) | J | max(s) (s) | B (s) | measured S (s) | derived from M' owned samples (s) | derived samples |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, rule := range rec.Rules {
		if !rule.Over {
			continue
		}
		listed := false
		for _, sr := range rec.SuiteRuns {
			if sr.Suite != rule.Suite || sr.Added == nil {
				continue
			}
			listed = true
			for _, a := range sr.Added {
				job, concurrency, diagnostic := "—", "unknown", "unknown"
				if a.Job != nil {
					job = a.Job.Name
				}
				sum, largest, measured, derived := "—", "—", "—", "—"
				if a.Measured || a.DerivedSamples > 0 {
					sum, largest = seconds3(a.S), seconds3(a.Max)
					if a.J > 0 {
						diagnostic = seconds3(a.S/float64(a.J) + a.Max)
					}
				}
				if a.J > 0 {
					concurrency = strconv.Itoa(a.J)
				}
				if a.Measured {
					measured = seconds3(a.S - a.Derived)
				}
				if a.DerivedSamples > 0 {
					derived = seconds3(a.Derived)
				}
				line("| %s | %s | %s | %s | %s | %s | %s | %s | %s | %d |", rule.Suite, sr.Run.name(), job, sum, concurrency, largest, diagnostic, measured, derived, a.DerivedSamples)
			}
		}
		if !listed {
			line("| %s | — | not measured: no run read in which the suite finished ran a target of it on its own servers | — | — | — | — | — | — | 0 |", rule.Suite)
		}
	}
	line("")

	line("## Targets")
	line("")
	line("| target | shard | services | size | limit (s) | configuration | suites | runs | executed | with its start | median on the job's servers (s) | median with its start (s) | its start (s) | initdb | start | healthy | template | nats-start | nats-ready (launch) | nats-jetstream | nats-accounts | margin to 30 s (s) | strategy | NATS and process start with the job's Postgres (s) | process-start | process-ready | process-prepare | nats-ready admission | nats-ready cluster |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, a := range rec.Actions {
		if len(a.Configs) == 0 {
			line("| `%s` | %s | %s |%s", a.Key.Label, a.Key.shard(), a.Member.services(), " — | — | — | — | — | 0 | 0 |"+strings.Repeat(" — |", 19))
			continue
		}
		size := strings.ToLower(a.Size)
		if size == "" {
			size = "medium"
		}
		for _, c := range a.Configs {
			cells := []string{
				"`" + a.Key.Label + "`", a.Key.shard(), a.Member.services(), size, integer(limitSeconds(a.Size)), c.Config,
				dash(strings.Join(c.Suites, ", ")), dash(strings.Join(c.Runs, ", ")), strconv.Itoa(len(c.Results)), strconv.Itoa(len(c.Own)),
				medianOrDash3(c.OnJob), medianOrDash3(c.Own), startOrDash(c.Starts, startTimes.total),
			}
			for _, part := range phaseParts {
				// A NATS part is 0 only beside a line of an embedded NATS server: a result whose NATS
				// servers are processes it started has no such part.
				if len(c.Starts) == 0 || (slices.Contains(postgresParts, part) && !a.Member.postgres()) ||
					(slices.Contains(natsParts, part) && (!a.Member.natsLike() || !slices.ContainsFunc(c.Starts, startTimes.natsLines))) {
					cells = append(cells, "—")
					continue
				}
				cells = append(cells, startOrDash(c.Starts, func(s startTimes) float64 { return s.Parts[part] }))
			}
			margin := "—"
			if strings.HasPrefix(a.Key.Label, envoyPrefix) && len(c.Own) > 0 {
				margin = seconds3(smallMargin - median(c.Own))
			}
			cells = append(cells, margin, dash(strings.Join(c.Strategy, ", ")), medianOrDash3(c.Retained))
			for _, part := range processParts {
				// A process part shows only where a start of the configuration holds its line: a target
				// whose tests started no server itself has none, which is no part of 0.
				if !slices.ContainsFunc(c.Starts, func(s startTimes) bool { return s.has(part) }) {
					cells = append(cells, "—")
					continue
				}
				cells = append(cells, startOrDash(c.Starts, func(s startTimes) float64 { return s.Parts[part] }))
			}
			for _, part := range natsConstructorParts {
				if !slices.ContainsFunc(c.Starts, startTimes.natsLines) {
					cells = append(cells, "—")
				} else {
					cells = append(cells, startOrDash(c.Starts, func(s startTimes) float64 { return s.Parts[part] }))
				}
			}
			line("| %s |", strings.Join(cells, " | "))
		}
	}
	line("")

	line("## Qualifying owned CI rounds")
	line("")
	line("Original identities are `run_id@run_attempt` from the job whose timestamps resolved the invocation, not the snapshot aliases in Targets.")
	line("The attempt count includes every owned executed Bazel TestResult; several attempts, invocations or jobs in one original round qualify only once.")
	line("No-service proof uses its separate result minimum, not this owned-start round count.")
	line("")
	line("| target | shard | configuration | Bazel attempts with their start | qualifying CI rounds | original identities |")
	line("| --- | --- | --- | --- | --- | --- |")
	for _, a := range rec.Actions {
		for _, c := range a.Configs {
			var rounds []string
			for _, round := range c.Rounds {
				rounds = append(rounds, round.String())
			}
			line("| `%s` | %s | %s | %d | %d | %s |", a.Key.Label, a.Key.shard(), c.Config, len(c.Own), len(c.Rounds), dash(strings.Join(rounds, ", ")))
		}
	}
	line("")

	line("## Servers started as processes")
	line("")
	line("Each result whose `services-start.jsonl` holds a server started as a process, by its test or by svcinit for an `itest_service` other than Postgres (SeaweedFS), or such a server's preparation, apart from the phases of its `rules_itest` Postgres services and its embedded NATS servers.")
	line("Each start is its service, the pid of its startup command, and its `process-start` + `process-ready`; each preparation is its service, its pid and its `process-prepare`.")
	line("A result counts them in its start when it measured its start, in the start it keeps on the job's Postgres when it kept that server, and nowhere else.")
	line("")
	if len(rec.Processes) == 0 {
		line("None.")
	} else {
		line("| target | shard | configuration | run | attempt | starts (s) | preparations (s) | process total (s) | counted in |")
		line("| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
		for _, p := range rec.Processes {
			var starts, prepares []string
			for _, s := range p.Meas.start.Processes {
				starts = append(starts, fmt.Sprintf("%s %d: %s + %s", s.Service, s.PID, seconds3(s.Start), seconds3(s.Ready)))
			}
			for _, s := range p.Meas.start.Prepares {
				prepares = append(prepares, fmt.Sprintf("%s %d: %s", s.Service, s.PID, seconds3(s.Seconds)))
			}
			counted := "nothing: the result measured no start of the services its target moves"
			switch {
			case p.Meas.own():
				counted = "its start"
			case p.Meas.retained():
				counted = "its start with the job's Postgres"
			}
			line("| `%s` | %s | %s | %s | %d | %s | %s | %s | %s |", p.Key.Label, p.Key.shard(), p.Config, p.Meas.run.name(), p.Meas.res.Attempt,
				dash(strings.Join(starts, "; ")), dash(strings.Join(prepares, "; ")), seconds3(p.Meas.start.process()), counted)
		}
	}
	line("")

	line("## Per-execution server phases")
	line("")
	line("Postgres phases and templates join only on equal service and opaque server text, including socket endpoints.")
	line("A template without an observed start on that endpoint remains unjoined. Historical rows remain unattributed.")
	line("NATS IDs belong to one test process. PID distinguishes identical IDs from different child test binaries.")
	line("Ordinals are original file line numbers. A process restart has its own start and readiness observations.")
	line("")
	serverParts := []string{"initdb", "start", "healthy", "template", "nats-start", "nats-ready",
		"nats-admission", "nats-cluster", "nats-jetstream", "nats-accounts", "process-start", "process-ready", "process-prepare"}
	line("| action | shard | configuration | CI run | CI attempt | Bazel run | Bazel attempt | service | server or members | PIDs | observation ordinals | attribution | initdb | start | healthy | template | nats-start | nats-ready (launch) | admission | cluster | nats-jetstream | nats-accounts | process-start | process-ready | process-prepare |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, a := range rec.Actions {
		for _, c := range a.Configs {
			for _, meas := range c.Results {
				if meas.timing == nil {
					continue
				}
				for _, server := range meas.timing.servers() {
					identity, attribution := server.Server, "attributed"
					switch {
					case len(server.Members) > 0:
						identity, attribution = strings.Join(server.Members, ", "), "cluster members"
					case server.Server == "":
						identity, attribution = "unattributed", "unattributed"
					case !server.Started:
						if _, template := server.Parts["template"]; template {
							attribution = "unjoined template"
						}
					}
					cells := []string{"`" + a.Key.Label + "`", a.Key.shard(), c.Config, meas.run.name(),
						strconv.Itoa(meas.run.attempt()), strconv.Itoa(meas.res.Run), strconv.Itoa(meas.res.Attempt),
						server.Service, identity, integers(server.PIDs), integers(server.Ordinals), attribution}
					for _, part := range serverParts {
						value := "—"
						if seconds, ok := server.Parts[part]; ok {
							value = seconds3(seconds)
						}
						cells = append(cells, value)
					}
					line("| %s |", strings.Join(cells, " | "))
				}
			}
		}
	}
	line("")

	line("## Decisions")
	line("")
	line("A Postgres target moves when its median with its start is at most half its limit in each configuration and its suite's rule allows it; one with a bar waits on the job's server.")
	line("A NATS target always moves (D2), and its line names any bar it breaks.")
	line("A target that starts its servers itself and takes no Postgres or NATS server has no job's server to keep: it moves, and its line names any bar it breaks.")
	line("A no-service target needs no service, a result apart from not measured: it neither moves nor waits.")
	line("A target that a line of bazel/go/services-r10-exceptions.txt names is excepted, one of R10's exceptions: an image-subject test that keeps Docker in a no-sandbox target of its own and takes no service URL from the job, by the approved test-isolation spec version the line's hash names.")
	line("It owns no server and keeps none of the job's, so it has no start to measure and is decided before any measurement: it neither moves nor waits, its line names that version, and the kept file has no line for it.")
	line("")
	line("| target | services | decision | bar | why |")
	line("| --- | --- | --- | --- | --- |")
	for _, d := range rec.Decisions {
		line("| `%s` | %s | %s | %s | %s |", d.Member.Label, d.Member.services(), d.Status, dash(d.Bar), d.Reason)
	}
	line("")

	line("## Waiting Postgres targets, as bazel/go/services-kept.txt lines")
	line("")
	waiting := rec.waiting()
	if len(waiting) == 0 {
		line("None.")
	} else {
		var labels []string
		for label := range waiting {
			labels = append(labels, label)
		}
		slices.Sort(labels)
		line("```text")
		for _, label := range labels {
			line("%s\t%s\t%s", label, waiting[label].Service, waiting[label].Bar)
		}
		line("```")
	}
	line("")

	line("## Postgres targets by median testAttemptDurationMillis")
	line("")
	line("Each Postgres client action is ranked by the median of all its executed testAttemptDurationMillis values in the runs read; no-service and approved image-subject exceptions are excluded.")
	line("The configuration columns retain their separate medians. Decisions use those configuration medians, not the pooled ranking.")
	line("")
	line("| rank | target | shard | median (s) | in | each configuration: median (s) (results) |")
	line("| --- | --- | --- | --- | --- | --- |")
	for i, r := range rec.Ranking {
		line("| %d | `%s` | %s | %s | %s | %s |", i+1, r.Key.Label, r.Key.shard(), seconds3(r.Median), r.Config, strings.Join(r.Configs, ", "))
	}
	line("")
	if n := len(rec.Ranking); n > 0 {
		first, last := rec.Ranking[0], rec.Ranking[n-1]
		line("Slowest Postgres target: `%s`%s, median %s s in %s.", first.Key.Label, first.Key.suffix(), seconds3(first.Median), first.Config)
		line("Smallest Postgres target: `%s`%s, median %s s in %s.", last.Key.Label, last.Key.suffix(), seconds3(last.Median), last.Config)
	} else {
		line("No Postgres target has an executed result in the runs read.")
	}
	line("")

	line("## Cases a moved target skips that its last run on the job's server ran")
	line("")
	if len(rec.Skips) == 0 {
		line("None.")
	} else {
		line("| target | shard | case | runs on its own servers | last run on the job's server | configuration |")
		line("| --- | --- | --- | --- | --- | --- |")
		for _, s := range rec.Skips {
			line("| `%s` | %s | %s | %s | %s | %s |", s.Key.Label, s.Key.shard(), s.Case, strings.Join(s.OwnRuns, ", "), s.Baseline, s.Config)
		}
	}
	for _, note := range rec.SkipNotes {
		line("")
		line("- %s", note)
	}
	if len(rec.Unmapped) > 0 {
		line("")
		line("## Artifacts that hold a target and that no job of the jobs API writes")
		line("")
		line("Their results remain diagnostic and in the medians, but supply no qualifying owned CI round; their suite comes from the artifact's name, and no S counts them.")
		line("")
		for _, name := range rec.Unmapped {
			line("- %s", name)
		}
	}
	if len(rec.Evidence) > 0 {
		line("")
		line("## Artifacts read once or not at all")
		line("")
		line("A Bazel invocation (the uuid of its BEP's started event) counts once, however many snapshots hold a copy of it,")
		line("and only under the job whose run holds its start and each of its test attempts (the jobs API's times are whole seconds, so a job holds up to the end of the second its completion names).")
		line("")
		for _, note := range rec.Evidence {
			line("- %s", note)
		}
	}
	return b.String()
}

// diskState is a run's disk cache state over the jobs whose log was read: cold when no restore found
// an entry, warm when each did.
func diskState(states []string) string {
	summary := cacheSummary(states)
	restored := 0
	for _, s := range states {
		if s == "exact" || s == "restore-key" {
			restored++
		}
	}
	switch {
	case len(states) == 0:
		return summary
	case restored == 0:
		return "cold: " + summary
	case restored == len(states):
		return "warm: " + summary
	}
	return "mixed: " + summary
}

// cacheSummary counts what the restores of the jobs whose log was read found.
func cacheSummary(states []string) string {
	if len(states) == 0 {
		return "not read"
	}
	count := map[string]int{}
	for _, s := range states {
		count[s]++
	}
	n := len(states)
	restored := count["exact"] + count["restore-key"]
	var parts []string
	if restored > 0 {
		parts = append(parts, fmt.Sprintf("restored in %d of %d (%d exact, %d by a restore key)", restored, n, count["exact"], count["restore-key"]))
	}
	if count["none"] > 0 {
		parts = append(parts, fmt.Sprintf("none restored in %d of %d", count["none"], n))
	}
	if count[""] > 0 {
		parts = append(parts, fmt.Sprintf("the log says nothing in %d of %d", count[""], n))
	}
	return strings.Join(parts, "; ")
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return dash(sha)
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func medianOrDash3(values []float64) string {
	if len(values) == 0 {
		return "—"
	}
	return seconds3(median(values))
}

func startOrDash(starts []startTimes, part func(startTimes) float64) string {
	if len(starts) == 0 {
		return "—"
	}
	values := make([]float64, len(starts))
	for i, s := range starts {
		values[i] = part(s)
	}
	return seconds3(median(values))
}

func integers(values []int) string {
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = strconv.Itoa(value)
	}
	return strings.Join(parts, ", ")
}
