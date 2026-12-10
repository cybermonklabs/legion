package cijobs

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// tally counts one value by the minute of each event inside a half-open window.
type tally struct{ minutes map[int]float64 }

func (w ReadingWindow) holds(at time.Time) bool {
	return !at.IsZero() && !at.Before(w.From) && at.Before(w.To)
}
func (t *tally) add(w ReadingWindow, at time.Time, n float64) bool {
	if !w.holds(at) {
		return false
	}
	if t.minutes == nil {
		t.minutes = map[int]float64{}
	}
	t.minutes[int(at.Sub(w.From)/time.Minute)] += n
	return true
}
func (t *tally) total() float64 {
	sum := 0.0
	for _, minute := range slices.Sorted(maps.Keys(t.minutes)) {
		sum += t.minutes[minute]
	}
	return sum
}

type componentSpec struct {
	Axis, Name            string
	CountMark, TimingMark string
	Basis, Source         string
}

const (
	sourceJobs      = "GitHub job records: GET repos/<repository>/actions/runs/<run>/jobs?filter=all and .../attempts/<n>/jobs, every page, in uploaded raw parts"
	sourceRuns      = "GitHub run records: GET repos/<repository>/actions/runs?created=<range>, every page, and .../runs/<run>/attempts/<n>, in uploaded raw parts"
	sourceApprovals = "GitHub review history: GET repos/<repository>/actions/runs/<run>/approvals, with environments, deployments and deployment statuses, in uploaded raw parts"
	sourceChecks    = "GitHub check runs of sampled heads: GET repos/<repository>/commits/<sha>/check-suites and check-suites/<suite>/check-runs?filter=all, every page, in uploaded raw parts"
	// DeliveryBasis is why no count here is a recorded delivery.
	DeliveryBasis = "Counts and times are read from GitHub's records. That GitHub sends one delivery of each action for each record is its documented behaviour, and that the configured App is subscribed to the event is a model assumption; no delivery is recorded."

	waitingJoined   = "approval entries joined to jobs"
	waitingUnjoined = "approval entries without a joined job"
	actionsJobs     = "Actions jobs"
	otherApps       = "other Apps' sampled heads"
	jobRecords      = "job records"
)

// componentSpecs is every part of every CI axis with its provenance. A count read from a
// record is MEASURED; a count or time that rests on a stated assumption is MODEL.
var componentSpecs = []componentSpec{
	{"workflow_job.queued", jobRecords, Measured, Measured, "One queued at each job record's created_at (P9).", sourceJobs},
	{"workflow_job.waiting", waitingJoined, Measured, Model, "Each collected job once whose deployment status URL names it, where a non-empty approval entry of its run names the deployment's environment; timed at that deployment's created_at, a model of the waiting time (P10).", sourceApprovals},
	{"workflow_job.waiting", waitingUnjoined, Model, Model, "One waiting for each non-empty approval entry naming a reviewer environment of its repository that no deployment status joins to a collected job, whether deployments were refused or unmatched; timed at a matching deployment's created_at, else the run's run_started_at, else its created_at (P10). No count comes from environment use or a wait timer.", sourceApprovals},
	{"workflow_job.in_progress", "started job records", Measured, Measured, "One in_progress at the recorded started_at of each job that was not skipped (P9).", sourceJobs},
	{"workflow_job.in_progress", "skipped job records", Model, Measured, "A skipped job's in_progress at its recorded started_at: no recorded delivery shows that GitHub sends this action for a skipped job (P9).", sourceJobs},
	{"workflow_job.in_progress", "never-started job records", Model, Model, "A job with no started_at gives no in_progress; that GitHub sends none is a model assumption (P9). records counts such jobs created in the window.", sourceJobs},
	{"workflow_job.completed", jobRecords, Measured, Measured, "One completed at each job record's completed_at; a job with no completed_at gives none (P9).", sourceJobs},
	{"check_run.created", actionsJobs, Measured, Measured, "One Actions check run created for each job record, at the job's created_at (P11).", sourceJobs},
	{"check_run.created", otherApps, Model, Model, "Other Apps' check runs of up to 200 heads drawn with a fixed seed from the repository's deduplicated SHA frame, each weighted H/S; created is timed at started_at (else completed_at), since a check run record holds no creation time (P11). Check runs of deleted or force-replaced history that no retained ref, run or pull request names cannot be read: the model covers the retained frame and asserts no zero for what it cannot see.", sourceChecks},
	{"check_run.completed", actionsJobs, Measured, Measured, "One Actions check run completed for each job record with a completed_at, at that time (P11).", sourceJobs},
	{"check_run.completed", otherApps, Model, Measured, "Other Apps' sampled check runs with a completed_at, each weighted H/S (P11). Superseded runs of the same App and name count too.", sourceChecks},
	{"workflow_run.requested", "first attempts", Measured, Measured, "One requested for each run, at its created_at: GitHub sends requested for the first attempt alone (P11).", sourceRuns},
	{"workflow_run.in_progress", "attempt records", Measured, Measured, "One in_progress for each attempt at its run_started_at, the latest from the run list and each earlier one from its own attempt record (P11).", sourceRuns},
	{"workflow_run.completed", "attempt records", Measured, Measured, "One completed for each attempt whose status is completed, at its updated_at (P11).", sourceRuns},
}

type countKey struct{ Axis, Component string }

type componentRule struct {
	componentSpec
	countID, timingID string
}

