package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"golang.org/x/oauth2"
)

const (
	exitJudgeInputError = 3
	exitJudgeUsage      = 4
)

func runJudge(args []string) error {
	return judgeStatus(judgeCommand(context.Background(), args, googleTokenSource, loggingQuota))
}

func judgeStatus(err error) error {
	var withStatus exitStatusError
	var help commandHelp
	var badFlags commandFlagError
	switch {
	case err == nil, errors.As(err, &withStatus), errors.As(err, &help):
		return err
	case errors.As(err, &badFlags):
		return exitStatusError{status: exitJudgeUsage, err: err}
	}
	return exitStatusError{status: exitJudgeInputError, err: err}
}

func judgeCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	usage := func(err error) error { return exitStatusError{status: exitJudgeUsage, err: err} }
	fs := newCommandFlagSet("judge", "", "")
	step := fs.String("step", "", "the step directory holding the sampler's series, the CPU and the probe report (required)")
	out := fs.String("out", "", "where report.json and REPORT.md are written (default <step>)")
	floors := fs.String("floors", "", "the floors the load lines are held to: "+floorsTenfold+" holds the run's multiples and each route's sent count to the plan of the -mix file, the webhook sender's deliveries to the whole window, to the share sent of those planned in it and to a planned rate of ten times the peak hour of its rates file, and the sent share and the live sessions to the ten-times load (default: reported and not gated)")
	mix := fs.String("mix", "", "the mix file the run drove, whose planned rate each route's sent count is judged by; its SHA-256 must be the one the run recorded (default the step's mix-<day>.json; -floors "+floorsTenfold+" fails without one)")
	job := fs.String("job", "", "the Job's name; with -job, judge first fetches the step's files from the Job's log and, for a database outside the pod, reads its CPU, then judges (the run's second step)")
	namespace := fs.String("namespace", "", "the Job pod's namespace (with -job)")
	project := fs.String("project", "", "the Google project of the Job and of the Cloud SQL instance whose CPU is read (with -job)")
	view := fs.String("view", "", "the log view that holds the Job's log, projects/<p>/locations/<l>/buckets/<b>/views/<v> (with -job)")
	run := fs.String("run", "", "the run id the framed lines carry (with -job)")
	instance := fs.String("instance", "", "the Cloud SQL instance whose CPU is read over the window (with -job, for a step whose files hold no "+podCPUFileName+")")
	vcpus := fs.Float64("vcpus", cloudsqlDefaultVCPUs, "the instance's vCPUs, which the utilization fraction is of (with -job)")
	fromFlag := fs.String("from", "", "the start of the Job log's time range, RFC3339 (with -job)")
	toFlag := fs.String("to", "", "the end of the Job log's time range, RFC3339 (with -job)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server (with -job)")
	monitoringAPI := fs.String("monitoring-api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server (with -job)")
	marksProven := fs.Bool("degraded-marks-proven", false, "the run's build is known to mark a degraded search answer (campaign's -degraded-mark-evidence), so a window with no marked answer had none (default: such a window leaves void.search.cold_graph unmeasured)")
	namedChanges := fs.String("named-changes", "", "a JSON list of named changes the run's Dispatch build may lack, each "+
		`{"name": "cybermonklabs/legion#7011", "link": "<its pull request>", "commit": "<its merge commit, or its branch head before it merges>", `+
		`"summary": "<what it changes, one sentence>", "routes": ["POST /api/v1/issues", "<method and pattern, as the report names a route>"]}: `+
		"git merge-base --is-ancestor <commit> <judge-input.json's run.server_commit>, run in -repo, decides whether the build holds each; "+
		"the report's header and its sizing name each change, both commits and that answer, and each line of a lacked change's routes and of "+
		"their families says in its reason: the build's commit lacks <name> (<link>): <summary>. Any other answer of git, or a run with no "+
		"server commit, refuses the run, naming the change and git's words or judge-input.json's run.server_commit_unread (default: none)")
	repo := fs.String("repo", "", "the git repository holding the -named-changes commits and the run's Dispatch commit (with -named-changes; default: the one the current directory is in)")
	var limits diskLimits
	fs.Float64Var(&limits.ReadIOPS, "read-limit-iops", 0, "the read IOPS the shape's disk allows, provisioned or as Cloud SQL documents them for its disk type, size and vCPUs: each read IOPS line gives its highest minute's share of it, and the limiting resource reads the disk's share by it (with -read-limit-mibps; default: none, those shares unmeasured)")
	fs.Float64Var(&limits.ReadMiBps, "read-limit-mibps", 0, "the read throughput the shape's disk allows, in MiB/s (with -read-limit-iops)")
	fs.Float64Var(&limits.WriteIOPS, "write-limit-iops", 0, "the regional write IOPS limit of the shape's disk type and vCPUs, from Cloud SQL's storage page: a minute above it, or above -write-limit-mibps, fails "+measureVoidDiskWriteLimit+" and voids the run (with -write-limit-mibps; default: none, "+measureVoidDiskWriteLimit+" unmeasured)")
	fs.Float64Var(&limits.WriteMiBps, "write-limit-mibps", 0, "the regional write throughput limit of the shape's disk type and vCPUs, in MiB/s, for example 600 for PD-SSD at 32 to 63 vCPU (with -write-limit-iops)")
	spread := fs.String(sessionSpreadFlag, "", "the spread of production's requests over its sessions in the replayed hour, numbers alone, JSON {hour, sessions_that_sent, requests, by_caller_kind, requests_by_session}: "+measureLoadSendingSessions+" is held to its sessions and "+measureLoadBusiestSessionShare+" to its busiest one, each by the load's multiple of sessions (default: none, both reported without a limit)")
	projection := fs.Int64("projection-bytes", 0, "the projection of the database's size at ten times, in bytes, where it exists: "+measureDiskTenfoldGiB+" is the disk that holds the larger of it and the copy's size with 30% free (default: none, the copy's size alone)")
	explained := explainedRoutes{}
	fs.Var(explained, "explained", "a `'<METHOD> <route>=<reason>'`: why the run's requests of a route are not as production's, repeatable; the reason stands beside the route. "+
		"It is for a route whose answers are under half or over twice production's size, and for a route of the report's table whose requests are lighter than production's in db_calls or answer bytes, or have none beside production's median: "+
		"the pass of such a lighter route counts with a reason (default: it reads \""+string(measureLighter)+"\" and does not count)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge -step <step dir> [-out <dir>] [-mix <mix doc>] [-session-spread <file>] [-floors tenfold] [-named-changes <file> [-repo <dir>]] [-explained '<METHOD> <route>=<reason>']... [-read-limit-iops <n> -read-limit-mibps <n>] [-write-limit-iops <n> -write-limit-mibps <n>] [-projection-bytes <n>]")
		_, _ = fmt.Fprintln(fs.Output(), "       loadgen judge -step <dir> -job <name> -namespace <ns> -project <p> -view <view> -run <id> [-instance <name>] -from <t> -to <t> [-mix <mix doc>] [-session-spread <file>] [-floors tenfold] [-named-changes <file> [-repo <dir>]] [-explained '<METHOD> <route>=<reason>']... [the disk's limits and -projection-bytes as above]")
		_, _ = fmt.Fprintln(fs.Output(), "Reads the run's series, the database's CPU (the pod's "+podCPUFileName+", else "+cloudsqlCPUFileName+") and the probe report")
		_, _ = fmt.Fprintln(fs.Output(), "from the step and writes report.json and REPORT.md; exits 0 with no fail and none unmeasured or not yet explained, 1 naming each fail, 2 naming each")
		_, _ = fmt.Fprintln(fs.Output(), "unmeasured or not yet explained, or for a run that is set aside (summary.json set_aside), 3 for an input it could not read or write and 4 for a flag it refused, having judged nothing.")
		_, _ = fmt.Fprintln(fs.Output(), "With -job it first reads the Job's files from its log (Cloud Logging), and for a step with no")
		_, _ = fmt.Fprintln(fs.Output(), podCPUFileName+" the Cloud SQL instance's CPU into "+cloudsqlCPUFileName+", and its disk reads and writes, sent bytes, memory's components")
		_, _ = fmt.Fprintln(fs.Output(), "and data cache into "+cloudsqlIOFileName+" (Cloud Monitoring); the report gives these and pg_stat_io's reads ungated,")
		_, _ = fmt.Fprintln(fs.Output(), "each unmeasured with its reason where the run has no reading, such as an instance with no data cache:")
		_, _ = fmt.Fprintln(fs.Output(), "each disk rate ("+measureDiskReadIOPS+", "+measureDiskReadBytes+", "+measureDiskWriteIOPS+", "+measureDiskWriteBytes+") by its")
		_, _ = fmt.Fprintln(fs.Output(), ".mean, .p95_1m (of its minutes), .max_1m and .max_1m_of_limit (the highest minute over the flag's limit);")
		_, _ = fmt.Fprintln(fs.Output(), "the bytes the instance sent ("+measureSentBytes+") by the first three; its log's bytes a second ("+measureWALBytes+")")
		_, _ = fmt.Fprintln(fs.Output(), "and its checkpoints in the window ("+measureCheckpointsRequested+", "+measureCheckpointsTimed+"), from pg-statements' writes;")
		_, _ = fmt.Fprintln(fs.Output(), "pg_stat_io's relation reads ("+measureDBIORelationReadMean+", the mean read latency); the search route's statements'")
		_, _ = fmt.Fprintln(fs.Output(), "time a block read ("+measureSearchReadMean+", pg-statements -search-statements); the hot set's share of the memory")
		_, _ = fmt.Fprintln(fs.Output(), "and of shared_buffers; "+measureMemoryComponents+".<component>.mean and .max_1m; the disk at ten times ("+measureDiskCopyBytes+",")
		_, _ = fmt.Fprintln(fs.Output(), measureDiskProjectionBytes+", "+measureDiskTenfoldGiB+", the step's instance.json naming its disk type); the resource that")
		_, _ = fmt.Fprintln(fs.Output(), "limits the shape ("+measureLimitingCPUMinutes+", "+measureLimitingDiskMinutes+", "+measureLimitingNetworkMinutes+",")
		_, _ = fmt.Fprintln(fs.Output(), measureBackendsActiveMax+", "+measureBackendsSendingMax+", those that wait to send, and")
		_, _ = fmt.Fprintln(fs.Output(), "db.backends.waiting.<wait_event_type>.max_1m, from pg-statements' activity); run.extension.<name>, each extension and")
		_, _ = fmt.Fprintln(fs.Output(), "its version; "+measureRunNamedChanges+"; and "+measureSearchFound+", the replay's 2xx search answers that list at least one item.")
		_, _ = fmt.Fprintln(fs.Output(), "Beside the CPU lines, "+measureQueueCountCalls+" and "+measureQueueCountTime+" give, ungated, the calls and time pg_stat_statements")
		_, _ = fmt.Fprintln(fs.Output(), "read in the window for "+queueCountQuery+", the harness's count once a second (pg-statements' queue_count_statements),")
		_, _ = fmt.Fprintln(fs.Output(), "which the CPU lines include and no line subtracts. "+measureQueueCountMax+" and "+measureQueueCountMissed+" give, ungated,")
		_, _ = fmt.Fprintln(fs.Output(), "that count's largest and the seconds it missed while the count before ran (pg-statements' queue_count), and")
		_, _ = fmt.Fprintln(fs.Output(), "readings.series "+readingQueueCount+" each minute's largest count; where the count's readings are lost, each says")
		_, _ = fmt.Fprintln(fs.Output(), "lost and why, and the run's verdict and other readings are as with them.")
		_, _ = fmt.Fprintln(fs.Output(), measureCoverageRecount+" and "+measureUpkeepRecount+", each with .calls, .total_exec_time and .shared_blks_read, give,")
		_, _ = fmt.Fprintln(fs.Output(), "ungated, what the server's two recounts ran (pg-statements' recount_statements); traffic causes neither.")
		_, _ = fmt.Fprintln(fs.Output(), "report.json's readings holds the disk's limits, the disk at ten times, each reading's 1-minute series and the")
		_, _ = fmt.Fprintln(fs.Output(), "resource that limits the shape by minute (the CPU's share, the disk's highest share of its limits, the bytes sent,")
		_, _ = fmt.Fprintln(fs.Output(), "the active backends by wait-event type, those that wait to send, and the larger share, or the network where the")
		_, _ = fmt.Fprintln(fs.Output(), "minute sends about the window's most bytes and more backends wait to send than run). "+measureVoidDiskWriteLimit+", ungated, counts the minutes whose write IOPS")
		_, _ = fmt.Fprintln(fs.Output(), "or throughput passed the regional write limit, at most 0 or the run is void, unmeasured without that limit.")
		_, _ = fmt.Fprintln(fs.Output(), "From judge-input's reading of the search family's request lines in the measured window, each search line's p95 and")
		_, _ = fmt.Fprintln(fs.Output(), "p99 (the family's and each search route's) count each 2xx answer marked degraded above every limit, whatever its")
		_, _ = fmt.Fprintln(fs.Output(), "own time, and are unmeasured without that reading; beside each line its <line>.degraded.<class> and")
		_, _ = fmt.Fprintln(fs.Output(), "<line>.degraded."+searchDegradedMeaningPartial+".<cause> counts are given ungated. It reports, ungated, "+measureSearchDegraded+", the share")
		_, _ = fmt.Fprintln(fs.Output(), "of the answers that are 2xx answers degraded, "+measureSearchDegraded+".<class>, each of "+strings.Join(searchClasses, ", ")+"'s")
		_, _ = fmt.Fprintln(fs.Output(), "share, read from "+searchDegradedField+" where a line carries it and else from "+searchShapeField+" and "+searchFallbackField+", and")
		_, _ = fmt.Fprintln(fs.Output(), measureSearchDegraded+"."+searchDegradedMeaningPartial+".<cause>, each "+searchMeaningPartialField+" cause's, unmeasured with no answer in the window;")
		_, _ = fmt.Fprintln(fs.Output(), "and "+measureVoidSearchColdGraph+", the answers marked "+searchDegradedMeaningPartial+" for a missing or cold meaning graph")
		_, _ = fmt.Fprintln(fs.Output(), "("+strings.Join(searchColdGraphCauses, ", ")+"), at most 0 or the run is void, unmeasured, never 0, where the window holds no search")
		_, _ = fmt.Fprintln(fs.Output(), "answer or none whose line carries "+searchDegradedField+", since such a build writes no mark.")
		_, _ = fmt.Fprintln(fs.Output(), "A request line can be lost, so judge-input counts, by search route, the driver's requests of the window and the lines the")
		_, _ = fmt.Fprintln(fs.Output(), "pods' logs hold of them (request_lines). Each missing line counts as slower than the limit in the p95 and p99 of its route and")
		_, _ = fmt.Fprintln(fs.Output(), "family: where that turns a pass into a miss the measure is unmeasured, naming the route, both counts and the share.")
		_, _ = fmt.Fprintln(fs.Output(), "With a line missing, "+measureVoidSearchColdGraph+" takes the servers' "+searchDegradedMetric+" where it is higher and is")
		_, _ = fmt.Fprintln(fs.Output(), "unmeasured without it. route.<method> <pattern>.lines_missing gives each search route's count, 0 included, and")
		_, _ = fmt.Fprintln(fs.Output(), "request_lines.<outcome> ("+strings.Join(accessLinesLost, ", ")+") what the servers' "+accessLinesMetric+" counts of every route's lines, all ungated.")
		_, _ = fmt.Fprintln(fs.Output(), measureVoidGraphNotWalkable+", from pg-statements.json's")
		_, _ = fmt.Fprintln(fs.Output(), "meaning_graphs (graph-walkable's reading at each edge of the window), passes where both edges read every")
		_, _ = fmt.Fprintln(fs.Output(), "meaning graph walkable that is large by its kinds' bounds and comparisons, fails naming each such graph not")
		_, _ = fmt.Fprintln(fs.Output(), "walkable and its edge, and is unmeasured, naming why, where an edge is missing, unmeasured or holds a kind")
		_, _ = fmt.Fprintln(fs.Output(), "with no bound or a graph of unknown kind. For a judge input of judge-input -base-build it writes neither search void line, "+measureRunBaseBuild)
		_, _ = fmt.Fprintln(fs.Output(), "in their place, ungated ("+baseBuildNote+"), and holds its degraded answers to the same rule as any run's.")
		_, _ = fmt.Fprintln(fs.Output(), "With -named-changes it asks git whether the run's Dispatch build holds each named change, names each in the")
		_, _ = fmt.Fprintln(fs.Output(), "report's header and says on each line of a lacked change's routes and families that the build lacks it.")
		_, _ = fmt.Fprintln(fs.Output(), "The report puts the run's db_calls and answer bytes of each route beside production's, from the -mix file, and names each")
		_, _ = fmt.Fprintf(fs.Output(), "route whose run is under %g of production's or has none beside production's median: its pass counts once -explained gives the reason.\n", lighterUnder)
		_, _ = fmt.Fprintf(fs.Output(), "Its first lines name each route with more than %g%% of the requests whose median or p90 answer is under half or over twice production's of the replayed hour, with the limits met on it; this alone fails no run.\n", 100*comparedRouteShare)
		_, _ = fmt.Fprintln(fs.Output(), measureCopySnapshotToBuild+" and "+measureRunReadyToStart+" give, ungated and with no limit, the hours from the")
		_, _ = fmt.Fprintln(fs.Output(), "dump's snapshot to the start of the copy's build and from the copy's ready time to the run's start, each unmeasured and")
		_, _ = fmt.Fprintln(fs.Output(), "naming the time that is missing; the first also gives the reason of a dump taken with loadgen restore or copy -accept-dump.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return usage(fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case *step == "":
		return usage(errors.New("-step is required: the step directory the run wrote its series into"))
	case *floors != "" && *floors != floorsTenfold:
		return usage(fmt.Errorf("-floors %q is not %s", *floors, floorsTenfold))
	case (limits.ReadIOPS > 0) != (limits.ReadMiBps > 0) || limits.ReadIOPS < 0 || limits.ReadMiBps < 0:
		return usage(fmt.Errorf("-read-limit-iops %g and -read-limit-mibps %g go together, each above 0: the shape's disk's read limit", limits.ReadIOPS, limits.ReadMiBps))
	case (limits.WriteIOPS > 0) != (limits.WriteMiBps > 0) || limits.WriteIOPS < 0 || limits.WriteMiBps < 0:
		return usage(fmt.Errorf("-write-limit-iops %g and -write-limit-mibps %g go together, each above 0: the shape's regional write limit", limits.WriteIOPS, limits.WriteMiBps))
	case *projection < 0:
		return usage(fmt.Errorf("-projection-bytes must not be below 0, not %d", *projection))
	}
	if *out == "" {
		*out = *step
	}
	var changes []namedChange
	if *namedChanges != "" {
		var err error
		if changes, err = readNamedChanges(*namedChanges); err != nil {
			return err
		}
	}
	var tokens oauth2.TokenSource
	if *job != "" {
		switch {
		case *namespace == "":
			return usage(errors.New("-namespace is required with -job: the Job pod's namespace"))
		case *project == "":
			return usage(errors.New("-project is required with -job: the Google project of the Job and of the Cloud SQL instance whose CPU is read"))
		case *run == "":
			return usage(errors.New("-run is required with -job: the run id the framed lines carry"))
		case *fromFlag == "" || *toFlag == "":
			return usage(errors.New("-from and -to are required with -job: the Job log's time range, RFC3339"))
		case *vcpus <= 0:
			return usage(fmt.Errorf("-vcpus must be above 0, not %g", *vcpus))
		}
		if err := loggingViewGiven(*view); err != nil {
			return usage(fmt.Errorf("with -job, %w", err))
		}
		from, err := time.Parse(time.RFC3339, *fromFlag)
		if err != nil {
			return usage(fmt.Errorf("-from: %w", err))
		}
		to, err := time.Parse(time.RFC3339, *toFlag)
		if err != nil {
			return usage(fmt.Errorf("-to: %w", err))
		}
		tokens, err = tokenSource(ctx)
		if err != nil {
			return err
		}
		if err := fetchJobFiles(ctx, *loggingAPI, tokens, pacing, *view, *namespace, *job, *run, from, to, *step); err != nil {
			if !onlyHandedOverLacks(err) {
				return err
			}
			newLogger("judge").Print(err)
		}
	}
	in, run2, err := readJudgeInput(*step)
	if err != nil {
		return err
	}
	in.Floors, in.DiskLimits, in.ProjectionBytes, in.Explained = *floors, limits, *projection, explained
	if in.Void != nil {
		in.Void.MarksProven = *marksProven
	}
	if *floors == floorsTenfold && in.Schedule.atMeanRate() {
		return usage(fmt.Errorf("-floors %s holds the measured hour to ten times the load, and this step was %s: it is a step after that hour; judge it without -floors", floorsTenfold, in.Schedule.MeanRate))
	}
	if in.Plan, err = readMixPlan(*step, *mix); err != nil {
		return err
	}
	if in.SessionSpread, err = readSessionSpread(*spread, in.Plan); err != nil {
		return err
	}
	if err := in.checkExplained(explained); err != nil {
		return usage(err)
	}
	if in.NamedChanges, err = namedChangesHeld(ctx, *repo, run2, changes); err != nil {
		return err
	}
	if *job != "" && in.CPUFile != podCPUFileName {
		if *instance == "" {
			return usage(errors.New("-instance is required with -job for a step whose files hold no " + podCPUFileName + ": the Cloud SQL instance whose CPU is read"))
		}
		if !sleepUntil(ctx, run2.Window.To.Add(campaignMonitoringSettle)) {
			return ctx.Err()
		}
		var cpu cloudsqlCPUFile
		var cio cloudsqlIOFile
		var partCPU error
		err := readMonitoring(ctx, clock.Real(), run2.Window.To, func() (err error) {
			if cpu, err = readCloudSQLCPUForWindow(ctx, *monitoringAPI, tokens, *project, *instance, *vcpus, run2.Window.From, run2.Window.To); err != nil {
				return err
			}
			if cio, err = readCloudSQLIOForWindow(ctx, *monitoringAPI, tokens, *project, *instance, run2.Window.From, run2.Window.To, cpu); err != nil {
				return err
			}
			if cpu.Samples < in.CPUMinutesExpected {
				partCPU = fmt.Errorf("%w: %d of the CPU's %d minutes", errMonitoringLate, cpu.Samples, in.CPUMinutesExpected)
				return partCPU
			}
			return nil
		})
		if err != nil && !errors.Is(err, partCPU) {
			return err
		}
		if err := writeIndentedJSON(filepath.Join(*step, cloudsqlCPUFileName), cpu); err != nil {
			return err
		}
		in.CPU, in.CPUFile = &cpu, cloudsqlCPUFileName
		if err := writeIndentedJSON(filepath.Join(*step, cloudsqlIOFileName), cio); err != nil {
			return err
		}
		in.CloudSQLIO = &cio
		if err := writeDiskOpsIntoJudgeInput(*step, cio.ReadOps.Total, cio.WriteOps.Total); err != nil {
			return err
		}
		in.DiskReadOps, in.DiskWriteOps = &cio.ReadOps.Total, &cio.WriteOps.Total
	}
	measures := runJudgeMeasures(in)
	rep := judgeReport(in, run2, measures)
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, reportFile), append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, reportMarkdownFile), []byte(renderReportMarkdown(rep)), 0o644); err != nil {
		return err
	}
	code, named := reportExit(measures)
	logger := newLogger("judge")
	for _, verdict := range run2.loadVerdicts() {
		logger.Printf("the run sent %s", verdict)
	}
	logAnswerSizes(logger, rep.AnswerSizes)
	logLighterRoutes(logger, rep.RouteCalls)
	if in.SetAside != nil {
		return exitStatusError{status: exitUnmeasured, err: fmt.Errorf("the run is %s: %s", setAsideVerdict, in.SetAside.Why)}
	}
	switch code {
	case exitAllPass:
		logger.Printf("every gated measure passed; wrote %s", filepath.Join(*out, reportFile))
		return nil
	case exitFailed:
		for _, id := range named {
			logger.Printf("FAIL %s", id)
		}
		return exitStatusError{status: code, err: fmt.Errorf("%d gated measures failed: %s", len(named), strings.Join(named, ", "))}
	default:
		for _, id := range named {
			logger.Printf("%s %s", notPassedWord(measures, id), id)
		}
		return exitStatusError{status: code, err: fmt.Errorf("%d gated measures are unmeasured or not yet explained: %s", len(named), strings.Join(named, ", "))}
	}
}

