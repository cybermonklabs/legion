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
	floors := fs.String("floors", "", "the floors the load lines are held to: "+floorsTenfold+" holds snapshot-to-build and ready-to-run to 24 hours each, the run's multiples and each route's sent count to the plan of the -mix file, the webhook sender's deliveries to the whole window and to the share sent of those planned in it, and the sent share and the live sessions to the ten-times load (default: reported and not gated)")
	mix := fs.String("mix", "", "the mix file the run drove, whose planned rate each route's sent count is judged by; its SHA-256 must be the one the run recorded (default the step's mix-<day>.json; -floors "+floorsTenfold+" fails without one)")
	job := fs.String("job", "", "the Job's name; with -job, judge first fetches the step's files from the Job's log and, for a database outside the pod, reads its CPU, then judges (the run's second step)")
	namespace := fs.String("namespace", "", "the Job pod's namespace (with -job)")
	project := fs.String("project", "", "the Google project of the Job's log and the Cloud SQL instance's CPU (with -job)")
	run := fs.String("run", "", "the run id the framed lines carry (with -job)")
	instance := fs.String("instance", "", "the Cloud SQL instance whose CPU is read over the window (with -job, for a step whose files hold no "+podCPUFileName+")")
	vcpus := fs.Float64("vcpus", cloudsqlDefaultVCPUs, "the instance's vCPUs, which the utilization fraction is of (with -job)")
	fromFlag := fs.String("from", "", "the start of the Job log's time range, RFC3339 (with -job)")
	toFlag := fs.String("to", "", "the end of the Job log's time range, RFC3339 (with -job)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server (with -job)")
	monitoringAPI := fs.String("monitoring-api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server (with -job)")
	namedChanges := fs.String("named-changes", "", "a JSON list of named changes the run's Dispatch build may lack, each "+
		`{"name": "cybermonklabs/legion#7011", "link": "<its pull request>", "commit": "<its merge commit, or its branch head before it merges>", `+
		`"summary": "<what it changes, one sentence>", "routes": ["POST /api/v1/issues", "<method and pattern, as the report names a route>"]}: `+
		"git merge-base --is-ancestor <commit> <judge-input.json's run.server_commit>, run in -repo, decides whether the build holds each; "+
		"the report's header and its sizing name each change, both commits and that answer, and each line of a lacked change's routes and of "+
		"their families says in its reason: the build's commit lacks <name> (<link>): <summary>. Any other answer of git, or a run with no "+
		"server commit, refuses the run, naming the change and git's words or judge-input.json's run.server_commit_unread (default: none)")
	repo := fs.String("repo", "", "the git repository holding the -named-changes commits and the run's Dispatch commit (with -named-changes; default: the one the current directory is in)")
	explained := explainedRoutes{}
	fs.Var(explained, "explained", "a `'<METHOD> <route>=<reason>'`: why the run's requests of a route of the report's table are lighter than production's in db_calls or answer bytes, or have none beside production's median, repeatable; "+
		"the reason stands beside the route and its pass counts (default: such a pass reads \""+string(measureLighter)+"\" and does not count)")
	acceptCopyAgeFlags(fs)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge -step <step dir> [-out <dir>] [-mix <mix doc>] [-floors tenfold] [-accept-copy-age <copy id> -accept-copy-age-reason <text>] [-named-changes <file> [-repo <dir>]] [-explained '<METHOD> <route>=<reason>']...")
		_, _ = fmt.Fprintln(fs.Output(), "       loadgen judge -step <dir> -job <name> -namespace <ns> -project <p> -run <id> [-instance <name>] -from <t> -to <t> [-mix <mix doc>] [-floors tenfold] [-accept-copy-age <copy id> -accept-copy-age-reason <text>] [-named-changes <file> [-repo <dir>]] [-explained '<METHOD> <route>=<reason>']...")
		_, _ = fmt.Fprintln(fs.Output(), "Reads the run's series, the database's CPU (the pod's "+podCPUFileName+", else "+cloudsqlCPUFileName+") and the probe report")
		_, _ = fmt.Fprintln(fs.Output(), "from the step and writes report.json and REPORT.md; exits 0 with no fail and none unmeasured or not yet explained, 1 naming each fail, 2 naming each")
		_, _ = fmt.Fprintln(fs.Output(), "unmeasured or not yet explained, 3 for an input it could not read or write and 4 for a flag it refused, having judged nothing.")
		_, _ = fmt.Fprintln(fs.Output(), "With -job it first reads the Job's files from its log (Cloud Logging), and for a step with no")
		_, _ = fmt.Fprintln(fs.Output(), podCPUFileName+" the Cloud SQL instance's CPU (Cloud Monitoring).")
		_, _ = fmt.Fprintln(fs.Output(), "With -named-changes it asks git whether the run's Dispatch build holds each named change, names each in the")
		_, _ = fmt.Fprintln(fs.Output(), "report's header and says on each line of a lacked change's routes and families that the build lacks it.")
		_, _ = fmt.Fprintln(fs.Output(), "The report puts the run's db_calls and answer bytes of each route beside production's, from the -mix file, and names each")
		_, _ = fmt.Fprintf(fs.Output(), "route whose run is under %g of production's or has none beside production's median: its pass counts once -explained gives the reason.\n", lighterUnder)
		_, _ = fmt.Fprintln(fs.Output(), "A dump taken with loadgen restore -accept-dump, and a copy -accept-copy-age names, are accepted exceptions: over")
		_, _ = fmt.Fprintln(fs.Output(), "its limit, the line of that age reads "+string(measureAcceptedException)+" with its value and the reason, neither a pass nor a fail.")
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
	}
	acceptCopyAge, err := acceptedCopyAgeOf(fs)
	if err != nil {
		return usage(err)
	}
	if *out == "" {
		*out = *step
	}
	var changes []namedChange
	if *namedChanges != "" {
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
			return usage(errors.New("-project is required with -job: the Google project of the Job's log and the Cloud SQL instance's CPU"))
		case *run == "":
			return usage(errors.New("-run is required with -job: the run id the framed lines carry"))
		case *fromFlag == "" || *toFlag == "":
			return usage(errors.New("-from and -to are required with -job: the Job log's time range, RFC3339"))
		case *vcpus <= 0:
			return usage(fmt.Errorf("-vcpus must be above 0, not %g", *vcpus))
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
		if err := fetchJobFiles(ctx, *loggingAPI, tokens, pacing, *project, *namespace, *job, *run, from, to, *step); err != nil {
			return err
		}
	}
	in, run2, err := readJudgeInput(*step)
	if err != nil {
		return err
	}
	in.Floors, in.AcceptCopyAge, in.Explained = *floors, acceptCopyAge, explained
	if in.Plan, err = readMixPlan(*step, *mix); err != nil {
		return err
	}
	if err := in.comparedRoutes().checkExplained(explained); err != nil {
		return usage(err)
	}
	if in.NamedChanges, err = namedChangesHeld(ctx, *repo, run2, changes); err != nil {
		return err
	}
	if *job != "" && in.CPUFile != podCPUFileName {
		if *instance == "" {
			return usage(errors.New("-instance is required with -job for a step whose files hold no " + podCPUFileName + ": the Cloud SQL instance whose CPU is read"))
		}
		cpu, err := readCloudSQLCPUForWindow(ctx, *monitoringAPI, tokens, *project, *instance, *vcpus, run2.Window.From, run2.Window.To)
		if err != nil {
			return err
		}
		if err := writeIndentedJSON(filepath.Join(*step, cloudsqlCPUFileName), cpu); err != nil {
			return err
		}
		in.CPU, in.CPUFile = &cpu, cloudsqlCPUFileName
		readOps, writeOps, err := writeDiskOpsIntoJudgeInput(ctx, *monitoringAPI, tokens, *project, *instance, *step, run2.Window.From, run2.Window.To)
		if err != nil {
			return err
		}
		in.DiskReadOps, in.DiskWriteOps = &readOps, &writeOps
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
	logSmallAnswers(logger, in.AnswerSizes)
	logLighterRoutes(logger, rep.RouteCalls)
	passed := "every gated measure passed"
	for _, m := range measures {
		if m.Gated && m.State == measureAcceptedException {
			logger.Printf("ACCEPTED EXCEPTION %s: %g %s", m.ID, *m.Value, m.Unit)
			passed = "every gated measure but the accepted exceptions passed"
		}
	}
	switch code {
	case exitAllPass:
		logger.Printf("%s; wrote %s", passed, filepath.Join(*out, reportFile))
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
	return report{Schema: reportSchema, Run: run, Notes: notes, Production: &production, Measures: measures, AnswerSizes: reportAnswerSizesOf(in.AnswerSizes),
		Fleet: in.Fleet, CPU: reportCPUOf(in.CPU, in.CPUFile), Layout: in.Layout, Background: in.Background, Rollout: in.Rollout, Minutes: in.Minutes,
		StandIns: in.StandIns, DisturbedPods: in.DisturbedPods, Sizing: sizingOf(in, measures), FixturePreparation: in.FixturePreparation,
		CopyFill: in.CopyFill, DBReadings: in.DBReadings, UnservedSeries: unservedSeriesOf(in.Window), SharedBurst: sharedBurstForInput(in), LoadPlan: in.loadPlan(), Closes: in.closesReport(),
		RouteCalls: in.comparedRoutes()}
}

const (
	cloudsqlDiskReadOpsMetric  = "cloudsql.googleapis.com/database/disk/read_ops_count"
	cloudsqlDiskWriteOpsMetric = "cloudsql.googleapis.com/database/disk/write_ops_count"
)

func writeDiskOpsIntoJudgeInput(ctx context.Context, api string, tokens oauth2.TokenSource, project, instance, step string, ws, we time.Time) (float64, float64, error) {
	databaseID := cloudsqlDatabaseID(project, instance)
	readPts, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, cloudsqlDiskReadOpsMetric, databaseID, ws, we)
	if err != nil {
		return 0, 0, err
	}
	writePts, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, cloudsqlDiskWriteOpsMetric, databaseID, ws, we)
	if err != nil {
		return 0, 0, err
	}
	path := filepath.Join(step, judgeInputFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("the run's judge input: %w", err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return 0, 0, fmt.Errorf("%s is not %s: %w", path, judgeInputFile, err)
	}
	readOps, writeOps := sumCloudSQLPoints(readPts), sumCloudSQLPoints(writePts)
	j.DiskReadOps, j.DiskWriteOps = &readOps, &writeOps
	if err := writeIndentedJSON(path, j); err != nil {
		return 0, 0, err
	}
	return readOps, writeOps, nil
}

func sumCloudSQLPoints(points []cloudsqlPoint) float64 {
	var total float64
	for _, p := range points {
		total += p.Value
	}
	return total
}
