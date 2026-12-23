package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specreport"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ciResultsBranch  = "main"
	ciResultsRef     = "refs/heads/" + ciResultsBranch
	specReportPrefix = "spec-report--"
	specReportFile   = "report.jsonl"
)

func specReportArtifact(id string, attempt int64) string {
	return fmt.Sprintf("%s%s--%d", specReportPrefix, id, attempt)
}

const (
	CIRunReadBefore = "read_before"
	CIRunPending    = "pending"
)

var ErrAttemptNotLatest = errors.New("the attempt is not the run's latest")

type CIRunRead struct {
	Outcome     string
	Code, Words string
	Results     int
}

type CIResults struct {
	pool   *store.Pool
	github *githubapp.Client
	clock  pageClock
	reads  specresults.Reads
}

func NewCIResults(pool *store.Pool, github *githubapp.Client) *CIResults {
	return &CIResults{pool: pool, github: github, clock: clock.Real()}
}

type ciRunRefusal struct {
	code  apicode.Code
	words string
}

func refusedAs(code apicode.Code, format string, args ...any) *ciRunRefusal {
	return &ciRunRefusal{code: code, words: fmt.Sprintf(format, args...)}
}

func (c *CIResults) Read(ctx context.Context, project string, key specresults.RunKey) (CIRunRead, error) {
	owner, name, err := refs.SplitGitHubRepo(key.Repository)
	if err != nil {
		return CIRunRead{}, fmt.Errorf("read CI-results run %d attempt %d: %w", key.RunID, key.Attempt, err)
	}
	if key.RunID <= 0 || key.Attempt <= 0 {
		return CIRunRead{}, fmt.Errorf("read CI-results run %d attempt %d of %q: no attempt of a run of an owner/name", key.RunID, key.Attempt, key.Repository)
	}
	if _, found, err := specresults.ReadOf(ctx, c.pool, key); err != nil {
		return CIRunRead{}, err
	} else if found {
		return CIRunRead{Outcome: CIRunReadBefore}, nil
	}
	run, err := FetchWorkflowRun(ctx, c.clock, c.github, owner, name, key.RunID)
	if err != nil {
		return CIRunRead{}, fmt.Errorf("read CI-results run %d attempt %d: %w", key.RunID, key.Attempt, err)
	}
	if run.RunAttempt == nil {
		return CIRunRead{}, fmt.Errorf("read CI-results run %d of %s: GitHub names no attempt of it", key.RunID, key.Repository)
	}
	switch latest := int64(*run.RunAttempt); {
	case latest < key.Attempt:
		return CIRunRead{Outcome: CIRunPending}, nil
	case latest > key.Attempt:
		return CIRunRead{}, fmt.Errorf("read CI-results run %d attempt %d of %s: GitHub names attempt %d its latest: %w", key.RunID, key.Attempt, key.Repository, latest, ErrAttemptNotLatest)
	case run.Status != "completed":
		return CIRunRead{Outcome: CIRunPending}, nil
	}

	read := specresults.RunRead{RunKey: key, Project: project, WorkflowPath: run.Path, Event: valueOf(run.Event), HeadSHA: run.HeadSHA}
	rows, refused, err := c.judge(ctx, project, key, owner, name, run)
	if err != nil {
		return CIRunRead{}, err
	}
	if refused != nil {
		alreadyRead, err := specresults.RefuseRead(ctx, c.pool, read, refused.code.V1Name(), refused.words)
		switch {
		case err != nil:
			return CIRunRead{}, err
		case alreadyRead:
			return CIRunRead{Outcome: CIRunReadBefore}, nil
		}
		return CIRunRead{Outcome: specresults.ReadRefused, Code: refused.code.V1Name(), Words: refused.words}, nil
	}
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return CIRunRead{}, fmt.Errorf("record the results of CI-results run %d attempt %d: %w", key.RunID, key.Attempt, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, alreadyRead, err := specresults.RecordRead(ctx, tx, read, rows)
	if err != nil {
		return CIRunRead{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CIRunRead{}, fmt.Errorf("commit the results of CI-results run %d attempt %d: %w", key.RunID, key.Attempt, err)
	}
	if alreadyRead {
		return CIRunRead{Outcome: CIRunReadBefore}, nil
	}
	return CIRunRead{Outcome: specresults.ReadRecorded, Results: len(results)}, nil
}

func (c *CIResults) judge(ctx context.Context, project string, key specresults.RunKey, owner, name string, run FetchedRun) ([]specresults.Row, *ciRunRefusal, error) {
	if !strings.EqualFold(run.Repository, key.Repository) {
		return nil, refusedAs(apicode.RepositoryNotTheProjects,
			"GitHub names %q as the repository of run %d, which was read as a run of %s: a run's results are recorded as a run of its own repository alone, which must be the default repository of project %s",
			githubapp.ShownBody(run.Repository), key.RunID, key.Repository, project), nil
	}
	projects, err := specresults.DefaultRepositoryProjects(ctx, c.pool, run.Repository)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case !slices.Contains(projects, project):
		return nil, refusedAs(apicode.RepositoryNotTheProjects,
			"%s, the repository GitHub names run %d by, is not the default repository of project %s", run.Repository, key.RunID, project), nil
	case len(projects) > 1:
		return nil, refusedAs(apicode.RepositoryNotTheProjects,
			"%s, the repository GitHub names run %d by, is the default repository of the projects %s: a run's results are recorded for the one project whose default repository the run's repository is, so Dispatch records them for none of these until one of them defaults to another repository",
			run.Repository, key.RunID, strings.Join(projects, ", ")), nil
	}

	event, branch := valueOf(run.Event), valueOf(run.HeadBranch)
	push := run.Path == contracts.CIResultsPushPath && event == "push"
	if !push && (run.Path != contracts.CIResultsPath || event != "schedule" || branch != ciResultsBranch) {
		return nil, refusedAs(apicode.RunNotThePairs,
			"GitHub names run %d a run of %q on the event %q at the branch %q, and Dispatch records the results of a run of %s on a push and of %s on a schedule at the branch %s alone",
			key.RunID, githubapp.ShownBody(run.Path), githubapp.ShownBody(event), githubapp.ShownBody(branch), contracts.CIResultsPushPath, contracts.CIResultsPath, ciResultsBranch), nil
	}

	jobsAt, ref, callerJob := run.HeadSHA, ciResultsRef, ""
	if push {
		ref = "refs/heads/" + branch
		called, why := calledMains(run)
		if why != "" {
			return nil, refusedAs(apicode.CallNotMains, "push run %d %s", key.RunID, why), nil
		}
		jobsAt = called
		job, why, err := c.readCaller(ctx, owner, name, run)
		if err != nil {
			return nil, nil, err
		}
		if why != "" {
			return nil, refusedAs(apicode.CallerShapeRefused,
				"%s of %s at %s, the caller push run %d ran, %s. Dispatch requires one job with "+
					"permissions: {contents: read}, uses: %s and optionally with: {depth: ci | deep}, with no other keys.",
				contracts.CIResultsPushPath, run.Repository, run.HeadSHA, key.RunID, why, mainsCall(run.Repository)), nil
		}
		callerJob = job
	}

	reader := specresults.NewRepository(c.github, run.Repository)
	files, err := c.reads.FilesAt(ctx, reader, run.HeadSHA)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s of %s at %s: %w", specresults.Dir, run.Repository, run.HeadSHA, err)
	}
	if files.Problems > 0 {
		return nil, refusedAs(apicode.SpecFilesRefused, "%s", files.Refusal(run.Repository, run.HeadSHA)), nil
	}

	jobs, err := ListWorkflowRunAttemptJobs(ctx, c.clock, c.github, owner, name, key.RunID, int(key.Attempt))
	if err != nil {
		return nil, nil, err
	}
	judged := &judgedRun{
		ci: c, reader: reader, owner: owner, name: name, project: project, tree: files.Tree(), files: files,
		base: oauthwire.Run{
			Repository: run.Repository, WorkflowRef: run.Repository + "/" + contracts.CIResultsPath + "@" + ciResultsRef,
			JobWorkflowSHA: jobsAt, Ref: ref, SHA: run.HeadSHA, EventName: event, Workflow: contracts.CIResultsPath,
			ID: key.RunID, Attempt: key.Attempt,
		},
	}
	var rows []specresults.Row
	for _, id := range checksJobs(judged.tree) {
		checkRun := id
		if push {
			checkRun = callerJob + specresults.CalledJobSeparator + id
		}
		job, refused := reportingJob(jobs, checkRun, id, key)
		if refused != nil {
			return nil, refused, nil
		}
		if job == nil {
			continue
		}
		reported, refused, err := judged.readReport(ctx, id, *job)
		if err != nil || refused != nil {
			return nil, refused, err
		}
		rows = append(rows, reported...)
	}
	return rows, nil, nil
}