func judgeReport(in judgeInput, run reportRun, measures []measure) report {
	run.FamiliesVersion, run.NamedChanges = familiesVersion, in.NamedChanges
	notes := in.Notes
	if notes == nil {
		notes = []string{}
	}
	production := reportProduction{AtSnapshot: productionAtSnapshot(in.Copy), Peak: productionPeakLine(in.ProductionPeak, in.Load)}
	return report{Schema: reportSchema, Run: run, Notes: notes, Production: &production, Measures: measures, AnswerSizes: in.answerSizesReport(measures),
		Fleet: in.Fleet, CPU: reportCPUOf(in.CPU, in.CPUFile), Layout: in.Layout, Background: in.Background, Rollout: in.Rollout, Minutes: in.Minutes,
		StandIns: in.StandIns, DisturbedPods: in.DisturbedPods, Functions: in.Functions, Sizing: sizingOf(in, measures), FixturePreparation: in.FixturePreparation,
		CopyFill: in.CopyFill, DBReadings: in.DBReadings, UnservedSeries: unservedSeriesOf(in.Window), SharedBurst: sharedBurstForInput(in), LoadPlan: in.loadPlan(), Closes: in.closesReport(),
		RouteCalls: in.comparedRoutes(), Refusals: in.refusals(), NotServed: in.notServed(), Readings: reportReadingsOf(in), SearchSlots: in.SearchSlots.withRelatedChecks(in.RelatedChecks)}
}

const (
	cloudsqlDiskReadOpsMetric  = "cloudsql.googleapis.com/database/disk/read_ops_count"
	cloudsqlDiskWriteOpsMetric = "cloudsql.googleapis.com/database/disk/write_ops_count"
)

func writeDiskOpsIntoJudgeInput(step string, readOps, writeOps float64) error {
	path := filepath.Join(step, judgeInputFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the run's judge input: %w", err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return fmt.Errorf("%s is not %s: %w", path, judgeInputFile, err)
	}
	j.DiskReadOps, j.DiskWriteOps = &readOps, &writeOps
	return writeIndentedJSON(path, j)
}

func sumCloudSQLPoints(points []cloudsqlPoint) float64 {
	var total float64
	for _, p := range points {
		total += p.Value
	}
	return total
}
