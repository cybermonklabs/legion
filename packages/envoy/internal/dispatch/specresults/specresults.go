package specresults

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const Dir = ".dispatch/spec"

const (
	inTotoStatementType          = "https://in-toto.io/Statement/v1"
	specCheckResultPredicateType = "https://github.com/cybermonklabs/legion/attestations/spec-check-result/v1"
)

type CheckFacts struct {
	Digest    string `json:"digest"`
	Procedure string `json:"procedure"`
	Runner    string `json:"runner"`
	Selector  string `json:"selector"`
	Job       string `json:"job"`
}

type Files struct {
	Problems int                   `json:"problems,omitempty"`
	First    string                `json:"first,omitempty"`
	Checks   map[string]CheckFacts `json:"checks,omitempty"`
}

func (files Files) Tree() specgraph.Tree {
	tree := specgraph.Tree{Checks: make([]specgraph.Check, 0, len(files.Checks))}
	for _, id := range slices.Sorted(maps.Keys(files.Checks)) {
		facts := files.Checks[id]
		check := specgraph.Check{ID: id, Procedure: specgraph.Procedure(facts.Procedure)}
		if facts.Runner != "" || facts.Selector != "" || facts.Job != "" {
			check.Test = &specgraph.Test{Runner: facts.Runner, Selector: facts.Selector, Job: facts.Job}
		}
		tree.Checks = append(tree.Checks, check)
	}
	return tree
}

func (files Files) Refusal(repository, commit string) string {
	problems := "1 problem"
	if files.Problems != 1 {
		problems = fmt.Sprintf("%d problems", files.Problems)
	}
	return fmt.Sprintf("the spec files of %s at %s have %s, so they hold no check to write a result for. The first: %s",
		repository, commit, problems, files.First)
}

func CheckRunCommitRefusal(headSHA, checkRun, run, runSHA string) string {
	return fmt.Sprintf("GitHub names commit %s for %s, and %s tested commit %s: the check run is no job of this run",
		headSHA, checkRun, run, runSHA)
}

type workflowJobs struct {
	Problem     string   `json:"problem,omitempty"`
	Matrix      []string `json:"matrix,omitempty"`
	Plain       []string `json:"plain,omitempty"`
	Expressions bool     `json:"expressions,omitempty"`
}

type Reads struct {
	once      sync.Once
	checkRuns *bytelru.Cache[string, []byte]
	checks    *bytelru.Cache[string, []byte]
	workflows *bytelru.Cache[string, []byte]
}

const (
	specCheckRunCacheBytes = 1 << 20
	specChecksCacheBytes   = 16 << 20
	specWorkflowCacheBytes = 4 << 20
)

func (c *Reads) init() {
	c.once.Do(func() {
		c.checkRuns = bytelru.New[string, []byte](specCheckRunCacheBytes)
		c.checks = bytelru.New[string, []byte](specChecksCacheBytes)
		c.workflows = bytelru.New[string, []byte](specWorkflowCacheBytes)
	})
}

// Answers keeps the answers of GitHub that one read of a run gets and that never change, so that a
// read cut short, in this process or after a restart, goes on from them (Repository.KeepingAnswers):
// Answer gives the answer kept under key, and Keep keeps value under key. Neither fails the read:
// an answer Answer cannot give is asked of GitHub again, and one Keep cannot keep is not kept.
type Answers interface {
	Answer(ctx context.Context, key string) ([]byte, bool)
	Keep(ctx context.Context, key string, value []byte)
}

type Repository struct {
	github            *githubapp.Client
	full, owner, name string
	token             string
	answers           Answers
}

func NewRepository(github *githubapp.Client, repository string) *Repository {
	owner, name, _ := strings.Cut(repository, "/")
	return &Repository{github: github, full: repository, owner: owner, name: name}
}

// KeepingAnswers has the reads of reader (Reads.FilesAt, Reads.CheckRun and Reads.JobOfCheckRun)
// take each answer answers keeps rather than ask GitHub for it, and keep there each answer they
// get: the listing of the spec directory at a commit, each spec file by its blob, each check run,
// and the jobs of each workflow file at a commit. Without it they read the spec files of a listing
// in one call and keep nothing past the process's caches.
func (r *Repository) KeepingAnswers(answers Answers) *Repository {
	r.answers = answers
	return r
}

