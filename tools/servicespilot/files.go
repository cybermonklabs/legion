package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// The parts of a start (the services plan's "The parts of a start"), each a
// line {"service", "part", "seconds", "pid"} of services-start.jsonl under the test action's
// undeclared outputs: bazel/postgres/pg_server.sh writes initdb and start, pg_ready.sh healthy,
// the template helpers (daemon testpg/testdb, Envoy's two storetest packages) template, and Envoy's
// internal/testnats the four NATS parts. Those are the phases of a rules_itest Postgres service and
// of an embedded NATS server. A server that a test starts itself as a process (the infra/gcp
// cluster tests' nats-server, ompsessions' PostgreSQL 16 and PgBouncers, the broker storetest's
// ownServer, TestPGDisk's cluster, tests3's weed) has the process parts instead, which
// packages/envoy/testservicetiming writes:
// process-start, from the beginning of the server's preparation to its startup command's Start
// returning, and process-ready, from there to the first pass of its readiness check, a pair for
// each start with the pid of its startup command; and process-prepare, a preparation the test
// binary pays once outside every start. No part overlaps another, so each counts once.
// Optional server text is opaque. NATS readiness can also carry stage and cluster members.
// Rows without those fields remain readable as historical unattributed observations.
var (
	postgresParts        = []string{"initdb", "start", "healthy", "template"}
	natsParts            = []string{"nats-start", "nats-ready", "nats-jetstream", "nats-accounts"}
	phaseParts           = append(slices.Clone(postgresParts), natsParts...)
	processParts         = []string{"process-start", "process-ready", "process-prepare"}
	processServices      = []string{"postgres", "nats", "pgbouncer", "seaweedfs"}
	natsConstructorParts = []string{"nats-admission", "nats-cluster"}
)

// startTimes are one test action's parts, each summed over its lines: a target starts a server for
// each service, a template for each helper and template key, a NATS server for each server of the
// pool and each test-owned one, and a process for each server its test starts itself.
type startTimes struct {
	Parts map[string]float64
	Lines map[string]int
	// First gives each part the number of its first line in the file.
	First map[string]int
	// Processes are the servers started as processes, in the file's order, each the pair of one
	// service and pid: by its test, or by svcinit for an itest_service that writes the process parts
	// (SeaweedFS). A second server and a restart are pairs of their own, so each start counts once
	// and none is averaged with another.
	Processes []processStart
	// Prepares are its process-prepare lines, in the file's order.
	Prepares []processPrepare
	// Observations preserve each line's identity and position, including historical unattributed rows.
	Observations []timingObservation
}

// processStart is one start of a server that a test started itself: its service, the pid of its
// startup command, and the seconds of its process-start and its process-ready.
type processStart struct {
	Service      string
	Server       string
	Ordinal      int
	PID          int
	Start, Ready float64
}

// processPrepare is one process-prepare line: a preparation paid once, outside every start.
type processPrepare struct {
	Service string
	Server  string
	Ordinal int
	PID     int
	Seconds float64
}

type timingObservation struct {
	Service, Part, Server, Stage string
	Seconds                      float64
	PID, Ordinal                 int
	Members                      []string
}

func (o timingObservation) part() string {
	if o.Stage != "" {
		return "nats-" + o.Stage
	}
	return o.Part
}

// serverTiming joins attributed Postgres rows by opaque endpoint, never by a template writer's PID.
// Process restarts remain separate rows. NATS identities also include their test process's PID.
type serverTiming struct {
	Service, Server string
	PIDs, Ordinals  []int
	Members         []string
	Parts           map[string]float64
	Started         bool
}