func calledMains(run FetchedRun) (commit, why string) {
	var named []string
	for _, called := range run.ReferencedWorkflows {
		if callsCIResults(called.Path, run.Repository) && called.Ref == ciResultsRef && commitid.Valid(called.SHA) {
			return called.SHA, ""
		}
		named = append(named, fmt.Sprintf("%q at the ref %q and the commit %q",
			githubapp.ShownBody(called.Path), githubapp.ShownBody(called.Ref), githubapp.ShownBody(called.SHA)))
	}
	calls := "no workflow"
	if len(named) > 0 {
		calls = strings.Join(named, ", ")
	}
	return "", fmt.Sprintf("called %s, and a push run's results are recorded only where it called %s/%s at %s, at a commit, whose jobs ran",
		calls, run.Repository, contracts.CIResultsPath, ciResultsRef)
}

func callsCIResults(path, repository string) bool {
	return len(path) > len(repository) && strings.EqualFold(path[:len(repository)], repository) &&
		strings.HasPrefix(path[len(repository):], "/"+contracts.CIResultsPath+"@")
}

func mainsCall(repository string) string {
	return repository + "/" + contracts.CIResultsPath + "@" + ciResultsBranch
}

func (c *CIResults) readCaller(ctx context.Context, owner, name string, run FetchedRun) (job, why string, err error) {
	token, err := c.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", "", fmt.Errorf("mint installation token to read %s of %s/%s: %w", contracts.CIResultsPushPath, owner, name, err)
	}
	content, err := c.github.File(ctx, token, owner, name, run.HeadSHA, contracts.CIResultsPushPath)
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.Is(err, notes.ErrFileTooLarge):
		return "", err.Error(), nil
	case errors.As(err, &tooLarge):
		return "", fmt.Sprintf("GitHub's answer for it is over %d bytes, the most Dispatch reads of one file", tooLarge.Limit), nil
	case err != nil:
		return "", "", fmt.Errorf("read %s of %s at %s: %w", contracts.CIResultsPushPath, run.Repository, run.HeadSHA, err)
	}
	job, why = callerShape(content, run.Repository)
	return job, why, nil
}

