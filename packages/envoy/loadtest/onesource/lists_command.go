package onesource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/signin"
)

// ListsSynopsis and ListsHelp say what loadgen one-source-lists takes and does.
const (
	ListsSynopsis = "-clone-file <file> [-clone-file <file>] -server <build>=<file>... -environment-file <file> -agent-token-file <file> -dir <dir> -record <file> [flags]"
	ListsHelp     = `Measures each list and each write of comments, questions, short answers and queued runs, alone and
beside the load, with the original build and then with later ones, and judges the head by the rules of
the check c-lists-in-time. It prints one JSON object on each line. A line holds names of the program
and of the database's tables and indexes, ids, keys of issues, counts and times, and never a text, a
login or a path of the database.`
)

type places []string

func (p *places) String() string { return strings.Join(*p, " ") }

func (p *places) Set(value string) error {
	*p = append(*p, value)
	return nil
}

type serversInputs struct {
	servers, unknown        places
	environment, token, dir string
	rights, rightsSum       string
	deferred, settle        time.Duration
	ranged                  int64
}

func (in *serversInputs) flags(fs *flag.FlagSet, servers string) {
	fs.Var(&in.servers, "server", servers)
	fs.Var(&in.unknown, "unknown-migration", "the version of a migration that the clones have seen and a build need not know, once for each; any other one stops the run")
	fs.StringVar(&in.environment, "environment-file", "", "a file with the environment of every server, one NAME=value on each line, without its database, its address and its roles (required)")
	fs.StringVar(&in.token, "agent-token-file", "", "a file with the token by which agents sign in; without it the token is the one of -environment-file")
	fs.StringVar(&in.dir, "dir", "", "a directory for the logs of the servers and the records of each five minutes; both stay there (required)")
	fs.StringVar(&in.rights, "rights-file", "", "a file with one revoke or grant on a function in each line, for a database that came from a restore without rights: the run carries out each line before the first server, passes over a function that is not there, and stops where everybody may still run one that the file closes")
	fs.StringVar(&in.rightsSum, "rights-sha256", "", "the SHA-256 of -rights-file")
	fs.DurationVar(&in.deferred, "deferred-within", 20*time.Second, "how long after its first answer a server may take to say that it leaves the old versions of documents alone")
	fs.Int64Var(&in.ranged, "event-range", 500_000, "for how many old events one transaction writes the rows of event_delivery_state that a later migration asks for; eight transactions run at once, so a small database needs a small number")
	fs.DurationVar(&in.settle, "settle-within", 4*time.Hour, "how long the last release before pull request 3 may take to copy the old messages")
}

type listsInputs struct {
	serversInputs
	clones, ids, copies, steps                  places
	readies                                     places
	firstAt, secondBy, until                    string
	plan                                        struct{ firstAt, secondBy, until time.Time }
	record, load                                string
	attend, cluster                             string
	runs, half                                  int
	idle, calm, warm, hour, five                time.Duration
	indexed                                     time.Duration
	list, write, writing, ready                 time.Duration
	processors                                  float64
	head                                        string
	pages, skip, masked, trial, lacking         bool
	first, goOn, giveUp, close, noLimits, apart bool
	own                                         bool
	three                                       string
	items                                       places
	rounds                                      int
	enough, stay                                time.Duration
	expected                                    Expected
	line                                        string
	logs, minutes                               places
	stored                                      places
	answers                                     string
}