func (s startTimes) servers() []serverTiming {
	type identity struct {
		service, server string
		pid             int
	}
	var rows []serverTiming
	joined := map[identity]int{}
	open := map[identity]int{}
	for _, o := range s.Observations {
		process := identity{o.Service, o.Server, o.PID}
		key := process
		if o.Service != "nats" {
			key.pid = 0
		}
		index, found := joined[key]
		if o.Server == "" || o.Stage == "cluster" || o.Part == "process-prepare" {
			found = false
		}
		switch o.Part {
		case "process-ready":
			index, found = open[process]
		case "process-start":
			if found {
				_, alreadyStarted := rows[index].Parts["process-start"]
				found = !alreadyStarted
			}
		}
		if !found {
			index = len(rows)
			rows = append(rows, serverTiming{Service: o.Service, Server: o.Server, Members: o.Members, Parts: map[string]float64{}})
			if o.Server != "" && o.Stage != "cluster" && o.Part != "process-prepare" {
				if _, exists := joined[key]; !exists {
					joined[key] = index
				}
			}
		}
		switch o.Part {
		case "process-start":
			open[process] = index
		case "process-ready":
			delete(open, process)
		}
		row := &rows[index]
		addOnce(&row.PIDs, o.PID)
		row.Ordinals = append(row.Ordinals, o.Ordinal)
		row.Parts[o.part()] += o.Seconds
		row.Started = row.Started || o.Part == "initdb" || o.Part == "process-start" || o.Part == "nats-start"
	}
	return rows
}

func newStartTimes() startTimes {
	return startTimes{Parts: map[string]float64{}, Lines: map[string]int{}, First: map[string]int{}}
}

// startOf is true when the file holds a whole start of the server whose pid svcinit names: the
// three Postgres phases of that pid (initdb, start and healthy), or its process-start and
// process-ready.
func (s startTimes) startOf(pid int) bool {
	if slices.ContainsFunc(s.Processes, func(p processStart) bool { return p.PID == pid }) {
		return true
	}
	for _, first := range s.Observations {
		if first.Part != "initdb" || first.PID != pid {
			continue
		}
		whole := true
		for _, part := range []string{"start", "healthy"} {
			whole = whole && slices.ContainsFunc(s.Observations, func(o timingObservation) bool {
				return o.Service == first.Service && o.Server == first.Server && o.PID == pid && o.Part == part
			})
		}
		if whole {
			return true
		}
	}
	return false
}

func (s startTimes) has(part string) bool { return s.Lines[part] > 0 }

// postgres is what the Postgres servers cost the action before and in its test: initdb, the time
// from the server's exec to its health check's first pass (healthy, which svcinit waits for; start
// is the part of it before the server first answers), and each template.
func (s startTimes) postgres() float64 {
	return s.Parts["initdb"] + s.Parts["healthy"] + s.Parts["template"]
}

// nats is what the NATS servers cost: the lines of one launch add up to the whole launch, and a
// reload that grows the accounts is its own line.
func (s startTimes) nats() float64 {
	var sum float64
	for _, part := range natsParts {
		sum += s.Parts[part]
	}
	for _, part := range natsConstructorParts {
		sum += s.Parts[part]
	}
	return sum
}

// process is what the servers the test started itself cost: each start's process-start and
// process-ready, and each preparation.
func (s startTimes) process() float64 {
	var sum float64
	for _, part := range processParts {
		sum += s.Parts[part]
	}
	return sum
}

func (s startTimes) total() float64 { return s.postgres() + s.nats() + s.process() }

// inProcess is what a result that kept the job's Postgres started in its test all the same: its
// NATS servers and the servers it started as processes.
func (s startTimes) inProcess() float64 { return s.nats() + s.process() }

// natsLines is true when the file holds a line of an embedded NATS server.
func (s startTimes) natsLines() bool {
	return slices.ContainsFunc(natsParts, s.has)
}