var componentRules = func() map[countKey]componentRule {
	rules := make(map[countKey]componentRule, len(componentSpecs))
	for _, spec := range componentSpecs {
		id := spec.Axis + "#" + spec.Name
		rules[countKey{spec.Axis, spec.Name}] = componentRule{spec, id + "#count", id + "#timing"}
	}
	return rules
}()

// subjectSet holds the distinct full topics of counted messages, each by its SHA-256. A large
// installation counts millions of topics and only their number is reported, so the set keeps a
// 32-byte digest rather than the topic string.
type subjectSet map[[sha256.Size]byte]struct{}

func (s subjectSet) add(subject string) { s[sha256.Sum256([]byte(subject))] = struct{}{} }

// sourceTable interns the InputSources one repository's replay holds in its sets. The replay of
// a large installation holds tens of millions of set members over far fewer distinct sources,
// so each set keeps a 4-byte index into this table rather than the 56-byte source.
type sourceTable struct {
	index   map[InputSource]uint32
	sources []InputSource
}

// intern is source's index in the table, which takes source on its first use.
func (t *sourceTable) intern(source InputSource) uint32 {
	if i, ok := t.index[source]; ok {
		return i
	}
	if uint64(len(t.sources)) > math.MaxUint32 {
		panic("one repository's replay holds more distinct input sources than a uint32 indexes")
	}
	if t.index == nil {
		t.index = map[InputSource]uint32{}
	}
	i := uint32(len(t.sources))
	t.index[source] = i
	t.sources = append(t.sources, source)
	return i
}

type replayUse struct {
	UsedInput
	// sources indexes the repository's sourceTable.
	sources   map[uint32]struct{}
	published *UsedInput
}

type replayUses map[string]*replayUse

func (uses replayUses) add(table *sourceTable, id, purpose, mark, reason string, count, timing, size bool, sources []InputSource) {
	use := uses[id]
	if use == nil {
		use = &replayUse{UsedInput: UsedInput{ID: id, Purpose: purpose, Mark: mark, Reason: reason, CountUse: count, TimingUse: timing, SizeOrWeightUse: size}, sources: map[uint32]struct{}{}}
		uses[id] = use
	}
	for _, source := range sources {
		use.sources[table.intern(source)] = struct{}{}
	}
}

// public is each use as the inventory publishes it, built on the use's first call: its sources
// become edges of the evidence, and SourceCount counts them.
func (uses replayUses) public(edges *inputEdges, ids *opaqueIDs, repository string) []UsedInput {
	out := make([]UsedInput, 0, len(uses))
	for _, saved := range uses {
		if saved.published != nil {
			out = append(out, *saved.published)
			continue
		}
		use := saved.UsedInput
		use.ID = ids.id("input", repository+"#"+use.ID)
		use.SourceCount = len(saved.sources)
		edges.add(use.ID, saved.sources)
		saved.published = &use
		out = append(out, use)
	}
	slices.SortFunc(out, func(a, b UsedInput) int { return strings.Compare(a.ID, b.ID) })
	return out
}

type runCause struct {
	Code, Text string
	Run        int64
	Seq        uint64
}
type earlyRun struct {
	ID      int64
	Created time.Time
}
type waitingRecord struct {
	WaitingModel
	run int64
}

// repoCounts is one repository's tallies, records and size samples.
type repoCounts struct {
	parts   map[countKey]*tally
	records map[countKey]int
	sizes   map[string]*sizeSample
	// byCreated counts the job axes at created_at alone, the mistake the verifier names.
	byCreated        map[string]float64
	runs, attempts   int
	early            []earlyRun
	waiting          []waitingRecord
	entries          int
	runCauses        []runCause
	copies           *RepoCopies
	refused          []DeploymentRefusal
	calls            []PrivateCall
	uses             map[countKey]replayUses
	sizeUses         map[countKey]replayUses
	sources          []InputSource
	repositorySource InputSource
	frameSources     []InputSource
	// modelTopics counts messages whose record is not collected, each a distinct MODEL topic;
	// subjectUses holds the inputs the topic of an Actions check-run copy used.
	modelTopics     float64
	subjectUses     replayUses
	weighted        map[countKey]*weightedSample
	representatives map[string][]sizeRepresentative
	active          countKey
	weight          float64
	sizeRecord      InputSource
	subjects        subjectSet
	// table interns the sources that uses, sizeUses, subjectUses and weighted hold.
	table sourceTable
	// stream receives each counted message's retained record for the private encoder input; it
	// is nil outside that pass, which alone keeps record bytes (sizeRaw, raw) past their answer,
	// each compressed as a keptRecord.
	stream  *repoStream
	sizeRaw keptRecord
	at      time.Time
}

func newRepoCounts() *repoCounts {
	return &repoCounts{parts: map[countKey]*tally{}, records: map[countKey]int{}, sizes: map[string]*sizeSample{}, byCreated: map[string]float64{}, uses: map[countKey]replayUses{}, sizeUses: map[countKey]replayUses{}, weighted: map[countKey]*weightedSample{}, representatives: map[string][]sizeRepresentative{}, subjects: subjectSet{}, subjectUses: replayUses{}}
}