func (in *listsInputs) flags(fs *flag.FlagSet) {
	in.serversInputs.flags(fs, "the server of a build as <build>=<file>, one for each of original, before, fill, graph and deletes that the run needs, bridge for a build between original and before, which brings the migrations that before no longer holds, and middle for a build between fill and graph")
	fs.Var(&in.clones, "clone-file", "a file with the address of a clone's database as postgres://...; the first is the clone of the first half, a second one that of the second (required)")
	fs.Var(&in.ids, "clone-id", "the name of each clone for the commands of -load-file, in the same order")
	fs.Var(&in.copies, "copy-id", "the id of the copy of production that each clone was made from, in the same order, which the record names; what an earlier run stored of another copy gets another name and does not count")
	fs.Var(&in.readies, "copy-ready", "when the copy that each clone was made from was ready, as 2027-01-02T15:04:05Z and in the same order; the result names the hours from then to each counted hour")
	fs.StringVar(&in.firstAt, "first-clone-at", "", "with -cluster-file, the planned hour of the first clone, as 2027-01-02T15:04:05Z: from it on the log says every ten minutes that the clone is missing")
	fs.StringVar(&in.secondBy, "second-clone-by", "", "the latest planned hour of the second clone: two hours before it the run stops waiting for the first clone, and it starts no load of the first half that would end later than that")
	fs.StringVar(&in.until, "second-clone-until", "", "with -cluster-file, when the run stops waiting for the second clone")
	fs.Var(&in.steps, "step-hours", "what a step on the second clone takes by the trials, as <step>=<hours> with a letter from a to h; the run stops before a load where the rest does not fit into the hours of the clones")
	fs.StringVar(&in.load, "load-file", "", "a JSON file with the commands of the load: load, window (the file in which it writes its window_start and window_end), judge, report and environment, in which {name}, {server}, {warm}, {hour}, {dir}, {clone} (its -clone-id) and {copy} (its -copy-id) stand for those of the hour; without it nobody loads the servers but this program")
	fs.StringVar(&in.cluster, "cluster-file", "", "a JSON file that says how the commands of cluster.sh start, move and stop the servers of a run in the cluster and send its load; then the clones come from Secrets, the record goes into a ConfigMap, and -clone-file, -server, -environment-file, -record and -load-file say nothing")
	fs.StringVar(&in.attend, "attend", "", "measure what another process asks for by files in this directory, which is how a run with -cluster-file measures in the pod that sends the load; then it needs neither a clone nor a record")
	fs.DurationVar(&in.ready, "load-ready-within", 30*time.Minute, "how long the load may take before it has written its window; it gets one second try")
	fs.StringVar(&in.record, "record", "", "the file in which the result of each half stands, with -1 and -2 behind its name, and from which a later start goes on (required)")
	fs.StringVar(&in.line, "line", "i10253-", "what the lines of the two halves name as their run, with 1 and 2 behind it")
	fs.Var(&in.logs, "half-log", "judge the database's processors in the hours of part 2, which their own file brings later, and do nothing else: the log of the first half and that of the second, or the one log of both")
	fs.Var(&in.minutes, "clone-minutes", "with -half-log, a file with minutes of the clone of a half, as first=<file> and second=<file>, and again for minutes that were read later: a JSON object whose points have at, the end of the minute, and utilization, a share of the processors")
	fs.Var(&in.stored, "judge-stored", "judge hours that stand in the record of a half once more, and do nothing else: given two times as <record>=<build>, first for the hours that count as those of the original build and then for those of the head; with -every-limit-missed by what one request takes")
	fs.StringVar(&in.answers, "answers", "", "a directory with what people decide about the clones, such as a mounted ConfigMap, which the run reads again every ten minutes where it waits for an answer: one-time with <table>_repair=wait or <table>_repair=beside in each line, and repair-1.sql, repair-2.sql and so on, each with its SHA-256 in repair-<n>.sha256, whose first line is -- rows <schema>.<table>=<number> and so on; and confirmed with <family or route>=<dispatch://... of a comment or an answer> in each line, for one that touches no table of ours")
	fs.IntVar(&in.half, "half", 0, "1 or 2 for that half alone; 0 for both")
	fs.BoolVar(&in.apart, "other-half-beside", false, "with -half, another run measures the other half at the same time on its own clone: each stores its own half alone, and the second one takes the items of the first and waits for its end before it judges")
	fs.StringVar(&in.three, "part-three-alone", "", "run part 3 alone, without a load, on the one clone: deletion compares the build graph with the build deletes, and builds any two builds under these two names, of which the later one may lack an index")
	fs.Var(&in.items, "only", "with -part-three-alone, a list or a write by its name, as an earlier result of part 3 leaves it open; given once for each, and the result holds for these alone")
	fs.IntVar(&in.rounds, "rounds", 0, "with -only, in how many rounds each of them runs on each build: 12 or more, and then the middle and the average of all rounds decide")
	fs.BoolVar(&in.own, "own-short-answers", false, "with -part-three-alone, an earlier run of these programs made the short answers that the clone holds, so they may stay")
	fs.DurationVar(&in.stay, "answers-stay", AnswersStay, "how long the server has to take the start of an agent's answers, which it refuses once it is seven days old: shorter on a copy whose newest answers are old, and as long as both builds need until each has measured its lists")
	fs.DurationVar(&in.enough, "enough-within", 0, "where the first hour of the head that counts keeps each limit, wait so long for the file enough in -answers, which says that the processors keep theirs: then the other two hours do not run")
	fs.BoolVar(&in.first, "first-counts", false, "with -half 2, the first half has a result elsewhere, so the second one leaves out what the first has measured")
	fs.BoolVar(&in.noLimits, "every-limit-missed", false, "judge as if the original build missed every limit, so that what one request takes of the database decides each number")
	fs.BoolVar(&in.goOn, "faults-go-on", false, "for a trial on made-up rows: store what the comparison of the rows with the graph finds on the copy and go on, and wait for nothing that a build does once for its release")
	fs.BoolVar(&in.giveUp, "give-up", false, "with -half, store that this half has failed, print its last line and do nothing else")
	fs.IntVar(&in.runs, "runs", 30, "how often each item runs once it is warm")
	fs.BoolVar(&in.lacking, "lists-may-lack-rows", false, "for a trial, and for its -attend too: a list without a row on this copy is named and left out")
	fs.StringVar(&in.head, "head", string(Graph), "the build that part 2 judges: graph, or fill for a trial before that build is there")
	fs.BoolVar(&in.skip, "skip-deletion", false, "leave part 3 out, where the build that deletes is not there")
	fs.BoolVar(&in.pages, "judge-control-by-pages", false, "on a database so small that every time keeps its limit, judge the control by its pages")
	fs.BoolVar(&in.close, "close-window-repair", false, "close the repair of the windows of the meanings on a clone of a copy on which it would begin anew, instead of waiting for its end")
	fs.DurationVar(&in.indexed, "index-within", 2*time.Hour, "how long a build may take to write each window of the meanings again, before anybody measures")
	fs.DurationVar(&in.warm, "warm", 10*time.Minute, "the warm-up before each hour of the load")
	fs.DurationVar(&in.hour, "hour", time.Hour, "the length of an hour of the load, shorter in a trial")
	fs.DurationVar(&in.five, "record-every", 5*time.Minute, "the length of one record in an hour")
	fs.DurationVar(&in.list, "list-every", listEvery, "the time from one request for a list to the next, beside the load")
	fs.DurationVar(&in.write, "write-every", writeEvery, "the time from one write of a kind to the next, beside the load")
	fs.DurationVar(&in.writing, "migration-write-every", 100*time.Millisecond, "the pause between two writes beside a migration")
	fs.DurationVar(&in.calm, "calm-within", calmWithin, "how long the turns of one pass may wait, all together, for a machine as fast as at its best; 0 leaves out the calculation that tells it, and no list runs a second turn")
	fs.DurationVar(&in.idle, "idle", 65*time.Second, "how long a server is watched before anybody asks it, to tell its own statements from those of a request")
	fs.Float64Var(&in.processors, "processors", float64(runtime.NumCPU()), "the processors of the database, of which the report gives the share of a background pass")
	fs.BoolVar(&in.masked, "masked", false, "the clones hold masked rows of production: stop unless the database's log keeps every row out")
	fs.BoolVar(&in.trial, "trial", false, "with -masked, this run tries the steps: it may take the options that only a trial takes, its result says that it is a trial, and it never ends as a pass")
	fs.StringVar(&in.expected.Machine, "expect-machine", "", "the machine that a clone should have")
	fs.StringVar(&in.expected.Given, "machine", "", "the machine that a clone has")
	fs.Float64Var(&in.expected.SharedBuffers, "expect-shared-buffers", 0, "production's shared_buffers in pages, of which a clone needs nine tenths")
	fs.Float64Var(&in.expected.CacheSize, "expect-effective-cache-size", 0, "production's effective_cache_size in pages, of which a clone needs nine tenths")
}