// hasLaunchReady requires launch readiness for each embedded server, not admission or cluster readiness.
func (s startTimes) hasLaunchReady() bool {
	if !s.has("nats-start") {
		return false
	}
	for _, o := range s.Observations {
		if o.Service != "nats" || slices.Contains(processParts, o.Part) || o.Stage == "cluster" {
			continue
		}
		if !slices.ContainsFunc(s.Observations, func(ready timingObservation) bool {
			return ready.Part == "nats-ready" && ready.Stage == "" &&
				ready.Server == o.Server && ready.PID == o.PID
		}) {
			return false
		}
	}
	return true
}

// started is true when the test started a server of service itself, with its readiness measured.
func (s startTimes) started(service string) bool {
	return slices.ContainsFunc(s.Processes, func(p processStart) bool { return p.Service == service })
}

// timingLine is true for a service, a part and a pid that a writer of the file writes: a process
// part names the startup command's pid, so that its pair can be found.
func timingLine(service, part string, pid int) bool {
	switch {
	case slices.Contains(postgresParts, part):
		return service == "postgres"
	case slices.Contains(natsParts, part):
		return service == "nats"
	case slices.Contains(processParts, part):
		return slices.Contains(processServices, service) && pid > 0
	}
	return false
}

// readTiming reads a services-start.jsonl; found is false when the file is not there. It pairs each
// process-start with the next process-ready of its service and pid, and refuses a start with no
// readiness, or a readiness with no start, naming the service and the pid: half a pair shows no
// ready server, and reading it as a whole one or as none would count a start that was not measured.
func readTiming(path string) (s startTimes, found bool, err error) {
	s = newStartTimes()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, false, nil
	} else if err != nil {
		return s, false, err
	}
	defer func() { _ = f.Close() }()
	type server struct {
		service, endpoint string
		pid               int
	}
	type opened struct{ line, index int }
	open := map[server]opened{}
	attributedNATS, unattributedNATS := false, false
	scanner := bufio.NewScanner(f)
	for n := 1; scanner.Scan(); n++ {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var line struct {
			Service string   `json:"service"`
			Part    string   `json:"part"`
			Seconds *float64 `json:"seconds"`
			PID     int      `json:"pid"`
			Server  string   `json:"server"`
			Stage   string   `json:"stage"`
			Members []string `json:"members"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			return s, true, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		if !timingLine(line.Service, line.Part, line.PID) || line.Seconds == nil || *line.Seconds < 0 {
			return s, true, fmt.Errorf("%s:%d: %q is no timing line: a service postgres with a part of %v, nats with a part of %v, or one of %v with a part of %v and its startup command's pid, and its seconds", path, n, scanner.Text(), postgresParts, natsParts, processServices, processParts)
		}
		if line.Stage != "" && (line.Service != "nats" || line.Part != "nats-ready") {
			return s, true, fmt.Errorf("%s:%d: stage is valid only on nats-ready", path, n)
		}
		if line.Service == "nats" && slices.Contains(natsParts, line.Part) {
			attributed := line.Server != "" || line.Stage != "" || len(line.Members) > 0
			attributedNATS = attributedNATS || attributed
			unattributedNATS = unattributedNATS || !attributed
			if attributedNATS && unattributedNATS {
				return s, true, fmt.Errorf("%s:%d: attributed and unattributed embedded NATS rows cannot mix", path, n)
			}
			switch line.Stage {
			case "cluster":
				if line.Server != "" || len(line.Members) < 2 {
					return s, true, fmt.Errorf("%s:%d: cluster readiness requires at least two members and no server", path, n)
				}
			case "", "admission":
				if len(line.Members) > 0 || (attributed && line.Server == "") {
					return s, true, fmt.Errorf("%s:%d: NATS launch, admission, JetStream and account rows require one server and no members", path, n)
				}
			default:
				return s, true, fmt.Errorf("%s:%d: invalid NATS readiness stage %q", path, n, line.Stage)
			}
		} else if line.Stage != "" || len(line.Members) > 0 {
			return s, true, fmt.Errorf("%s:%d: stage and members are valid only on embedded NATS readiness rows", path, n)
		}
		seconds := *line.Seconds
		key := server{line.Service, line.Server, line.PID}
		switch line.Part {
		case "process-start":
			if at, ok := open[key]; ok {
				return s, true, fmt.Errorf("%s:%d: the process-start of %s pid %d at line %d has no process-ready before this next process-start of it: a start without its readiness is no ready server", path, n, key.service, key.pid, at.line)
			}
			open[key] = opened{line: n, index: len(s.Processes)}
			s.Processes = append(s.Processes, processStart{Service: line.Service, Server: line.Server, Ordinal: n, PID: line.PID, Start: seconds})
		case "process-ready":
			at, ok := open[key]
			if !ok {
				return s, true, fmt.Errorf("%s:%d: the process-ready of %s pid %d follows no process-start of it: a readiness without its start measures no start", path, n, key.service, key.pid)
			}
			s.Processes[at.index].Ready = seconds
			delete(open, key)
		case "process-prepare":
			s.Prepares = append(s.Prepares, processPrepare{Service: line.Service, Server: line.Server, Ordinal: n, PID: line.PID, Seconds: seconds})
		}
		observation := timingObservation{Service: line.Service, Part: line.Part, Server: line.Server, Stage: line.Stage,
			Seconds: seconds, PID: line.PID, Ordinal: n, Members: line.Members}
		s.Observations = append(s.Observations, observation)
		s.Parts[observation.part()] += seconds
		s.Lines[line.Part]++
		if s.First[line.Part] == 0 {
			s.First[line.Part] = n
		}
	}
	if err := scanner.Err(); err != nil {
		return s, true, err
	}
	if len(open) > 0 {
		// Each open start once, in the file's order.
		var halves []string
		for i, p := range s.Processes {
			if at := open[server{p.Service, p.Server, p.PID}]; at.index == i && at.line > 0 {
				halves = append(halves, fmt.Sprintf("%s:%d: the process-start of %s pid %d has no process-ready", path, at.line, p.Service, p.PID))
			}
		}
		return s, true, fmt.Errorf("%s: a start without its readiness is no ready server", strings.Join(halves, "; "))
	}
	return s, true, nil
}

// startedService is an itest_service that svcinit started for a service_test, with the pid of the
// process it started (0 when its test.log names none).
type startedService struct {
	Label string
	PID   int
}

// svcinit's lines in a service_test's test.log (testdata/captured/pod-files-service-smoke/test.txt
// and testdata/synthetic/test-svcinit.txt, captures): "<time> Starting @@<label> [<args>]" when it
// starts an itest_service, and "<time> <kind> Healthchecking @@<label> (pid <n>) : <check>" at each
// run of its health check (CMD for Postgres's pg_ready, HTTP for SeaweedFS's S3 port), each label
// in ANSI colour escapes, which svcinitColour takes out first.
var (
	svcinitColour = regexp.MustCompile("\x1b\\[[0-9;]*m")
	svcinitStart  = regexp.MustCompile(`^\d\d:\d\d:\d\d\.\d+ Starting @{0,2}(//\S+)(?: |$)`)
	svcinitHealth = regexp.MustCompile(`^\d\d:\d\d:\d\d\.\d+ [A-Z]+ Healthchecking @{0,2}(//\S+) \(pid (\d+)\)`)
)

// readSvcinit reads the itest_services svcinit started from a service_test's test.log, in the order
// it started them, each with the pid its health check names.
func readSvcinit(path string) ([]startedService, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var started []startedService
	pids := map[string]int{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		text := svcinitColour.ReplaceAllString(scanner.Text(), "")
		if m := svcinitStart.FindStringSubmatch(text); m != nil {
			if !slices.ContainsFunc(started, func(s startedService) bool { return s.Label == m[1] }) {
				started = append(started, startedService{Label: m[1]})
			}
		} else if m := svcinitHealth.FindStringSubmatch(text); m != nil && pids[m[1]] == 0 {
			pids[m[1]], _ = strconv.Atoi(m[2])
		}
	}
	for i := range started {
		started[i].PID = pids[started[i].Label]
	}
	return started, scanner.Err()
}

// processTag starts each tag by which a target declares that one of its top-level tests starts a
// server itself as a process: starts-process:<service>:<TestName>, the service one of
// processServices and TestName a top-level Go test (no subtest: a declaration counts once for the
// test, whatever it starts in its subtests). Each such test that passes in an action starts at
// least one server of that service and writes its process-start and process-ready; one tag covers
// a test that starts several, or restarts one. A go_test_part takes its of's tags unless it gives
// its own, so a part whose -test.run leaves the test out holds the tag and runs no such test, and a
// part that gives its own tags must repeat the tag of each such test it runs.
const processTag = "starts-process:"

// topLevelTest accepts the names go test discovers: a Go identifier beginning with Test and not
// followed by a lowercase letter. This also refuses a subtest path or a misspelled tag value.
func topLevelTest(name string) bool {
	if !token.IsIdentifier(name) || !strings.HasPrefix(name, "Test") {
		return false
	}
	for _, r := range name[len("Test"):] {
		return !unicode.IsLower(r)
	}
	return true
}

// declaredStarts reads a target's processTag tags: each service and the top-level tests that start
// a server of it, and the tags with the prefix that are no such declaration.
func declaredStarts(tags []string) (map[string][]string, []string) {
	declared := map[string][]string{}
	var bad []string
	for _, tag := range tags {
		rest, ok := strings.CutPrefix(tag, processTag)
		if !ok {
			continue
		}
		service, test, ok := strings.Cut(rest, ":")
		if !ok || !topLevelTest(test) || !slices.Contains(processServices, service) {
			bad = append(bad, tag)
			continue
		}
		list := declared[service]
		addOnce(&list, test)
		declared[service] = list
	}
	return declared, bad
}

// cases are the test cases of one test.xml: those that ran (failed ones among them), those that
// skipped with the reason each gave, and those that failed.
type cases struct {
	Ran, Failed map[string]bool
	Skipped     map[string]string
}

// readCases reads the test cases of a test.xml (rules_go writes one <testsuite> for each top-level
// test, a <testcase> for each test and subtest, and <skipped> in a case that skipped, whose
// message and text hold the test's output, its t.Skip reason among it).
func readCases(path string) (cases, error) {
	c := cases{Ran: map[string]bool{}, Failed: map[string]bool{}, Skipped: map[string]string{}}
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer func() { _ = f.Close() }()
	dec := xml.NewDecoder(f)
	name, skipped, failed, inSkipped := "", false, false, false
	var reason strings.Builder
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return c, nil
		} else if err != nil {
			return c, fmt.Errorf("%s: %w", path, err)
		}
		switch t := token.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "testcase":
				name, skipped, failed = "", false, false
				reason.Reset()
				for _, attr := range t.Attr {
					if attr.Name.Local == "name" {
						name = attr.Value
					}
				}
			case "skipped":
				skipped, inSkipped = true, true
				for _, attr := range t.Attr {
					if attr.Name.Local == "message" {
						reason.WriteString(attr.Value + "\n")
					}
				}
			case "failure", "error":
				failed = true
			}
		case xml.CharData:
			if inSkipped {
				reason.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "skipped":
				inSkipped = false
			case "testcase":
				if name == "" {
					break
				}
				if failed {
					c.Failed[name] = true
				}
				if skipped {
					c.Skipped[name] = reason.String()
				} else {
					c.Ran[name] = true
				}
			}
		}
	}
}