func (r *Repository) installationToken(ctx context.Context) (string, error) {
	if r.token != "" {
		return r.token, nil
	}
	token, err := r.github.RepositoryToken(ctx, r.owner, r.name)
	if err != nil {
		return "", err
	}
	r.token = token
	return token, nil
}

func readCached[T any](ctx context.Context, cache *bytelru.Cache[string, []byte], answers Answers, key string, read func() (T, error)) (T, error) {
	if cache != nil {
		if cached, ok := cache.Get(key); ok {
			var value T
			if err := json.Unmarshal(cached, &value); err == nil {
				return value, nil
			}
		}
	}
	if answers != nil {
		if kept, ok := answers.Answer(ctx, key); ok {
			var value T
			if err := json.Unmarshal(kept, &value); err == nil {
				if cache != nil {
					cache.Put(key, kept)
				}
				return value, nil
			}
		}
	}
	value, err := read()
	if err != nil {
		var zero T
		return zero, err
	}
	if encoded, err := json.Marshal(value); err == nil {
		if cache != nil {
			cache.Put(key, encoded)
		}
		if answers != nil {
			answers.Keep(ctx, key, encoded)
		}
	}
	return value, nil
}

func (c *Reads) CheckRun(ctx context.Context, reader *Repository, id int64) (githubapp.CheckRun, error) {
	c.init()
	return readCached(ctx, c.checkRuns, reader.answers, reader.full+"#"+strconv.FormatInt(id, 10), func() (githubapp.CheckRun, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return githubapp.CheckRun{}, err
		}
		return reader.github.CheckRun(ctx, token, reader.owner, reader.name, id)
	})
}

func (c *Reads) FilesAt(ctx context.Context, reader *Repository, commit string) (Files, error) {
	c.init()
	return readCached(ctx, c.checks, nil, reader.full+"@"+commit, func() (Files, error) {
		listing, err := readCached(ctx, nil, reader.answers, reader.full+"@"+commit+":"+Dir, func() (githubapp.Dir, error) {
			token, err := reader.installationToken(ctx)
			if err != nil {
				return githubapp.Dir{}, err
			}
			return reader.github.Dir(ctx, token, reader.owner, reader.name, commit, Dir, specgraph.IsFile)
		})
		var tooLarge *githubapp.ResponseTooLargeError
		switch {
		case errors.Is(err, githubapp.ErrTreeTruncated):
			return Files{Problems: 1, First: fmt.Sprintf("%v: GitHub truncated its listing of %s, as it does past 100,000 entries or 7 MB; a set holds at most %d files", notes.ErrSetTooLarge, Dir, notes.MaxFiles)}, nil
		case errors.As(err, &tooLarge):
			return Files{Problems: 1, First: fmt.Sprintf("%v: GitHub's listing of %s is over %d bytes, the most Dispatch reads of one listing; a set holds at most %d files, whose listing fits", notes.ErrSetTooLarge, Dir, tooLarge.Limit, notes.MaxFiles)}, nil
		case err != nil:
			return Files{}, err
		}
		var listed int64
		for _, file := range listing.Files {
			listed += file.Size
		}
		if err := notes.CheckSet(Dir, len(listing.Files), listed); err != nil {
			return Files{Problems: 1, First: err.Error()}, nil
		}
		var files Files
		for _, file := range listing.Files {
			if err := notes.CheckSize(file.Path, file.Size); err != nil {
				if files.Problems == 0 {
					files.First = err.Error()
				}
				files.Problems++
			}
		}
		if files.Problems == 0 {
			read, err := filesOf(ctx, reader, listing)
			switch {
			case errors.Is(err, notes.ErrFileTooLarge), errors.Is(err, notes.ErrSetTooLarge):
				files = Files{Problems: 1, First: err.Error()}
			case err != nil:
				return Files{}, err
			default:
				files = judgeSpecFiles(read)
			}
		}
		return files, nil
	})
}