func callerShape(content []byte, repository string) (job, why string) {
	var document yaml.Node
	if err := yaml.Unmarshal(content, &document); err != nil {
		return "", fmt.Sprintf("does not read as YAML: %v", err)
	}
	root := &document
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	jobsNode, why := onlyValue(specresults.YAMLValue(root), "jobs", "it")
	if why != "" {
		return "", why
	}
	if jobsNode.Kind != yaml.MappingNode {
		return "", "holds jobs that are no mapping of jobs"
	}
	var ids []string
	for i := 0; i+1 < len(jobsNode.Content); i += 2 {
		id, called := jobsNode.Content[i].Value, specresults.YAMLValue(jobsNode.Content[i+1])
		ids = append(ids, fmt.Sprintf("%q", githubapp.ShownBody(id)))
		if uses, why := onlyValue(called, "uses", "job"); job == "" && why == "" && isCallOf(uses, repository) {
			job = id
		}
	}
	if len(ids) != 1 {
		return job, fmt.Sprintf("holds %d jobs (%s)", len(ids), strings.Join(ids, ", "))
	}
	id, called := jobsNode.Content[0].Value, specresults.YAMLValue(jobsNode.Content[1])
	if called.Kind != yaml.MappingNode {
		return job, fmt.Sprintf("holds the job %s, which is no mapping of keys", ids[0])
	}
	permissions, whyPermissions := onlyValue(called, "permissions", "job")
	uses, whyUses := onlyValue(called, "uses", "job")
	with, _ := onlyValue(called, "with", "job")
	wantPairs := 2
	if with != nil {
		wantPairs++
	}
	if whyPermissions != "" || whyUses != "" || len(called.Content) != 2*wantPairs {
		return job, fmt.Sprintf("holds the job %s, whose keys are %s", ids[0], callerKeys(called))
	}
	if permissions.Kind != yaml.MappingNode || len(permissions.Content) != 2 || !isString(permissions.Content[0]) ||
		permissions.Content[0].Value != "contents" || !isString(specresults.YAMLValue(permissions.Content[1])) || specresults.YAMLValue(permissions.Content[1]).Value != "read" {
		return job, fmt.Sprintf("holds the job %s, whose permissions are not exactly {contents: read}", ids[0])
	}
	if !isCallOf(uses, repository) {
		return job, fmt.Sprintf("holds the job %s, whose uses is %q", ids[0], githubapp.ShownBody(uses.Value))
	}
	if with != nil {
		switch {
		case with.Kind != yaml.MappingNode:
			return job, fmt.Sprintf("holds the job %s, whose with is %s", ids[0], callerValue(with))
		case len(with.Content) == 0:
			return job, fmt.Sprintf("holds the job %s, whose with is an empty mapping", ids[0])
		case len(with.Content) != 2 || !isString(with.Content[0]) || with.Content[0].Value != "depth":
			return job, fmt.Sprintf("holds the job %s, whose with has keys %s", ids[0], callerKeys(with))
		}
		depth := specresults.YAMLValue(with.Content[1])
		if !isString(depth) || depth.Value != "ci" && depth.Value != "deep" {
			return job, fmt.Sprintf("holds the job %s, whose with.depth is %s", ids[0], callerValue(depth))
		}
	}
	return id, ""
}