func (c *repoCounts) useRule(axis, component string) {
	key := countKey{axis, component}
	if c.uses[key] == nil {
		c.uses[key] = replayUses{}
	}
	spec := componentRules[key]
	c.uses[key].add(&c.table, spec.countID, "count", spec.CountMark, spec.Basis, true, false, false, c.sources)
	c.uses[key].add(&c.table, spec.timingID, "timing", spec.TimingMark, spec.Basis, false, true, false, c.sources)
}
func (c *repoCounts) add(w ReadingWindow, axis, component string, at time.Time, n float64) bool {
	// Selection and window placement use their inputs even if no tally entry survives.
	c.useRule(axis, component)
	k := countKey{axis, component}
	t := c.parts[k]
	if t == nil {
		t = &tally{}
		c.parts[k] = t
	}
	if !t.add(w, at, n) {
		return false
	}
	c.records[k]++
	c.active, c.weight, c.at = k, n, at
	if c.stream != nil && component == actionsJobs {
		c.stream.actions[axis] += n
	}
	return true
}
func (c *repoCounts) size(template, axis string, record, repository int, subject string) {
	body, err := payloadSize(template, record, repository)
	if err != nil {
		return
	}
	c.bodySize(template, axis, body, subject)
}

// bodySize records an already computed body length without rebuilding its bytes.
func (c *repoCounts) bodySize(template, axis string, body int, subject string) {
	if c.sizeUses[c.active] == nil {
		c.sizeUses[c.active] = replayUses{}
	}
	uses := c.sizeUses[c.active]
	id := axis + "#" + c.active.Component + "#payload-template#" + template
	if uses[id] == nil {
		uses.add(&c.table, id, "payload-template", Model, "Rebuild the payload with octokit/webhooks@"+OctokitCommit+" template "+template+" and the collected record and repository.", false, false, true, nil)
	}
	for _, source := range c.sources {
		uses[id].sources[c.table.intern(source)] = struct{}{}
	}
	if c.repositorySource.Seq != 0 {
		uses[id].sources[c.table.intern(c.repositorySource)] = struct{}{}
	}
	uses.add(&c.table, axis+"#"+c.active.Component+"#stored-framing", "stored-framing", Model, StoredBasis, false, false, true, c.sources)
	s := c.sizes[axis]
	if s == nil {
		s = &sizeSample{}
		c.sizes[axis] = s
	}
	s.add(body, len(subject)+StoredHeaderBytes(subject))
	if !strings.HasPrefix(axis, "check_run.") || c.active.Component != actionsJobs {
		// A message whose record is collected has its own exact topic; the others are counted as
		// MODEL topics by their represented mass.
		if c.active.Component != otherApps && c.active.Component != waitingUnjoined {
			c.subjects.add(subject)
		}
		if c.weighted[c.active] == nil {
			c.weighted[c.active] = &weightedSample{table: &c.table}
		}
		c.weighted[c.active].add(body+len(subject)+StoredHeaderBytes(subject), c.weight, c.sizeRecord)
		if c.stream != nil {
			c.stream.emit(axis, c.active.Component, c.weight, c.sizeRecord, c.sizeRaw, c.at, c.active.Component == waitingUnjoined)
		}
	}
}

// record names the retained record a following size sample is of.
func (c *repoCounts) record(source InputSource, raw keptRecord) {
	c.sizeRecord, c.sizeRaw = source, raw
}

// keep is a record's own bytes, compressed, where the encoder-input pass needs them, and nothing
// otherwise.
func (c *repoCounts) keep(raw []byte) keptRecord {
	if c.stream == nil {
		return nil
	}
	return c.stream.w.pack(raw)
}

type sizeRepresentative struct {
	stored int
	source InputSource
}

type jobEvidence struct {
	created, started, completed time.Time
	conclusion                  string
	sizes                       recordSizes
	source                      InputSource
	checkRun                    int64
	raw                         keptRecord
}
type attemptEvidence struct {
	started, updated time.Time
	status           string
	size             int
	source           InputSource
	raw              keptRecord
}
type runEvidence struct {
	attempt                   int
	created, started, updated time.Time
	status                    string
	size                      int
	jobs                      map[int64]jobEvidence
	attempts                  map[int]attemptEvidence
	approvals                 []approvalEntry
	source                    InputSource
	raw                       keptRecord
}
type approvalEntry struct {
	names  []string
	ids    []int64
	source InputSource
}
type deploymentEvidence struct {
	environment string
	created     time.Time
	source      InputSource
}
type statusEvidence struct {
	deployment int64
	urls       [2]string
	source     InputSource
}
type checkEvidence struct {
	app                string
	started, completed time.Time
	size               int
	source             InputSource
	raw                keptRecord
}

// repoEvidence is what one repository's raw answers hold, kept only as long as a rule needs it.
type repoEvidence struct {
	name         string
	repository   int
	runs         map[int64]*runEvidence
	envIDs       map[string]int64
	deployments  map[int64]deploymentEvidence
	statuses     []statusEvidence
	checks       map[int64]checkEvidence
	scratch      bytes.Buffer
	source       InputSource
	inputs       []InputSource
	envSources   []InputSource
	joinSources  []InputSource
	enumerations map[string][]InputSource
}

func newRepoEvidence(name string) *repoEvidence {
	return &repoEvidence{name: name, runs: map[int64]*runEvidence{}, envIDs: map[string]int64{}, deployments: map[int64]deploymentEvidence{}, checks: map[int64]checkEvidence{}, enumerations: map[string][]InputSource{}}
}

func parseTime(raw *string) time.Time {
	if raw == nil || *raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, *raw)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// observe keeps what the counting rules read from one answer the collection cursor accepted.