func filesOf(ctx context.Context, reader *Repository, listing githubapp.Dir) (map[string][]byte, error) {
	if reader.answers == nil {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return nil, err
		}
		return reader.github.DirFiles(ctx, token, reader.owner, reader.name, listing)
	}
	read := make(map[string][]byte, len(listing.Files))
	for _, file := range listing.Files {
		key := reader.full + "#blob:" + file.SHA
		content, held := reader.answers.Answer(ctx, key)
		if !held {
			token, err := reader.installationToken(ctx)
			if err != nil {
				return nil, err
			}
			one, err := reader.github.DirFiles(ctx, token, reader.owner, reader.name, githubapp.Dir{SHA: listing.SHA, Files: []githubapp.DirFile{file}})
			if err != nil {
				return nil, err
			}
			content = one[file.Name]
			reader.answers.Keep(ctx, key, content)
		}
		read[file.Name] = content
	}
	return read, nil
}

func judgeSpecFiles(read map[string][]byte) Files {
	tree, problems := specgraph.Judge(read, specgraph.Options{})
	if len(problems) > 0 {
		first := problems[0]
		return Files{Problems: len(problems), First: fmt.Sprintf("%s/%s:%d: %s", Dir, first.Pos.File, first.Pos.Line, first.Text())}
	}
	files := Files{Checks: make(map[string]CheckFacts, len(tree.Checks))}
	for _, check := range tree.Checks {
		facts := CheckFacts{Digest: check.Digest(), Procedure: string(check.Procedure)}
		if check.Test != nil {
			facts.Runner, facts.Selector, facts.Job = check.Test.Runner, check.Test.Selector, check.Test.Job
		}
		files.Checks[check.ID] = facts
	}
	return files
}

type NotThisJobError struct{ Words string }

func (e *NotThisJobError) Error() string { return e.Words }

type WorkflowReadError struct {
	What, Why string
	Err       error
}

func (e *WorkflowReadError) Error() string { return "read " + e.What + ": " + e.Err.Error() }

func (e *WorkflowReadError) Unwrap() error { return e.Err }

func (c *Reads) JobOfCheckRun(ctx context.Context, reader *Repository, run oauthwire.Run, checkRun githubapp.CheckRun, id string, check CheckFacts) (job, leg string, err error) {
	readings := readingsOf(checkRun.Name)
	var shaped []checkRunReading
	for _, reading := range readings {
		if _, isLeg := legOf(reading.part, check.Job); isLeg || reading.part == check.Job {
			shaped = append(shaped, reading)
		}
	}
	if len(shaped) == 0 {
		checkNames := "names no job"
		if check.Job != "" {
			checkNames = fmt.Sprintf("names the job %q", check.Job)
		}
		return "", "", &NotThisJobError{Words: fmt.Sprintf(
			"check %s %s, and the run's check run %d is named %q: a job writes results only for the checks that name it",
			id, checkNames, run.CheckRun, checkRun.Name)}
	}
	jobs, err := c.workflowAt(ctx, reader, run.JobWorkflowSHA, run.Workflow)
	if err != nil {
		return "", "", &WorkflowReadError{
			What: fmt.Sprintf("%s of %s at %s, the workflow file the job ran", run.Workflow, run.Repository, run.JobWorkflowSHA),
			Why:  fmt.Sprintf("which says which job makes the check run %d, %q", run.CheckRun, checkRun.Name),
			Err:  err,
		}
	}
	where := run.Workflow + " at " + run.JobWorkflowSHA
	var refusal error
	for _, reading := range shaped {
		job, leg, why := reading.part, "", ""
		if readLeg, isLeg := legOf(reading.part, check.Job); isLeg {
			job, leg = check.Job, readLeg
			if why = jobs.whyNotALeg(reading.part, check.Job, where); why != "" {
				why = fmt.Sprintf("a leg of %q only where the workflow file the job ran makes %q a matrix job, and %s", check.Job, check.Job, why)
			}
		} else if why = jobs.whyNotTheJob(reading.part, where); why != "" {
			why = "that job's check run only where the workflow file the job ran says so, and " + why
		}
		if why == "" {
			why = jobs.otherReading(readings, reading, where)
		}
		if why == "" {
			return job, leg, nil
		}
		if refusal == nil {
			refusal = &NotThisJobError{Words: fmt.Sprintf(
				"check %s names the job %q, and the run's check run %d is named %s, %s: a job writes results only for the checks that name it",
				id, check.Job, run.CheckRun, reading.of(checkRun.Name), why)}
		}
	}
	return "", "", refusal
}