func callerKeys(mapping *yaml.Node) string {
	keys := make([]string, 0, len(mapping.Content)/2)
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		keys = append(keys, callerValue(mapping.Content[i]))
	}
	if len(keys) == 0 {
		return "absent"
	}
	return strings.Join(keys, ", ")
}

func callerValue(node *yaml.Node) string {
	switch node.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	case yaml.AliasNode:
		return fmt.Sprintf("the alias %q", githubapp.ShownBody(node.Value))
	case yaml.ScalarNode:
		if isString(node) {
			return fmt.Sprintf("%q", githubapp.ShownBody(node.Value))
		}
		if node.Tag == "!!null" && node.Value == "" {
			return "empty (YAML null)"
		}
		return fmt.Sprintf("%q (YAML type %q)", githubapp.ShownBody(node.Value), githubapp.ShownBody(node.Tag))
	default:
		return fmt.Sprintf("a YAML node of kind %d", node.Kind)
	}
}

func onlyValue(mapping *yaml.Node, key, what string) (*yaml.Node, string) {
	if mapping.Kind != yaml.MappingNode {
		return nil, fmt.Sprintf("%s is no mapping of keys", what)
	}
	var value *yaml.Node
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if isString(mapping.Content[i]) && mapping.Content[i].Value == key {
			if value != nil {
				return nil, fmt.Sprintf("%s names %s twice", what, key)
			}
			value = specresults.YAMLValue(mapping.Content[i+1])
		}
	}
	if value == nil {
		return nil, fmt.Sprintf("%s holds no %s", what, key)
	}
	return value, ""
}

func isCallOf(uses *yaml.Node, repository string) bool {
	call := mainsCall(repository)
	return isString(uses) && len(uses.Value) == len(call) &&
		strings.EqualFold(uses.Value[:len(repository)], repository) && uses.Value[len(repository):] == call[len(repository):]
}

func isString(node *yaml.Node) bool {
	return node.Kind == yaml.ScalarNode && node.Tag == "!!str"
}

func checksJobs(tree specgraph.Tree) []string {
	jobs := map[string]bool{}
	for _, check := range tree.Checks {
		if check.Procedure == specgraph.ProcedureProgram && check.Test != nil && check.Test.Job != "" {
			jobs[check.Test.Job] = true
		}
	}
	return slices.Sorted(maps.Keys(jobs))
}