func contentOf(what Word, path string) (string, error) {
	if path == "" {
		return "", Refuse(what + " is required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", Fail("the file of "+what, err)
	}
	return strings.TrimSpace(string(raw)), nil
}

func moment(of Word, value string) (at time.Time, err error) {
	if at, err = time.Parse(time.RFC3339, value); err != nil {
		return at, Refuse(of + " is a time such as 2027-01-02T15:04:05Z")
	}
	return at, nil
}

func (in *listsInputs) checked() error {
	for _, one := range []struct {
		of    Word
		value string
		at    *time.Time
	}{{"-first-clone-at", in.firstAt, &in.plan.firstAt}, {"-second-clone-by", in.secondBy, &in.plan.secondBy}, {"-second-clone-until", in.until, &in.plan.until}} {
		if one.value == "" {
			continue
		}
		at, err := moment(one.of, one.value)
		if err != nil {
			return err
		}
		*one.at = at
	}
	if in.dir == "" {
		return Refuse("-dir is required")
	}
	if in.half < 0 || in.half > 2 {
		return Refuse("-half is 0, 1 or 2")
	}
	if in.ranged < 1 {
		return Refuse("-event-range is at least 1")
	}
	if in.warm%time.Second != 0 || in.hour%time.Second != 0 {
		return Refuse("-warm and -hour are in whole seconds, as the load takes them")
	}
	switch Word(in.three) {
	case "":
		if in.own {
			return Refuse("-own-short-answers needs -part-three-alone")
		}
	case ThreeDeletes, ThreeBuilds:
		if in.cluster != "" || in.load != "" || in.skip || in.first || in.apart || in.half == 1 || Build(in.head) != Graph {
			return Refuse("-part-three-alone takes no cluster, no load and no other part")
		}
		in.half = 2
	default:
		return Refuse("-part-three-alone is deletion or builds")
	}
	if len(in.items) == 0 && in.rounds != 0 {
		return Refuse("-rounds needs -only")
	}
	if len(in.items) > 0 {
		if in.three == "" || in.rounds < roundsToDecide || in.runs < in.rounds {
			return Refuse(Word(fmt.Sprintf("-only needs -part-three-alone, and -rounds of %d or more with at least as many -runs", roundsToDecide)))
		}
		if unknown := in.named().unknown(); len(unknown) > 0 {
			return Refuse("-only names no list and no write of this program: " + Word(strings.Join(unknown, ", ")))
		}
	}
	if in.enough > 0 && in.answers == "" {
		return Refuse("-enough-within needs -answers")
	}
	if in.first && in.half != 2 {
		return Refuse("-first-counts needs -half 2")
	}
	if in.apart && (in.half == 0 || in.first) {
		return Refuse("-other-half-beside needs -half, and no -first-counts")
	}
	if in.giveUp && in.half == 0 {
		return Refuse("-give-up needs -half")
	}
	if head := Build(in.head); head != Graph && head != Fill {
		return Refuse("-head is graph or fill")
	}
	if in.masked {
		in.expected.Logs, in.expected.Follows = SilentLogs, !in.trial
		if in.runs < runsLeast {
			return Refuse("-runs is at least 30 on masked clones")
		}
		if only := in.ofATrial(); !in.trial && len(only) > 0 {
			return Refuse("on masked clones only a -trial takes " + Word(strings.Join(only, ", ")))
		}
	}
	if in.trial && !in.masked {
		return Refuse("-trial needs -masked")
	}
	return nil
}

func (in *listsInputs) ofATrial() (only []string) {
	for _, one := range []struct {
		taken bool
		name  string
	}{
		{in.goOn, "-faults-go-on"}, {in.lacking, "-lists-may-lack-rows"}, {in.noLimits, "-every-limit-missed"}, {in.pages, "-judge-control-by-pages"}, {Build(in.head) != Graph, "-head fill"},
		{in.hour < time.Hour, "-hour under 1h"}, {in.warm < 10*time.Minute, "-warm under 10m"}, {in.list > listEvery, "-list-every over 2.4s"}, {in.write > writeEvery, "-write-every over 10s"},
		{in.calm < calmWithin, "-calm-within under 15m"},
	} {
		if one.taken {
			only = append(only, one.name)
		}
	}
	return only
}

const (
	listEvery  = 2400 * time.Millisecond
	writeEvery = 10 * time.Second
	calmWithin = 15 * time.Minute
)

func (in *listsInputs) pacing() Pacing {
	return Pacing{List: in.list, Write: in.write, Five: in.five, Warm: in.warm, Hour: in.hour, Processors: in.processors}
}

func (in *serversInputs) known() (unknown []int64, err error) {
	for _, one := range in.unknown {
		version, err := strconv.ParseInt(one, 10, 64)
		if err != nil {
			return nil, Refuse("-unknown-migration is a number")
		}
		unknown = append(unknown, version)
	}
	return unknown, nil
}

func (in *serversInputs) restored() (*Restored, error) {
	if in.rights == "" && in.rightsSum == "" {
		return nil, nil
	}
	return ReadRestored(in.rights, in.rightsSum)
}

func (in *listsInputs) needed(given func(Build) bool) []Build {
	if in.three != "" {
		return []Build{Graph, Deletes}
	}
	needed := []Build{Original}
	if in.half == 1 {
		return needed
	}
	if given(Bridge) {
		needed = append(needed, Bridge)
	}
	needed = append(needed, BeforeThem, Fill)
	if Build(in.head) == Graph {
		if given(Middle) {
			needed = append(needed, Middle)
		}
		needed = append(needed, Graph)
	}
	if !in.skip {
		needed = append(needed, Deletes)
	}
	return needed
}

func (in *listsInputs) served(build Build) bool {
	return slices.ContainsFunc(in.servers, func(one string) bool { return strings.HasPrefix(one, string(build)+"=") })
}

func (t *There) brings(build Build) bool {
	_, given := t.Images[build]
	return given
}

const runsLeast = 30

const agentToken = "DISPATCH_AGENT_TOKEN="

func (in *serversInputs) station(log *Log) (*Station, []Build, error) {
	station := &Station{Log: log, Dir: in.dir, Deferred: in.deferred, Now: time.Now}
	var err error
	if station.Unknown, err = in.known(); err != nil {
		return nil, nil, err
	}
	if station.Restored, err = in.restored(); err != nil {
		return nil, nil, err
	}
	environment, err := contentOf("-environment-file", in.environment)
	if err != nil {
		return nil, nil, err
	}
	station.Settings = strings.Split(environment, "\n")
	if in.token != "" {
		if station.Agent, err = contentOf("-agent-token-file", in.token); err != nil {
			return nil, nil, err
		}
	}
	for _, setting := range station.Settings {
		if value, is := strings.CutPrefix(setting, agentToken); is && station.Agent == "" {
			station.Agent = value
		}
	}
	if station.Agent == "" {
		return nil, nil, Refuse("-agent-token-file is missing, and -environment-file holds no token of the agents")
	}
	programs := map[Build]string{}
	var builds []Build
	for _, one := range in.servers {
		build, path, _ := strings.Cut(one, "=")
		if !buildName.MatchString(build) || path == "" || programs[Build(build)] != "" {
			return nil, nil, Refuse("-server is <build>=<file>, with another name of small letters, digits and hyphens for each build")
		}
		programs[Build(build)], builds = path, append(builds, Build(build))
	}
	station.Program = func(build Build) string { return programs[build] }
	if station.People, err = signin.FromEnv(); err != nil {
		return nil, nil, Fail("signing people in", err)
	}
	return station, builds, nil
}

func (s *Station) searching() error {
	if slices.Contains(s.Settings, "DISPATCH_FILE_SEARCH=all") != slices.Contains(s.Settings, "DISPATCH_FILE_SEARCH=off") {
		return nil
	}
	return Refuse("-environment-file says DISPATCH_FILE_SEARCH=all or DISPATCH_FILE_SEARCH=off, as the copy was made")
}

var buildName = regexp.MustCompile(`\A[a-z][a-z0-9-]{0,30}\z`)

func (in *listsInputs) measuring(log *Log, needed []Build) (*Station, error) {
	station, builds, err := in.station(log)
	if err != nil {
		return nil, err
	}
	if in.cluster == "" {
		if err := station.searching(); err != nil {
			return nil, err
		}
	}
	for _, build := range builds {
		if !slices.Contains([]Build{Original, Bridge, BeforeThem, Fill, Middle, Graph, Deletes}, build) {
			return nil, Refuse("-server is <build>=<file>, with original, bridge, before, fill, middle, graph or deletes as the build")
		}
	}
	for _, build := range needed {
		if !slices.Contains(builds, build) {
			return nil, Refuse("-server is missing for the build " + Word(build))
		}
	}
	station.Runs, station.Idle, station.Calm, station.Stay, station.Lacking = in.runs, in.idle, in.calm, in.stay, in.lacking
	station.Rounds, station.Items = in.rounds, in.named()
	return station, nil
}

func (in *listsInputs) here(log *Log) (*Here, error) {
	if len(in.clones) == 0 || len(in.clones) > 2 {
		return nil, Refuse("-clone-file is required, one time or two times")
	}
	if in.record == "" {
		return nil, Refuse("-record is required")
	}
	station, err := in.measuring(log, in.needed(in.served))
	if err != nil {
		return nil, err
	}
	here := &Here{Station: station, Load: Nobody{Now: time.Now}, Expected: in.expected, Writing: in.writing, Settled: in.settle, Range: in.ranged, Indexed: in.indexed, CloseRepair: in.close, Pacing: in.pacing()}
	if in.load != "" {
		raw, err := contentOf("-load-file", in.load)
		if err != nil {
			return nil, err
		}
		load := &Commands{Dir: in.dir, Log: log, Ready: in.ready}
		if err := json.Unmarshal([]byte(raw), load); err != nil {
			return nil, Fail("the file of -load-file", err)
		}
		if len(load.Load) == 0 || load.Window == "" || len(load.Judge) == 0 || load.Report == "" {
			return nil, Refuse("-load-file names no load, window, judge or report")
		}
		here.Load = load
	}
	for i := range here.Clones {
		address, err := contentOf("-clone-file", in.clones[min(i, len(in.clones)-1)])
		if err != nil {
			return nil, err
		}
		clone := &here.Clones[i]
		if clone.Config, err = pgx.ParseConfig(address); err != nil {
			return nil, Refuse("a -clone-file holds no address of a database")
		}
		if in.masked {
			if in.three != "" {
				here.Expected.Logs = SilentServer
			}
			if err := encrypted(clone.Config); err != nil {
				return nil, err
			}
		}
		clone.Name = fmt.Sprintf("clone-%d", i+1)
		if i < len(in.ids) {
			clone.Name = in.ids[i]
		}
		if i < len(in.copies) {
			clone.Copy = in.copies[i]
		}
		if i < len(in.readies) {
			if clone.Ready, err = moment("-copy-ready", in.readies[i]); err != nil {
				return nil, err
			}
		}
	}
	return here, nil
}

func (in *listsInputs) there(log *Log, out io.Writer, also Also) (*There, error) {
	raw, err := contentOf("-cluster-file", in.cluster)
	if err != nil {
		return nil, err
	}
	there := &There{
		Log: log, Out: out, Dir: in.dir, Expected: in.expected, Settled: in.settle, Range: in.ranged, Whole: in.masked && !in.trial, Indexed: in.indexed, CloseRepair: in.close, Warm: in.warm, Hourly: in.hour,
		LoadWithin: in.ready, Runs: in.runs, Deferred: in.deferred, Looks: workerLooks, StillPublic: also.StillPublic, Family: also.Family, Issue: os.Getenv("LEGION_ISSUE"), UID: os.Getenv("POD_UID"),
		Awaited: [2]Awaited{{From: in.plan.firstAt}, {From: in.plan.secondBy, By: in.plan.until}},
	}
	if in.apart {
		there.Apart = in.half
	}
	if !in.plan.secondBy.IsZero() {
		there.Awaited[0].By = in.plan.secondBy.Add(-between)
	}
	if there.Unknown, err = in.known(); err != nil {
		return nil, err
	}
	from := json.NewDecoder(strings.NewReader(raw))
	from.DisallowUnknownFields()
	if err := from.Decode(&there.Cluster); err != nil {
		return nil, Fail("the file of -cluster-file", err)
	}
	if in.masked && (there.MachineKey == "" || in.expected.Machine == "" || in.expected.SharedBuffers == 0 || in.expected.CacheSize == 0) {
		return nil, Refuse("masked clones need -expect-machine, -expect-shared-buffers, -expect-effective-cache-size and machine_key in -cluster-file")
	}
	if in.masked {
		if there.Postgres != "" {
			there.Expected.Logs = SilentServer
		}
		config, err := reach("a", "a", "a", "a", there.SSLMode)
		if err != nil {
			return nil, err
		}
		if err := encrypted(config); err != nil {
			return nil, err
		}
	}
	if there.Restored, err = in.restored(); err != nil {
		return nil, err
	}
	if err := there.complete(in.needed(there.brings)); err != nil {
		return nil, err
	}
	if there.Issue == "" || there.UID == "" {
		return nil, Refuse("-cluster-file needs LEGION_ISSUE and POD_UID, by which the program knows its own runs")
	}
	return there, nil
}

func (in *listsInputs) programs(station *Station) (Builds, error) {
	builds := Builds{}
	for _, build := range in.needed(in.served) {
		program, err := os.Open(station.Program(build))
		if err != nil {
			return nil, Fail("the server of the build "+Word(build), err)
		}
		sum := sha256.New()
		_, err = io.Copy(sum, program)
		if err := errors.Join(err, program.Close()); err != nil {
			return nil, Fail("the server of the build "+Word(build), err)
		}
		builds[build] = hex.EncodeToString(sum.Sum(nil))[:commitDigits]
	}
	return builds, nil
}

const (
	commitDigits = 40
	beatEvery    = 10 * time.Minute
)

func stepHours(all []string) (map[Word]float64, error) {
	hours := map[Word]float64{}
	for _, one := range all {
		step, value, _ := strings.Cut(one, "=")
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || !slices.Contains(everyStep, Word(step)) {
			return nil, Refuse("-step-hours is <step>=<hours>, with a letter from a to h as the step")
		}
		hours[Word(step)] = n
	}
	return hours, nil
}

func (in *listsInputs) processorsLater(log *Log) error {
	var logs [][]byte
	for _, one := range in.logs {
		raw, err := contentOf("-half-log", one)
		if err != nil {
			return err
		}
		logs = append(logs, []byte(raw))
	}
	minutes := map[string]Minutes{}
	for _, one := range in.minutes {
		half, path, _ := strings.Cut(one, "=")
		if half != "first" && half != "second" {
			return Refuse("-clone-minutes is first=<file> or second=<file>")
		}
		raw, err := contentOf("-clone-minutes", path)
		if err != nil {
			return err
		}
		more, err := ReadMinutes([]byte(raw))
		if err != nil {
			return err
		}
		if minutes[half], err = minutes[half].and(more); err != nil {
			return err
		}
	}
	verdicts, err := JudgeProcessors(log, logs, minutes["first"], minutes["second"])
	if err != nil {
		return err
	}
	log.verdicts(verdicts)
	result := Word("pass")
	for _, v := range verdicts {
		switch {
		case v.Pass || result == "fail":
		case v.By == NoProcessors, v.Open:
			result = "no result for the CPU"
		default:
			result = "fail"
		}
	}
	log.Say("part 2 is judged by the database's processors", Yes("pass", result == "pass"), Name("result", result))
	switch result {
	case "pass":
		return nil
	case "fail":
		return Unmet{PartFailed, "part 2 by the database's processors: " + result}
	}
	return Unmet{NotJudged, "part 2 by the database's processors: " + result}
}

func (in *listsInputs) storedHours(log *Log) error {
	if len(in.stored) != 2 {
		return Refuse("-judge-stored is given two times")
	}
	var all [2][]Hour
	for i, one := range in.stored {
		at := strings.LastIndex(one, "=")
		if at < 0 {
			return Refuse("-judge-stored is <record>=<build>")
		}
		raw, err := os.ReadFile(one[:at])
		if err != nil {
			return Fail("the record of -judge-stored", err)
		}
		half, err := decode(raw)
		if err != nil {
			return err
		}
		build := Build(one[at+1:])
		if all[i] = half.counted(build); len(all[i]) == 0 {
			return Refuse("the record of -judge-stored holds no hour of that build")
		}
		log.Say("stored hours", Name("as", []Word{"the original build", "the head"}[i]), Name("build", Word(all[i][0].Build)), ID("commit", half.Builds[build]), Name("clone", nameOf(half.Clone.Name)), Count("hours", len(all[i])))
	}
	return JudgeStored(log, all[0], all[1], in.noLimits)
}

// Also is what package main gives, which only it can do.
type Also struct {
	Family      func(method, path string) Route
	StillPublic func(ctx context.Context, address, list string, until time.Time) error
}

func (in *listsInputs) named() (items Items) {
	for _, name := range in.items {
		items = append(items, Word(name))
	}
	return items
}

func (in *listsInputs) options(expected map[Word]float64) Options {
	return Options{
		Runs: [2]Word{Word(in.line + "1"), Word(in.line + "2")}, Half: in.half, LoadHours: (in.warm + in.hour).Hours(),
		SkipDeletion: in.skip, Head: Build(in.head), JudgeByPages: in.pages, NoLimits: in.noLimits, Expected: expected,
		FirstCounts: in.first, Apart: in.apart, SecondBy: in.plan.secondBy, FaultsGoOn: in.goOn || in.three != "", GiveUp: in.giveUp, Beat: beatEvery,
		Trial: in.trial, WholeLoad: in.masked && !in.trial && in.three == "", OfATrial: in.ofATrial(), Three: Word(in.three), OwnAnswers: in.own, EnoughWithin: in.enough, Items: in.named(),
	}
}

// RunLists is loadgen one-source-lists.
func RunLists(ctx context.Context, fs *flag.FlagSet, parse func(*flag.FlagSet, []string) error, also Also, args []string, out io.Writer) (err error) {
	log := NewLog(out, time.Now)
	defer func() { err = log.Whole(err) }()
	var in listsInputs
	in.flags(fs)
	if err := parse(fs, args); err != nil {
		return err
	}
	if len(in.logs)+len(in.minutes) > 0 {
		return in.processorsLater(log)
	}
	if len(in.stored) > 0 {
		return in.storedHours(log)
	}
	expected, err := stepHours(in.steps)
	if err != nil {
		return err
	}
	if err := in.checked(); err != nil {
		return err
	}
	if in.attend != "" {
		station, err := in.measuring(log, nil)
		if err != nil {
			return err
		}
		station.Family = also.Family
		return (&Attendant{Station: station, Files: Folder(in.attend), Pacing: in.pacing(), Writing: in.writing, Within: in.ready}).Attend(ctx)
	}
	options := in.options(expected)
	if in.answers != "" {
		if _, err := os.ReadDir(in.answers); err != nil {
			return Fail("the directory of -answers", err)
		}
		options.Answers = func() (Answers, error) { return AnswersIn(in.answers) }
	}
	if in.cluster != "" {
		there, err := in.there(log, out, also)
		if err != nil {
			return err
		}
		options.Builds = Builds{}
		for _, build := range in.needed(there.brings) {
			options.Builds[build] = there.Images[build].Commit
		}
		options.Anew = there.Postgres != ""
		return Run(ctx, log, there, InConfigMap{there}, time.Now, options)
	}
	if in.giveUp {
		if in.record == "" {
			return Refuse("-record is required")
		}
		return Run(ctx, log, nil, InFile(in.record), time.Now, options)
	}
	here, err := in.here(log)
	if err != nil {
		return err
	}
	here.Family = also.Family
	if options.Builds, err = in.programs(here.Station); err != nil {
		return err
	}
	return Run(ctx, log, here, InFile(in.record), time.Now, options)
}