const CalledJobSeparator = " / "

type checkRunReading struct{ caller, part string }

func (r checkRunReading) of(name string) string {
	if r.caller == "" {
		return fmt.Sprintf("%q", name)
	}
	return fmt.Sprintf("%q, read as %q of the workflow file the job ran, called by the job %q", name, r.part, r.caller)
}

func readingsOf(name string) []checkRunReading {
	readings := []checkRunReading{{part: name}}
	for at := 1; at+len(CalledJobSeparator) < len(name); at++ {
		if strings.HasPrefix(name[at:], CalledJobSeparator) {
			readings = append(readings, checkRunReading{caller: name[:at], part: name[at+len(CalledJobSeparator):]})
		}
	}
	return readings
}

func (jobs workflowJobs) otherReading(readings []checkRunReading, taken checkRunReading, where string) string {
	for _, reading := range readings {
		if reading == taken {
			continue
		}
		called := ""
		if reading.caller != "" {
			called = fmt.Sprintf(", called by the job %q", reading.caller)
		}
		if slices.Contains(jobs.Plain, reading.part) {
			return fmt.Sprintf("and it reads too as %q%s, which the job of that name in %s makes, so the name does not say which job ran", reading.part, called, where)
		}
		for _, matrixJob := range jobs.Matrix {
			if leg, ok := legOf(reading.part, matrixJob); ok {
				return fmt.Sprintf("and it reads too as %q%s, which the matrix job %q in %s can make for its leg %q, so the name does not say which job ran", reading.part, called, matrixJob, where, leg)
			}
		}
	}
	return ""
}

func legOf(name, job string) (leg string, ok bool) {
	if job == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(name, job+" (")
	if !ok {
		return "", false
	}
	leg, ok = strings.CutSuffix(rest, ")")
	return leg, ok && leg != ""
}

func (jobs workflowJobs) whyNotTheJob(name, where string) string {
	switch {
	case jobs.Problem != "":
		return fmt.Sprintf("%s does not say which jobs make a check run of that name: %s", where, jobs.Problem)
	case jobs.Expressions:
		return fmt.Sprintf("a job in %s is named by an expression, so the name of a check run its run makes is known only to that run, and this name does not say which job ran", where)
	case jobs.named(name) > 1:
		return fmt.Sprintf("%d jobs in %s are named %q, and a check run's name says its job only where one job of the file has it", jobs.named(name), where, name)
	case !slices.Contains(jobs.Plain, name):
		return fmt.Sprintf("no job with no matrix in %s is named %q, and a matrix job of that name makes no check run of it", where, name)
	}
	return jobs.otherMatrixJobsLeg(name, "", where)
}

func (jobs workflowJobs) whyNotALeg(name, job, where string) string {
	switch {
	case jobs.Problem != "":
		return fmt.Sprintf("%s does not say which jobs have a matrix: %s", where, jobs.Problem)
	case jobs.Expressions:
		return fmt.Sprintf("a job in %s is named by an expression, so the name of a check run its run makes is known only to that run, and this name does not say which job ran", where)
	case !slices.Contains(jobs.Matrix, job):
		return fmt.Sprintf("no job named %q in %s has a matrix", job, where)
	case slices.Contains(jobs.Plain, name):
		return fmt.Sprintf("the job named %q in %s has no matrix, so its check run has that name too, and the name does not say which job ran", name, where)
	}
	return jobs.otherMatrixJobsLeg(name, job, where)
}