func reportingJob(jobs []FetchedJob, checkRun, id string, key specresults.RunKey) (*FetchedJob, *ciRunRefusal) {
	var named []FetchedJob
	for _, job := range jobs {
		if job.Name == checkRun {
			named = append(named, job)
		}
	}
	switch {
	case len(named) > 1:
		return nil, refusedAs(apicode.CheckNotThisJobs,
			"attempt %d of run %d has %d jobs named %q, so the name does not say whose report %s is", key.Attempt, key.RunID, len(named), checkRun, specReportArtifact(id, key.Attempt))
	case len(named) == 0:
		return nil, nil
	case named[0].Conclusion != nil && *named[0].Conclusion == "skipped":
		return nil, nil
	}
	return &named[0], nil
}

type judgedRun struct {
	ci                   *CIResults
	reader               *specresults.Repository
	owner, name, project string
	tree                 specgraph.Tree
	files                specresults.Files
	base                 oauthwire.Run
}

func (r *judgedRun) readReport(ctx context.Context, id string, job FetchedJob) ([]specresults.Row, *ciRunRefusal, error) {
	if job.HeadSHA != r.base.SHA {
		return nil, refusedAs(apicode.CheckRunNotTheRuns, "%s", specresults.CheckRunCommitRefusal(
			githubapp.ShownBody(job.HeadSHA), fmt.Sprintf("job %q (check run %d)", job.Name, job.CheckRunID),
			fmt.Sprintf("run %d", r.base.ID), r.base.SHA)), nil
	}
	artifact, refused, err := r.listedReport(ctx, id, job)
	if err != nil || refused != nil {
		return nil, refused, err
	}
	what := fmt.Sprintf("artifact %d, %s, of run %d", artifact.ID, artifact.Name, r.base.ID)
	content, err := ReadArtifactFile(ctx, r.ci.clock, r.ci.github, r.owner, r.name, artifact, specReportFile, SpecReportLimit)
	switch {
	case errors.Is(err, ErrArtifactNotFound):
		return nil, refusedAs(apicode.ArtifactExpired, "GitHub no longer holds %s, the report of job %q: %v", what, job.Name, err), nil
	case errors.Is(err, ErrArtifactDigestMismatch):
		return nil, refusedAs(apicode.ArtifactNotItsDigest, "the bytes of %s, the report of job %q, are not its digest: %v", what, job.Name, err), nil
	case errors.Is(err, ErrArtifactTooLarge), errors.Is(err, ErrArtifactShape):
		return nil, refusedAs(apicode.ArtifactShapeRefused, "%s, the report of job %q, is no zip of the one file %s within %d bytes: %v", what, job.Name, specReportFile, SpecReportLimit, err), nil
	case err != nil:
		return nil, nil, fmt.Errorf("read the report of job %q of run %d: %w", job.Name, r.base.ID, err)
	}
	ran, err := specgraph.ReadGoTestJSON(bytes.NewReader(content))
	if err != nil {
		return nil, refusedAs(apicode.ArtifactShapeRefused, "%s of %s, the report of job %q, is no go test -json report: %v", specReportFile, what, job.Name, err), nil
	}
	planned := specreport.PlanReports(r.tree, id, ran)
	models, modelsJob := modelsOfJob(r.tree, id)
	for _, outcome := range ran {
		if aChecksTest(r.tree, id, outcome) {
			continue
		}
		why := "whose test it is: a job's report holds the tests of the checks that the files at the run's commit hold"
		if modelsJob {
			modelID, ofAModel := strings.CutPrefix(outcome.Package, specgraph.ModelsPackagePrefix)
			if !ofAModel || models[modelID] {
				continue
			}
			why = fmt.Sprintf("of the model %q: the report of a job whose checks are all models checks holds the properties of the models they name and the go tests of those models' Go comparisons",
				githubapp.ShownBody(modelID))
		}
		return nil, refusedAs(apicode.CheckNotInFiles,
			"the report of job %q, %s, holds a run of the test %q of %q, and the spec files of %s at %s hold no check of job %q %s",
			job.Name, what, githubapp.ShownBody(outcome.Test), githubapp.ShownBody(outcome.Package), r.base.Repository, r.base.SHA, id, why), nil
	}
	var rows []specresults.Row
	for _, p := range planned {
		if !specreport.Recorded(p.Outcome) {
			continue
		}
		if job.CheckRunID == 0 {
			return nil, refusedAs(apicode.CheckNotThisJobs,
				"GitHub names no check run of job %q of attempt %d of run %d, and a result names the check run of its job", job.Name, r.base.Attempt, r.base.ID), nil
		}
		facts := r.files.Checks[p.Check]
		run := r.base
		run.CheckRun = job.CheckRunID
		jobName, leg, err := r.ci.reads.JobOfCheckRun(ctx, r.reader, run, githubapp.CheckRun{ID: job.CheckRunID, Name: job.Name, HeadSHA: job.HeadSHA}, p.Check, facts)
		var notThisJob *specresults.NotThisJobError
		switch {
		case errors.As(err, &notThisJob):
			return nil, refusedAs(apicode.CheckNotThisJobs, "%s", notThisJob.Words), nil
		case err != nil:
			return nil, nil, err
		}
		rows = append(rows, specresults.Row{
			Project: r.project, Check: p.Check, ProcedureDigest: facts.Digest, Job: jobName, Leg: leg, Run: run,
			Verdict: p.Outcome, Observed: specresults.CutObserved(p.Observed),
			Test: model.SpecCheckTest{Runner: facts.Runner, Selector: facts.Selector, Job: facts.Job},
		})
	}
	return rows, nil, nil
}