// member is one line of the inventory's member list.
type member struct {
	Label   string
	Classes []string
}

func (m member) is(class string) bool { return slices.Contains(m.Classes, class) }

// postgres is true for a target that takes a Postgres server: one that may wait on the job's.
func (m member) postgres() bool { return m.is("postgres") }

// natsLike is true for a target whose NATS server runs in its own process: a NATS member, or a
// version-harness target, which embeds a server of another version. A member of the no-service
// class is neither, whatever classes its dependencies give it: its selected tests start no server,
// so it owns no NATS start and is judged on the class's proof alone (noService).
func (m member) natsLike() bool { return !m.noService() && (m.is("nats") || m.is("version-harness")) }

// inside is true for a target that takes neither a Postgres nor a NATS server and starts its servers
// itself from its runfiles, inside its test (the runfiles-binary class alone, such as tests3_test).
// Only a server it started measures its start: a process's pair of lines, or the Postgres phases
// of a service_test of its own. A result with neither measured no start, which is not a start of 0.
func (m member) inside() bool { return m.is("runfiles-binary") && !m.postgres() && !m.natsLike() }

// noService is true for a member whose selected tests need no running server (the inventory's
// no-service class, from the tag no-test-services): it keeps the classes its dependencies give it,
// and it starts, measures and waits for nothing.
func (m member) noService() bool { return m.is("no-service") }