func (jobs workflowJobs) otherMatrixJobsLeg(name, own, where string) string {
	skipped := own == ""
	for _, matrixJob := range jobs.Matrix {
		if !skipped && matrixJob == own {
			skipped = true
			continue
		}
		if leg, ok := legOf(name, matrixJob); ok {
			return fmt.Sprintf("the matrix job %q in %s can make a check run of that name for its leg %q, so the name does not say which job ran", matrixJob, where, leg)
		}
	}
	return ""
}

func (jobs workflowJobs) named(name string) int {
	count := 0
	for _, held := range [][]string{jobs.Matrix, jobs.Plain} {
		for _, job := range held {
			if job == name {
				count++
			}
		}
	}
	return count
}

func (c *Reads) workflowAt(ctx context.Context, reader *Repository, commit, path string) (workflowJobs, error) {
	c.init()
	return readCached(ctx, c.workflows, reader.answers, reader.full+"@"+commit+":"+path, func() (workflowJobs, error) {
		token, err := reader.installationToken(ctx)
		if err != nil {
			return workflowJobs{}, err
		}
		content, err := reader.github.File(ctx, token, reader.owner, reader.name, commit, path)
		var tooLarge *githubapp.ResponseTooLargeError
		switch {
		case errors.Is(err, notes.ErrFileTooLarge):
			return workflowJobs{Problem: err.Error()}, nil
		case errors.As(err, &tooLarge):
			return workflowJobs{Problem: fmt.Sprintf("GitHub's answer for it is over %d bytes, the most Dispatch reads of one file", tooLarge.Limit)}, nil
		case err != nil:
			return workflowJobs{}, err
		}
		return readWorkflowJobs(content), nil
	})
}