func (r *judgedRun) listedReport(ctx context.Context, id string, job FetchedJob) (FetchedArtifact, *ciRunRefusal, error) {
	report, runID := specReportArtifact(id, r.base.Attempt), r.base.ID
	listed, err := ListWorkflowRunArtifacts(ctx, r.ci.clock, r.ci.github, r.owner, r.name, runID, report)
	if err != nil {
		return FetchedArtifact{}, nil, err
	}
	var newest *FetchedArtifact
	for i, artifact := range listed {
		if artifact.Name != report {
			continue
		}
		if artifact.RunID != runID {
			return FetchedArtifact{}, refusedAs(apicode.ArtifactNotTheRuns,
				"GitHub lists artifact %d, %s, among the artifacts of run %d, and names it an artifact of run %d: a job's report is an artifact of its own run",
				artifact.ID, report, runID, artifact.RunID), nil
		}
		if newest == nil || artifact.ID > newest.ID {
			newest = &listed[i]
		}
	}
	switch {
	case newest == nil:
		return FetchedArtifact{}, refusedAs(apicode.ArtifactMissing,
			"GitHub lists no artifact %s of attempt %d of run %d, the report job %q (check run %d) uploads for the checks of the spec files that name it", report, r.base.Attempt, runID, job.Name, job.CheckRunID), nil
	case newest.Expired:
		return FetchedArtifact{}, refusedAs(apicode.ArtifactExpired,
			"GitHub lists artifact %d, %s, of run %d, the report of job %q, as expired: its bytes are no longer kept", newest.ID, report, runID, job.Name), nil
	}
	return *newest, nil, nil
}

func aChecksTest(tree specgraph.Tree, id string, outcome specgraph.TestOutcome) bool {
	return slices.ContainsFunc(tree.Checks, func(check specgraph.Check) bool {
		if !ofJob(check, id) {
			return false
		}
		matched, err := specgraph.MatchTests(*check.Test, []specgraph.TestOutcome{outcome})
		return err == nil && len(matched) == 1
	})
}

func ofJob(check specgraph.Check, id string) bool {
	return check.Procedure == specgraph.ProcedureProgram && check.Test != nil && check.Test.Job == id
}

func modelsOfJob(tree specgraph.Tree, id string) (models map[string]bool, modelsJob bool) {
	for _, check := range tree.Checks {
		if !ofJob(check, id) {
			continue
		}
		if check.Test.Runner != "models" {
			return nil, false
		}
		if !modelsJob {
			models, modelsJob = map[string]bool{}, true
		}
		if modelID, _, err := specgraph.ParseModelSelector(check.Test.Selector); err == nil {
			models[modelID] = true
		}
	}
	return models, modelsJob
}

func valueOf(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