func (m member) services() string { return strings.Join(m.Classes, ", ") }

var memberClasses = []string{"postgres", "nats", "version-harness", "runfiles-binary", "no-service"}

// readMembers reads `bash bazel/services-inventory.sh --members`: a label and its classes, separated
// by a tab, on each line. A wrapped member is three targets (bazel/go/defs.bzl, go_test with
// services): the go_test <name>_inner, which the inventory's classes hold; the sh_test <name>_run,
// which runs it; and the service_test <name>, whose service reaches the pinned Postgres and so puts
// it in the runfiles-binary class. Bazel runs only <name>, so the three lines are one member <name>
// with the classes of each, in memberClasses' order. Keeping one line's classes would make a
// wrapped Postgres member a target that starts its servers itself.
func readMembers(path string) ([]member, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var lines []member
	inner := map[string]bool{}
	for n, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		label, classes, ok := strings.Cut(line, "\t")
		m := member{Label: normalizeLabel(label), Classes: strings.Split(classes, ",")}
		if !ok || !strings.HasPrefix(m.Label, "//") || slices.ContainsFunc(m.Classes, func(c string) bool { return !slices.Contains(memberClasses, c) }) {
			return nil, fmt.Errorf("%s:%d: %q is no member line: a label, a tab and its classes of %v separated by commas", path, n+1, line, memberClasses)
		}
		if name, ok := strings.CutSuffix(m.Label, "_inner"); ok {
			m.Label = name
			inner[name] = true
		}
		lines = append(lines, m)
	}
	var members []member
	at := map[string]int{}
	for _, m := range lines {
		// A _run is the wrapper's only where its _inner is a line too.
		if name, ok := strings.CutSuffix(m.Label, "_run"); ok && inner[name] {
			m.Label = name
		}
		i, ok := at[m.Label]
		if !ok {
			i = len(members)
			at[m.Label] = i
			members = append(members, member{Label: m.Label})
		}
		for _, class := range m.Classes {
			addOnce(&members[i].Classes, class)
		}
	}
	for _, m := range members {
		slices.SortFunc(m.Classes, func(x, y string) int {
			return cmp.Compare(slices.Index(memberClasses, x), slices.Index(memberClasses, y))
		})
	}
	return members, nil
}