func readWorkflowJobs(content []byte) workflowJobs {
	var workflow struct {
		Jobs map[string]struct {
			Name     yaml.Node `yaml:"name"`
			Strategy struct {
				Matrix yaml.Node `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(content, &workflow); err != nil {
		return workflowJobs{Problem: fmt.Sprintf("it does not read as a workflow file: %v", err)}
	}
	var jobs workflowJobs
	for id, job := range workflow.Jobs {
		name := id
		if node := YAMLValue(&job.Name); node.Kind != 0 && node.Tag != "!!null" {
			if node.Kind != yaml.ScalarNode {
				jobs.Expressions = true
				continue
			}
			name = node.Value
		}
		if strings.Contains(name, "${{") {
			jobs.Expressions = true
			continue
		}
		matrix := YAMLValue(&job.Strategy.Matrix)
		if matrix.Kind == yaml.MappingNode && len(matrix.Content) > 0 ||
			matrix.Kind == yaml.ScalarNode && matrix.Tag != "!!null" && matrix.Value != "" {
			jobs.Matrix = append(jobs.Matrix, name)
		} else {
			jobs.Plain = append(jobs.Plain, name)
		}
	}
	slices.Sort(jobs.Matrix)
	slices.Sort(jobs.Plain)
	return jobs
}

func YAMLValue(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

func CutObserved(text string) string {
	text = pmdoc.LineFeeds(text)
	runes := utf8.RuneCountInString(text)
	if runes <= contracts.SpecCheckObservedMax {
		return text
	}
	return text[:runeOffset(text, contracts.SpecCheckObservedStart)] + contracts.SpecCheckObservedCutNote +
		text[runeOffset(text, runes-contracts.SpecCheckObservedEnd):]
}

func runeOffset(text string, n int) int {
	runes := 0
	for i := range text {
		if runes == n {
			return i
		}
		runes++
	}
	return len(text)
}

type Row struct {
	Project, Check, ProcedureDigest, Job, Leg string
	Run                                       oauthwire.Run
	Verdict, Observed                         string
	Test                                      model.SpecCheckTest
	Recorder                                  model.SpecCheckRecorder
}

func Insert(ctx context.Context, q store.Queryer, row Row) (model.SpecCheckResult, error) {
	run := row.Run
	statement := model.SpecCheckAttestation{
		Type: inTotoStatementType,
		Subject: []model.AttestationSubject{{
			Name: "git+https://github.com/" + run.Repository, Digest: map[string]string{"gitCommit": run.SHA},
		}},
		PredicateType: specCheckResultPredicateType,
		Predicate: model.SpecCheckPredicate{
			Project: row.Project, Check: row.Check, ProcedureDigest: row.ProcedureDigest, Test: row.Test,
			Verdict: row.Verdict, Observed: row.Observed, Job: row.Job, Leg: row.Leg,
			Run: model.SpecCheckRun{
				Repository: run.Repository, WorkflowRef: run.WorkflowRef, Ref: run.Ref, EventName: run.EventName,
				RunID: strconv.FormatInt(run.ID, 10), Attempt: int(run.Attempt), CheckRunID: strconv.FormatInt(run.CheckRun, 10),
				RunnerEnvironment: run.RunnerEnvironment,
			},
			Recorder: row.Recorder,
		},
	}
	encoded, err := json.Marshal(statement)
	if err != nil {
		return model.SpecCheckResult{}, fmt.Errorf("encode a spec check result: %w", err)
	}
	var (
		result model.SpecCheckResult
		stored []byte
	)
	if err := q.QueryRow(ctx, `
		insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
			check_run_id, run_id, attempt, verdict, attestation, session)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
			jsonb_set($12::jsonb, '{predicate,recorded_at}',
				to_jsonb(to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))), $13)
		returning id::text, seq, attestation`,
		row.Project, run.Repository, row.Check, run.SHA, row.ProcedureDigest, row.Job, row.Leg,
		run.CheckRun, run.ID, run.Attempt, row.Verdict, encoded, row.Recorder.Session,
	).Scan(&result.ID, &result.Seq, &stored); err != nil {
		return model.SpecCheckResult{}, fmt.Errorf("insert a spec check result: %w", err)
	}
	if err := json.Unmarshal(stored, &result.Attestation); err != nil {
		return model.SpecCheckResult{}, fmt.Errorf("decode a stored spec check result: %w", err)
	}
	result.Kind = model.SpecCheckResultKindRun
	return result, nil
}

func IsProjectsDefaultRepository(ctx context.Context, q store.Queryer, project, repository string) (bool, error) {
	var isDefault bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from projects where key = $1 and `+defaultRepositoryIs("$2")+`)`,
		project, repository).Scan(&isDefault); err != nil {
		return false, fmt.Errorf("read whether %s is the default repository of %s: %w", repository, project, err)
	}
	return isDefault, nil
}

func DefaultRepositoryProjects(ctx context.Context, q store.Queryer, repository string) ([]string, error) {
	rows, err := q.Query(ctx, `select key from projects where `+defaultRepositoryIs("$1")+` order by key`, repository)
	if err != nil {
		return nil, fmt.Errorf("read the projects whose default repository is %s: %w", repository, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects whose default repository is %s: %w", repository, err)
	}
	return projects, nil
}

func defaultRepositoryIs(repository string) string {
	return `lower(default_repo) = lower(` + repository + `)`
}

func Results(ctx context.Context, q store.Queryer, project, commit, check string) ([]model.SpecCheckResult, error) {
	rows, err := q.Query(ctx, `
		select id::text, seq, attestation from spec_check_results
		where project_key = $1 and commit_sha = $2 and ($3 = '' or check_id = $3)
		order by seq desc`, project, commit, check)
	if err != nil {
		return nil, fmt.Errorf("read spec check results: %w", err)
	}
	defer rows.Close()
	results := []model.SpecCheckResult{}
	for rows.Next() {
		result := model.SpecCheckResult{Kind: model.SpecCheckResultKindRun}
		var stored []byte
		if err := rows.Scan(&result.ID, &result.Seq, &stored); err != nil {
			return nil, fmt.Errorf("read a spec check result: %w", err)
		}
		if err := json.Unmarshal(stored, &result.Attestation); err != nil {
			return nil, fmt.Errorf("decode a stored spec check result: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read spec check results: %w", err)
	}
	return results, nil
}