func (r *repoEvidence) observe(w ReadingWindow, q Request, a Answer, c *repoCounts) error {
	if q.Purpose == "deployments" || q.Purpose == "deployment-statuses" {
		r.joinSources = append(r.joinSources, r.source)
	}
	if a.Status < 200 || a.Status >= 300 || a.Error != "" {
		if q.Purpose == "deployments" || q.Purpose == "deployment-statuses" {
			var body struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(a.Body, &body)
			message := body.Message
			if message == "" {
				message = strings.TrimSpace(a.BodyText + a.Error)
			}
			c.refused = append(c.refused, DeploymentRefusal{Purpose: q.Purpose, Environment: q.Environment, Seq: a.Seq, Status: a.Status, Cause: "deployments refused", Message: message, AcceptedPermissions: a.Header.Get("X-Accepted-Github-Permissions")})
			c.calls = append(c.calls, PrivateCall{Repository: r.name, Seq: a.Seq, Call: a.Call})
		}
		return nil
	}
	// Keep successful enumeration answers as the basis of empty-frame/sample decisions.
	r.inputs = append(r.inputs, r.source)
	r.enumerations[q.Purpose] = append(r.enumerations[q.Purpose], r.source)
	switch q.Purpose {
	case "environments":
		r.envSources = append(r.envSources, r.source)
		var b struct {
			Environments []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"environments"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		for _, e := range b.Environments {
			r.envIDs[e.Name] = e.ID
		}
	case "runs":
		var b struct {
			Runs []json.RawMessage `json:"workflow_runs"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		for _, raw := range b.Runs {
			var run struct {
				ID         int64           `json:"id"`
				Attempt    int             `json:"run_attempt"`
				Created    *string         `json:"created_at"`
				Started    *string         `json:"run_started_at"`
				Updated    *string         `json:"updated_at"`
				Status     string          `json:"status"`
				Repository json.RawMessage `json:"repository"`
			}
			if err := json.Unmarshal(raw, &run); err != nil {
				return err
			}
			if r.repository == 0 && len(run.Repository) > 0 {
				n, err := compactLen(run.Repository, &r.scratch)
				if err != nil {
					return err
				}
				r.repository = n
				c.repositorySource = r.source
				c.repositorySource.Record = fmt.Sprintf("run:%d:repository", run.ID)
			}
			if c.stream != nil && c.stream.runList == nil && len(run.Repository) > 0 {
				source := r.source
				source.Record = fmt.Sprintf("run:%d:repository", run.ID)
				c.stream.fromRunList(run.Repository, source)
			}
			updated := parseTime(run.Updated)
			if updated.Before(w.From) {
				continue
			}
			size, err := compactLen(raw, &r.scratch)
			if err != nil {
				return err
			}
			source := r.source
			source.Record = fmt.Sprintf("run:%d", run.ID)
			r.runs[run.ID] = &runEvidence{attempt: max(run.Attempt, 1), created: parseTime(run.Created), started: parseTime(run.Started), updated: updated, status: run.Status, size: size, jobs: map[int64]jobEvidence{}, attempts: map[int]attemptEvidence{}, source: source, raw: c.keep(raw)}
		}
	case "jobs", "attempt-jobs":
		var b struct {
			Jobs []json.RawMessage `json:"jobs"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		run := r.runs[q.RunID]
		if run == nil {
			return fmt.Errorf("job records name run %d that discovery did not list", q.RunID)
		}
		for _, raw := range b.Jobs {
			var job struct {
				ID          int64           `json:"id"`
				Created     *string         `json:"created_at"`
				Started     *string         `json:"started_at"`
				Completed   *string         `json:"completed_at"`
				Conclusion  *string         `json:"conclusion"`
				CheckRunURL json.RawMessage `json:"check_run_url"`
			}
			if err := json.Unmarshal(raw, &job); err != nil {
				return err
			}
			sizes, err := jobRecordSizes(raw, &r.scratch)
			if err != nil {
				return err
			}
			e := jobEvidence{created: parseTime(job.Created), started: parseTime(job.Started), completed: parseTime(job.Completed), sizes: sizes, raw: c.keep(raw)}
			e.checkRun = checkRunID(job.CheckRunURL)
			e.source = r.source
			e.source.Record = fmt.Sprintf("job:%d", job.ID)
			if job.Conclusion != nil {
				e.conclusion = *job.Conclusion
			}
			run.jobs[job.ID] = e
		}
	case "run-attempt":
		var b struct {
			Started *string `json:"run_started_at"`
			Updated *string `json:"updated_at"`
			Status  string  `json:"status"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		size, err := compactLen(a.Body, &r.scratch)
		if err != nil {
			return err
		}
		if run := r.runs[q.RunID]; run != nil {
			source := r.source
			source.Record = fmt.Sprintf("run:%d:attempt:%d", q.RunID, q.Attempt)
			run.attempts[q.Attempt] = attemptEvidence{started: parseTime(b.Started), updated: parseTime(b.Updated), status: b.Status, size: size, source: source, raw: c.keep(a.Body)}
		}
	case "approvals":
		var rows []struct {
			Environments []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"environments"`
		}
		if err := json.Unmarshal(a.Body, &rows); err != nil {
			return err
		}
		run := r.runs[q.RunID]
		if run == nil {
			return fmt.Errorf("approval history names run %d that discovery did not list", q.RunID)
		}
		for i, row := range rows {
			e := approvalEntry{source: r.source}
			e.source.Record = fmt.Sprintf("run:%d:approval:%d", q.RunID, i)
			for _, env := range row.Environments {
				e.names = append(e.names, env.Name)
				e.ids = append(e.ids, env.ID)
			}
			run.approvals = append(run.approvals, e)
		}
	case "deployments":
		var rows []struct {
			ID          int64   `json:"id"`
			Created     *string `json:"created_at"`
			Environment string  `json:"environment"`
		}
		if err := json.Unmarshal(a.Body, &rows); err != nil {
			return err
		}
		for _, row := range rows {
			env := row.Environment
			if env == "" {
				env = q.Environment
			}
			source := r.source
			source.Record = fmt.Sprintf("deployment:%d", row.ID)
			r.deployments[row.ID] = deploymentEvidence{environment: env, created: parseTime(row.Created), source: source}
		}
	case "deployment-statuses":
		var rows []struct {
			LogURL    string `json:"log_url"`
			TargetURL string `json:"target_url"`
		}
		if err := json.Unmarshal(a.Body, &rows); err != nil {
			return err
		}
		for i, row := range rows {
			source := r.source
			source.Record = fmt.Sprintf("deployment:%d:status:%d", q.DeploymentID, i)
			r.statuses = append(r.statuses, statusEvidence{deployment: q.DeploymentID, urls: [2]string{row.LogURL, row.TargetURL}, source: source})
		}
	case "suite-check-runs":
		var b struct {
			Runs []json.RawMessage `json:"check_runs"`
		}
		if err := json.Unmarshal(a.Body, &b); err != nil {
			return err
		}
		for _, raw := range b.Runs {
			var check struct {
				ID        int64   `json:"id"`
				Started   *string `json:"started_at"`
				Completed *string `json:"completed_at"`
				App       struct {
					Slug string `json:"slug"`
				} `json:"app"`
			}
			if err := json.Unmarshal(raw, &check); err != nil {
				return err
			}
			size, err := compactLen(raw, &r.scratch)
			if err != nil {
				return err
			}
			source := r.source
			source.Record = fmt.Sprintf("check:%d", check.ID)
			r.checks[check.ID] = checkEvidence{app: check.App.Slug, started: parseTime(check.Started), completed: parseTime(check.Completed), size: size, source: source, raw: c.keep(raw)}
		}
	}
	return nil
}

// jobURL reads https://github.com/<owner>/<repo>/actions/runs/<run>/job/<job> of this repository.
func jobURL(raw, repo string) (run, job int64, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" {
		return 0, 0, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 7 || !strings.EqualFold(parts[0]+"/"+parts[1], repo) || parts[2] != "actions" || parts[3] != "runs" || parts[5] != "job" {
		return 0, 0, false
	}
	run, err1 := strconv.ParseInt(parts[4], 10, 64)
	job, err2 := strconv.ParseInt(parts[6], 10, 64)
	return run, job, err1 == nil && err2 == nil && run > 0 && job > 0
}

// flushRun counts one run's job and attempt records once the cursor has left it. state is the
// collection's record of the run, or nil once the cursor retired it as fully read. An omitted
// run contributes nothing, including the pages read before its failed read.
func (r *repoEvidence) flushRun(w ReadingWindow, id int64, state *RunState, keep bool, c *repoCounts, subjects subjectSet) {
	run := r.runs[id]
	if run == nil {
		return
	}
	if state != nil && (state.Omitted || !state.JobsDone) {
		cause := runCause{Code: "run-unfinished", Run: id, Text: "its job reads did not finish"}
		if state.Omitted {
			cause = runCause{Code: "run-failed-read", Run: id, Text: "a jobs or attempt read failed; none of its jobs is counted", Seq: state.CauseSeq}
			if state.Cause == "runs not found" {
				cause.Code, cause.Text = "run-not-found", "its jobs read answered 404 and the run is not found; none of its jobs is counted"
			}
		}
		c.runCauses = append(c.runCauses, cause)
		delete(r.runs, id)
		return
	}
	c.runs++
	c.attempts += run.attempt
	topic := func(kind string, routing int64, action string) string {
		subject, _ := StoredTopic(r.name, kind, routing, action)
		return subject
	}
	inWindow := false
	for _, jobID := range slices.Sorted(maps.Keys(run.jobs)) {
		job := run.jobs[jobID]
		c.record(job.source, job.raw)
		c.sources = []InputSource{job.source, run.source}
		if c.add(w, "workflow_job.queued", jobRecords, job.created, 1) {
			inWindow = true
			c.size("workflow_job.queued", "workflow_job.queued", job.sizes.withoutSteps, r.repository, topic("workflow_job", jobID, "queued"))
			if !job.started.IsZero() {
				c.byCreated["workflow_job.in_progress"]++
			}
			if !job.completed.IsZero() {
				c.byCreated["workflow_job.completed"]++
			}
		}
		if c.add(w, "check_run.created", actionsJobs, job.created, 1) {
			c.actionsCopy(r.name, job, "created")
		}
		switch {
		case job.started.IsZero():
			c.useRule("workflow_job.in_progress", "never-started job records")
			if w.holds(job.created) {
				c.records[countKey{"workflow_job.in_progress", "never-started job records"}]++
			}
		case job.conclusion == "skipped":
			if c.add(w, "workflow_job.in_progress", "skipped job records", job.started, 1) {
				inWindow = true
				c.size("workflow_job.in_progress", "workflow_job.in_progress", job.sizes.withSteps, r.repository, topic("workflow_job", jobID, "in_progress"))
			}
		default:
			if c.add(w, "workflow_job.in_progress", "started job records", job.started, 1) {
				inWindow = true
				c.size("workflow_job.in_progress", "workflow_job.in_progress", job.sizes.withSteps, r.repository, topic("workflow_job", jobID, "in_progress"))
			}
		}
		if c.add(w, "workflow_job.completed", jobRecords, job.completed, 1) {
			inWindow = true
			template := "workflow_job.completed"
			if job.conclusion == "failure" {
				template = "workflow_job.completed.failure"
			}
			c.size(template, "workflow_job.completed", job.sizes.withSteps, r.repository, topic("workflow_job", jobID, "completed"))
		}
		if c.add(w, "check_run.completed", actionsJobs, job.completed, 1) {
			c.actionsCopy(r.name, job, "completed")
		}
	}
	// P11: requested for the first attempt alone; every attempt's own start and completion.
	runEvent := false
	c.sources = []InputSource{run.source}
	c.record(run.source, run.raw)
	if c.add(w, "workflow_run.requested", "first attempts", run.created, 1) {
		runEvent = true
		c.size("workflow_run.requested", "workflow_run.requested", run.size, r.repository, topic("workflow_run", id, "requested"))
	}
	for n := 1; n <= run.attempt; n++ {
		started, updated, status, size := run.started, run.updated, run.status, run.size
		if n < run.attempt {
			a, ok := run.attempts[n]
			if !ok {
				c.runCauses = append(c.runCauses, runCause{Code: "attempt-record-missing", Run: id, Text: fmt.Sprintf("attempt %d has no attempt record, so its run events are not counted", n)})
				continue
			}
			started, updated, status, size = a.started, a.updated, a.status, a.size
			c.sources = []InputSource{a.source, run.source}
			c.record(a.source, a.raw)
		}
		if n == run.attempt {
			c.sources = []InputSource{run.source}
			c.record(run.source, run.raw)
		}
		if c.add(w, "workflow_run.in_progress", "attempt records", started, 1) {
			runEvent = true
			c.size("workflow_run.in_progress", "workflow_run.in_progress", size, r.repository, topic("workflow_run", id, "in_progress"))
		}
		if status == "completed" && c.add(w, "workflow_run.completed", "attempt records", updated, 1) {
			runEvent = true
			c.size("workflow_run.completed", "workflow_run.completed", size, r.repository, topic("workflow_run", id, "completed"))
		}
	}
	if (inWindow || runEvent) && run.created.Before(w.From) && len(c.early) < 200 {
		c.early = append(c.early, earlyRun{ID: id, Created: run.created})
	}
	if !keep {
		delete(r.runs, id)
	}
}

// finishWaiting is P10 for one repository once its Phase A reads ended: waiting comes only
// from a non-empty approval entry that names a reviewer environment of the repository.
func (r *repoEvidence) finishWaiting(w ReadingWindow, environments []string, c *repoCounts, subjects subjectSet) {
	reviewer := map[string]bool{}
	for _, env := range environments {
		reviewer[env] = true
	}
	type join struct {
		job, deployment int64
		source          InputSource
	}
	joins := map[int64][]join{}
	named := map[int64]map[string]int64{}
	for _, s := range r.statuses {
		d, ok := r.deployments[s.deployment]
		if !ok {
			continue
		}
		for _, raw := range s.urls {
			runID, jobID, ok := jobURL(raw, r.name)
			run := r.runs[runID]
			if !ok || run == nil {
				continue
			}
			if named[runID] == nil {
				named[runID] = map[string]int64{}
			}
			if _, seen := named[runID][d.environment]; !seen {
				named[runID][d.environment] = s.deployment
			}
			if _, ok := run.jobs[jobID]; ok {
				joins[runID] = append(joins[runID], join{jobID, s.deployment, s.source})
			}
		}
	}
	refusal := map[string]string{}
	for _, f := range c.refused {
		refusal[f.Environment] = fmt.Sprintf("the %s read was refused with HTTP %d (%s)", f.Purpose, f.Status, f.Message)
	}
	for _, id := range slices.Sorted(maps.Keys(r.runs)) {
		run := r.runs[id]
		counted := map[int64]bool{}
		for _, entry := range run.approvals {
			envs := map[string]bool{}
			for i, name := range entry.names {
				if reviewer[name] {
					envs[name] = true
					continue
				}
				for env, envID := range r.envIDs {
					if reviewer[env] && envID != 0 && envID == entry.ids[i] {
						envs[env] = true
					}
				}
			}
			if len(envs) == 0 {
				continue
			}
			c.entries++
			matched := false
			for _, j := range joins[id] {
				d := r.deployments[j.deployment]
				if !envs[d.environment] {
					continue
				}
				matched = true
				if counted[j.job] {
					continue
				}
				counted[j.job] = true
				c.sources = append([]InputSource{entry.source, run.source, run.jobs[j.job].source, d.source, j.source}, r.envSources...)
				if c.add(w, "workflow_job.waiting", waitingJoined, d.created, 1) {
					subject, _ := StoredTopic(r.name, "workflow_job", j.job, "waiting")
					subjects.add(subject)
					c.record(run.jobs[j.job].source, run.jobs[j.job].raw)
					c.size("workflow_job.waiting", "workflow_job.waiting", run.jobs[j.job].sizes.withoutSteps, r.repository, subject)
				}
			}
			if matched {
				continue
			}
			names := slices.Sorted(maps.Keys(envs))
			model := WaitingModel{Environment: names[0], CountMark: Model, TimingMark: Model, Reason: "no deployment status names a collected job of this run in the entry's environment"}
			timeSource := run.source
			for _, env := range names {
				if d, ok := named[id][env]; ok && model.Field == "" {
					model.Field, model.At = "deployment.created_at", r.deployments[d].created
					timeSource = r.deployments[d].source
				}
				if reason, ok := refusal[env]; ok {
					model.Reason = reason + ", so no deployment could join this entry to a job"
				}
			}
			if model.Field == "" && !run.started.IsZero() {
				model.Field, model.At = "run.run_started_at", run.started
			}
			if model.Field == "" {
				model.Field, model.At = "run.created_at", run.created
			}
			c.sources = append([]InputSource{entry.source, timeSource}, r.envSources...)
			c.sources = append(c.sources, r.joinSources...)
			key := countKey{"workflow_job.waiting", waitingUnjoined}
			if c.uses[key] == nil {
				c.uses[key] = replayUses{}
			}
			c.uses[key].add(&c.table, key.Axis+"#"+key.Component+"#"+model.Field, "timing: "+model.Field, Model, "An unjoined approval entry uses "+model.Field+" as its waiting-time proxy; the repository's waiting_models retain the join failure.", false, true, false, c.sources)
			if model.InWindow = c.add(w, "workflow_job.waiting", waitingUnjoined, model.At, 1); model.InWindow {
				if len(run.jobs) > 0 {
					first := slices.Min(slices.Collect(maps.Keys(run.jobs)))
					c.sources = append(c.sources, run.jobs[first].source)
					subject, _ := StoredTopic(r.name, "workflow_job", first, "waiting")
					c.record(run.jobs[first].source, run.jobs[first].raw)
					c.size("workflow_job.waiting", "workflow_job.waiting", run.jobs[first].sizes.withoutSteps, r.repository, subject)
				} else if c.stream != nil {
					c.stream.represent("workflow_job.waiting", waitingUnjoined, 1)
				}
			}
			c.waiting = append(c.waiting, waitingRecord{WaitingModel: model, run: id})
		}
	}
	// Successful list answers also explain measured absences; unused MODEL branches
	// receive no use merely because their component exists in the catalogue.
	for _, spec := range componentSpecs {
		if spec.CountMark != Measured || spec.TimingMark != Measured {
			continue
		}
		var refs []InputSource
		switch spec.Source {
		case sourceJobs:
			refs = slices.Concat(r.enumerations["runs"], r.enumerations["jobs"], r.enumerations["attempt-jobs"])
		case sourceRuns:
			refs = slices.Concat(r.enumerations["runs"], r.enumerations["run-attempt"])
		}
		if len(refs) == 0 {
			continue
		}
		key := countKey{spec.Axis, spec.Name}
		if c.uses[key] == nil {
			c.uses[key] = replayUses{}
		}
		c.uses[key].add(&c.table, spec.Axis+"#"+spec.Name+"#enumeration", "record-enumeration", Measured, "Successful retained record lists decide which records and absent actions contribute.", true, true, false, refs)
	}
	approvalSources := slices.Concat(r.envSources, r.enumerations["approvals"])
	if len(approvalSources) > 0 {
		key := countKey{"workflow_job.waiting", waitingJoined}
		if c.uses[key] == nil {
			c.uses[key] = replayUses{}
		}
		c.uses[key].add(&c.table, key.Axis+"#approval-enumeration", "approval-enumeration", Measured, "Environment and approval-history answers decide whether a positive approval entry exists; an empty history provides no waiting evidence.", true, true, false, approvalSources)
	}
	c.frameSources = slices.Clone(r.enumerations["runs"])
	r.runs, r.statuses, r.deployments = map[int64]*runEvidence{}, nil, map[int64]deploymentEvidence{}
}

// finishChecks is P11's other-App model for one repository: H frame heads, S sampled heads read.
func (r *repoEvidence) finishChecks(w ReadingWindow, state *RepoState, c *repoCounts, subjects subjectSet) {
	frame, sampled, losses := len(state.Heads), 0, 0
	for _, h := range state.Sample {
		if h.Done && !h.Omitted {
			sampled++
		}
	}
	for _, f := range state.Failures {
		switch f.Purpose {
		case "history", "check-suites", "suite-check-runs", "commits", "pulls", "branches":
			losses++
		}
	}
	c.copies = &RepoCopies{Frame: frame, Sampled: sampled, KnownLosses: losses}
	switch {
	case frame == 0:
		c.copies.Model = "empty frame: no retained ref, run head, pull-request head or history; no division and no other-App check-run estimate"
		if state.Stage == "done" && losses == 0 {
			r.useCheckAbsence(c, "empty-frame", c.copies.Model)
		}
	case sampled == 0:
		c.copies.Model = "no sampled head could be read; the other-App estimate is unknown"
	default:
		c.copies.Weight = new(float64(frame) / float64(sampled))
		c.copies.Model = fmt.Sprintf("each sampled other-App check run is weighted H/S = %d/%d", frame, sampled)
	}
	hasOther := false
	for _, id := range slices.Sorted(maps.Keys(r.checks)) {
		check := r.checks[id]
		c.sources = []InputSource{check.source}
		hasOther = hasOther || check.app != "github-actions"
		created := check.started
		if created.IsZero() {
			created = check.completed
		}
		if check.app == "github-actions" {
			// A representative's own action time does not select the job-copy
			// population. Preserve the old in-window unweighted sample separately.
			c.record(check.source, check.raw)
			for _, row := range []struct {
				action string
				at     time.Time
			}{{"created", created}, {"completed", check.completed}} {
				axis := "check_run." + row.action
				subject, _ := StoredTopic(r.name, "check_run", id, row.action)
				body, err := payloadSize(axis, check.size, r.repository)
				if err != nil {
					continue
				}
				c.representatives[axis] = append(c.representatives[axis], sizeRepresentative{stored: body + len(subject) + StoredHeaderBytes(subject), source: check.source})
				if c.stream != nil {
					c.stream.representative(axis, check.source, check.raw, row.at)
				}
				if w.holds(row.at) {
					c.active = countKey{axis, actionsJobs}
					c.bodySize(axis, axis, body, subject)
				}
			}
		}
		if created.IsZero() {
			c.runCauses = append(c.runCauses, runCause{Code: "check-time-unplaced", Run: id, Text: "a sampled check run has neither started_at nor completed_at, so no stated model places its deliveries"})
			continue
		}
		if check.app == "github-actions" {
			// Counts still come from jobs, not from these representative records.
			continue
		}
		c.copies.Records++
		if c.copies.Weight == nil {
			continue
		}
		if c.add(w, "check_run.created", otherApps, created, *c.copies.Weight) {
			subject, _ := StoredTopic(r.name, "check_run", id, "created")
			c.record(check.source, check.raw)
			c.size("check_run.created", "check_run.created", check.size, r.repository, subject)
		}
		if c.add(w, "check_run.completed", otherApps, check.completed, *c.copies.Weight) {
			subject, _ := StoredTopic(r.name, "check_run", id, "completed")
			c.record(check.source, check.raw)
			c.size("check_run.completed", "check_run.completed", check.size, r.repository, subject)
		}
	}
	if sampled > 0 && state.Stage == "done" && !hasOther && losses == 0 {
		r.useCheckAbsence(c, "sampled-none", "Successful sampled heads contain no other-App check runs; H/S applied to that absence gives zero other-App actions.")
	}
	if c.copies.Weight != nil && (hasOther || state.Stage == "done" && losses == 0) {
		for _, axis := range []string{"check_run.created", "check_run.completed"} {
			key := countKey{axis, otherApps}
			if c.uses[key] == nil {
				c.uses[key] = replayUses{}
			}
			c.uses[key].add(&c.table, axis+"#"+otherApps+"#weight", "H/S weight", Model, c.copies.Model, true, false, true, slices.Concat(c.frameSources, r.inputs))
		}
	}
	if c.stream != nil {
		c.stream.finishChecks()
	}
	r.checks = map[int64]checkEvidence{}
}

func (r *repoEvidence) useCheckAbsence(c *repoCounts, purpose, reason string) {
	for _, axis := range []string{"check_run.created", "check_run.completed"} {
		key := countKey{axis, otherApps}
		if c.uses[key] == nil {
			c.uses[key] = replayUses{}
		}
		c.uses[key].add(&c.table, axis+"#"+otherApps+"#"+purpose, purpose, Model, reason, true, false, true, slices.Concat(c.frameSources, r.inputs))
		if axis == "check_run.created" {
			c.uses[key].add(&c.table, axis+"#"+otherApps+"#"+purpose+"#timing", purpose+" timing", Model, reason, false, true, false, slices.Concat(c.frameSources, r.inputs))
		}
	}
}

// checkRunID is the id a job's check_run_url ends in (`…/check-runs/<id>`), and zero for a URL
// that names none, as the delivery package reads a job's check run.
func checkRunID(raw json.RawMessage) int64 {
	var url string
	if json.Unmarshal(raw, &url) != nil {
		return 0
	}
	const segment = "/check-runs/"
	at := strings.LastIndex(url, segment)
	if at < 0 {
		return 0
	}
	id, err := strconv.ParseInt(url[at+len(segment):], 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// actionsCopy names the topic of one counted Actions check-run copy: the check run its own job
// record names, or a MODEL topic where the record names none. The copy's id being its job's check
// run is itself a model of the CI lane.
func (c *repoCounts) actionsCopy(repo string, job jobEvidence, action string) {
	if job.checkRun > 0 {
		subject, _ := StoredTopic(repo, "check_run", job.checkRun, action)
		c.subjects.add(subject)
		c.subjectUses.add(&c.table, "distinct-subjects#check-run-url", "check_run id from the job's check_run_url", Model, "An Actions check-run copy's topic carries the id its own job record's check_run_url ends in, the check run GitHub made for the job; the job id is never used.", false, false, true, []InputSource{job.source})
		return
	}
	c.modelTopics++
	c.subjectUses.add(&c.table, "distinct-subjects#modelled-check-run", "modelled check_run topic: the job names no parseable check_run_url", Model, "A job record with no parseable check_run_url gives its Actions check-run copy a MODEL topic, one distinct topic for each such copy.", false, false, true, []InputSource{job.source})
}