func memberIndex(members []member) map[string]member {
	index := map[string]member{}
	for _, m := range members {
		index[m.Label] = m
	}
	return index
}

// keptLine is one line of bazel/go/services-kept.txt: <label>\t<service>\t<bar>.
type keptLine struct {
	Number int
	Text   string
	Fields []string
}

// readKept reads the kept file; a missing file is empty.
func readKept(path string) ([]keptLine, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	var lines []keptLine
	for n, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, keptLine{Number: n + 1, Text: line, Fields: strings.Split(line, "\t")})
	}
	return lines, nil
}

// exceptions are the lines of bazel/go/services-r10-exceptions.txt, R10's exceptions: each names an
// image-subject test that keeps Docker in a no-sandbox target of its own, starts no service and
// takes no service URL from the job, by the approved test-isolation spec version its hash names.
type exceptions struct {
	File    string            // the file's name, as the record gives it
	Version map[string]string // each label's spec version, sha256:<64 hex digits>
}

// specVersion is the content hash of a spec version, as an exceptions line gives it.
var specVersion = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// readExceptions reads the exceptions file; a missing file is empty. Each line that does not start
// with # is <label> docker-subject <spec version>, three fields separated by spaces; a file with any
// other line is refused, each such line named, and no record is written over it.
func readExceptions(path string) (exceptions, error) {
	e := exceptions{File: filepath.Base(path), Version: map[string]string{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return e, nil
	} else if err != nil {
		return e, err
	}
	if len(data) == 0 {
		return e, nil
	}
	var bad []string
	for n, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		var why string
		switch fields := strings.Split(line, " "); {
		case len(fields) != 3:
			why = plural(len(fields), "field") + " separated by spaces, not 3"
		case fields[1] != "docker-subject":
			why = fmt.Sprintf("its route is %q, not docker-subject", fields[1])
		case !specVersion.MatchString(fields[2]):
			why = fmt.Sprintf("its spec version %q is not sha256: and 64 hex digits", fields[2])
		default:
			e.Version[fields[0]] = fields[2]
			continue
		}
		bad = append(bad, fmt.Sprintf("%s:%d %q is not <label> docker-subject sha256:<64 hex digits>: %s", e.File, n+1, line, why))
	}
	if len(bad) > 0 {
		return e, fmt.Errorf("%s holds %d line(s) that name no exception, so no record is written:\n  %s", e.File, len(bad), strings.Join(bad, "\n  "))
	}
	return e, nil
}

// waitingTarget is a Postgres target the record names as waiting, with the service it keeps on the
// job and the bar that keeps it there, in the kept file's form.
type waitingTarget struct {
	Service, Bar string
}

// checkKept answers each disagreement between the kept file and the targets the record names as
// waiting: the file lists exactly those, each once, with the service and the bar the record names.
func checkKept(file string, lines []keptLine, waiting map[string]waitingTarget) []string {
	var failures []string
	listed := map[string]int{}
	for _, line := range lines {
		where := fmt.Sprintf("%s:%d", file, line.Number)
		if len(line.Fields) != 3 || !strings.HasPrefix(line.Fields[0], "//") {
			failures = append(failures, fmt.Sprintf("%s %q is not <label>\\t<service>\\t<bar>, three fields separated by tabs", where, line.Text))
			continue
		}
		label, service, bar := line.Fields[0], line.Fields[1], line.Fields[2]
		if earlier, ok := listed[label]; ok {
			failures = append(failures, fmt.Sprintf("%s names %s again, after line %d", where, label, earlier))
			continue
		}
		listed[label] = line.Number
		want, ok := waiting[label]
		switch {
		case !ok:
			failures = append(failures, fmt.Sprintf("%s names %s, which the record does not name as waiting: a target that moves, or that the pilot has not measured, keeps no line", where, label))
		case service != want.Service:
			failures = append(failures, fmt.Sprintf("%s gives %s the service %s, and the record names %s", where, label, service, want.Service))
		case bar != want.Bar:
			failures = append(failures, fmt.Sprintf("%s gives %s the bar %q, and the record names %q", where, label, bar, want.Bar))
		}
	}
	labels := make([]string, 0, len(waiting))
	for label := range waiting {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	for _, label := range labels {
		if _, ok := listed[label]; !ok {
			failures = append(failures, fmt.Sprintf("%s waits in the record, with the service %s and the bar %q, and %s has no line for it", label, waiting[label].Service, waiting[label].Bar, file))
		}
	}
	return failures
}
