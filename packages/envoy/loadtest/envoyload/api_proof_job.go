package envoyload

// api_proof_job.go is side B's registered executor api_accounting, the h-v-api-accounting Job
// (COUNTERS.md, "The own-head proof" and "The thirty proof controls") through side A's
// external-test primitive (README, "External tests"). It runs the one fixed native command of the
// own-head proof from packages/envoy of the exact consumer head. That test starts its own
// in-process NATS server and builds the listener and Dispatch with the Job's Go toolchain; the
// executor gives it the Job's private Postgres, started with CI's settings, since the attempt's own
// Postgres allows too few connections for it (capture.sh's contract_postgres says why). The record
// keeps the command's real exit, its whole output and the export its test writes under
// ENVOY_API_PROOF_DIR. The executor's finalizer then reads that evidence back: it keeps each case's
// ledger from go test's output and the export, stores the export whole, and runs side B's J9
// completeness copies of the duplicate-aware cut reader on the native cuts. It reimplements no J
// case and starts no profile load.
//
// A source control (mode native_control) runs the unmodified command first, then the same command
// in a git worktree of the exact head with the control's committed patch applied, so the harness's
// own checkout is never patched; it matches when its named native step fails while the unmodified
// command passed. A saved-input copy (mode input_copy) runs the reader on a separate copy of the
// unmodified run's export, changed as the control's JSON input says; it matches when the named
// completeness check fails on the copy while the original passed.

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// ExecutorAPIAccounting is the executor of h-v-api-accounting's runs.
const ExecutorAPIAccounting = "api_accounting"

const (
	apiProofCheck = "h-v-api-accounting"
	// apiProofTest is the inherited native test, run from packages/envoy.
	apiProofTest = "TestJetStreamRequestObservationsKeepTheirSourcesAndCuts"
	// apiProofExportDir is the export's directory under $RUN, and apiProofStream its stream of
	// records (cmd/dispatch/jsapi_proof_export_test.go).
	apiProofExportDir = "api-proof"
	apiProofStream    = "api-proof.jsonl"
	// apiProofArchive is an export directory whole, as one gzip tar.
	apiProofArchive = "api-proof.tgz"
	// apiProofOriginalDir is $RUN of a source control's unmodified command, run by the child
	// apiProofOriginalInstance.
	apiProofOriginalDir      = "original"
	apiProofOriginalInstance = "api-proof-original"
	// apiProofCopyDir holds a saved-input copy's changed objects in the attempt's store.
	apiProofCopyDir       = "api-proof-copy"
	apiProofFinalizerName = "api_accounting.proof"
	// apiProofPostgresPort names the private Postgres's socket file, apart from the attempt's 55433.
	apiProofPostgresPort = "55434"

	apiProofModeNormal = "normal"
	apiProofModeSource = "native_control"
	apiProofModeInput  = "input_copy"

	apiClauseNativeExact  = "api-accounting.native-exact"
	apiClauseCompleteness = "api-accounting.completeness"

	// The knobs of a control run: its committed control file under controls/, its owning case
	// and the step it must fail (a native assertion id, or a completeness check of an input copy).
	knobAPIProofControl = "api_proof_control"
	knobAPIProofCase    = "api_proof_case"
	knobAPIProofStep    = "api_proof_step"

	// J9's restart, as the export labels it: the old lifetime's cut, the restarted lifetime's
	// closing cut, and the host readings before the restart and after the closing cut.
	apiProofOldCut     = "J9 restart: old cut"
	apiProofClosingCut = "J9 restart: closing cut"
	apiProofHostBefore = "J9 restart: host before"
	apiProofHostAfter  = "J9 restart: host after"

	// The lifetime's two series, metrics.LifetimeIDMetric and metrics.LifetimeStartMetric
	// (internal/metrics/process_identity.go), which listenertest.APIMetricNames lists with the
	// bank's seven.
	apiLifetimeIDMetric    = "envoy_jetstream_api_lifetime_id"
	apiLifetimeStartMetric = "envoy_jetstream_api_lifetime_start_seconds"

	// The completeness checks of the J9 consumer adapter (testdata/api-proof-v1.schema.json).
	apiCheckFourParts     = "four_parts"
	apiCheckBothEndpoints = "both_endpoints"
	apiCheckOneLifetime   = "one_lifetime"
	apiCheckTimeOrder     = "time_order"
	apiCheckHostBracket   = "host_bracket"
	apiCheckBalance       = "balance"
)

var (
	// apiProofArgv and apiProofEnv are H10A's native command, from packages/envoy: the record
	// keeps them as written, and the driver expands $RUN and $LEGION_TEST_PG_DSN alone.
	apiProofArgv = []string{"go", "test", "-v", "-count=1", "-run", "^" + apiProofTest + "$", "./cmd/dispatch"}
	apiProofEnv  = map[string]string{"DISPATCH_TEST_DATABASE_URL": "$LEGION_TEST_PG_DSN", "ENVOY_API_PROOF_DIR": "$RUN/" + apiProofExportDir}

	// apiProofCases are the export's case ids of the ten native subtests and of the counts-off
	// rows of J5 and J6, each with its subtest's name under the root test.
	apiProofCases = []struct{ id, test string }{
		{"J1", "J1/coded_answers"}, {"J2", "J2/compound_and_concurrent"}, {"J3", "J3/listing_pages"},
		{"J4", "J4/permission_sets"}, {"J5", "J5/local_refusals"}, {"J6", "J6/unclear_ends"},
		{"J7", "J7/late_answer"}, {"J8", "J8/late_raw_refusal"}, {"J9", "J9/cuts_and_lifetimes"},
		{"J10", "J10/every_reset_request"}, {"counts_off", "J5_J6/counts_off"},
	}

	// apiProofControls is each of the thirty proof controls with its owning case, and
	// apiProofInputControls the two saved-input copies among them; every other one is a compiled
	// source fault (COUNTERS.md, "The thirty proof controls").
	apiProofControls = map[string]string{
		"subtract-operations": "J2", "sdk-wrapper-caller": "J2", "sdk-error-as-refusal": "J5", "validation-as-attempt": "J5",
		"deadline-lookback": "J7", "drop-late-refusal": "J8", "mixed-cut-stored-b": "J9", "mixed-cut-negative-b": "J9",
		"clamp-invalid": "J9", "join-lifetimes": "J9", "late-install": "J9", "future-times": "J9",
		"first-reset-gate-only": "J10", "reset-deletes-only": "J10", "legacy-channel-list": "J3", "double-answer": "J1",
		"publish-as-attempt": "J4", "next-as-attempt": "J4", "balance-as-inflight": "J6", "observer-refuses-native": "J5",
		"operation-per-request": "J2", "double-attempt": "J1", "double-coded-answer": "J1", "publish-as-refusal": "J4",
		"next-as-refusal": "J4", "missing-endpoint": "J9", "missing-lifetime-part": "J9", "drop-coded-answer": "J1",
		"wrong-raw-caller": "J1", "swap-operation-kind": "J1",
	}
	apiProofInputControls = []string{"missing-endpoint", "missing-lifetime-part"}

	apiProofChecks = []string{apiCheckFourParts, apiCheckBothEndpoints, apiCheckOneLifetime, apiCheckTimeOrder, apiCheckHostBracket, apiCheckBalance}

	apiProofControlFile = regexp.MustCompile(`^controls/api-proof-([-a-z0-9]+)\.(patch|json)$`)
)

// apiProofArtifacts are the files under $RUN a run of mode must write: the export's stream, and
// for a source control the unmodified command's stream and its export whole.
func apiProofArtifacts(mode string) []string {
	out := []string{apiProofExportDir + "/" + apiProofStream}
	if mode == apiProofModeSource {
		out = append(out, apiProofOriginalDir+"/"+apiProofExportDir+"/"+apiProofStream, apiProofOriginalDir+"/"+apiProofArchive)
	}
	return out
}

func init() {
	RegisterExecutor(ExecutorAPIAccounting, apiProofExecutor{postgres: startAPIProofPostgres, toolchain: apiProofToolchain, source: prepareAPIProofSource}.run)
	RegisterRunRule("api-accounting", apiProofRunApplies, apiProofRunRule)
}

// apiProofControlPlan is the control a run names: its id, source or input, its file under
// controls/, its owning case, the step it must fail and the clause that fails with it.
type apiProofControlPlan struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	File           string `json:"file"`
	OwningCase     string `json:"owning_case"`
	Step           string `json:"step"`
	ExpectedClause string `json:"expected_clause"`
}

// apiProofRunView is what the plan of a run of api_accounting reads, from its run file or its
// record's run and descriptor.
type apiProofRunView struct {
	Checks     []string
	Knobs      map[string]any
	ExpectFail []string
	MustPass   bool
	Argv       []string
	Env        map[string]string
	Artifacts  []string
	Mode       string
}

// apiProofPlanOf is the control a run of api_accounting names, nil for the normal run, or every
// reason its run is refused: a run serves h-v-api-accounting alone with H10A's native command as
// written and its mode's artifacts; the normal run names no control and expects no failure; a
// control names one of the thirty by its committed file, with its owning case and its step, and
// expects its one clause to fail.
func apiProofPlanOf(v apiProofRunView) (*apiProofControlPlan, error) {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if !slices.Equal(v.Checks, []string{apiProofCheck}) {
		add("checks %v: a run of executor %s serves %s alone", v.Checks, ExecutorAPIAccounting, apiProofCheck)
	}
	if !slices.Equal(v.Argv, apiProofArgv) {
		add("external_test.argv %q is not the native command %q", v.Argv, apiProofArgv)
	}
	if !maps.Equal(v.Env, apiProofEnv) {
		add("external_test.env %v is not the native command's %v: its database is the Job's private Postgres and its export is $RUN/%s", v.Env, apiProofEnv, apiProofExportDir)
	}
	switch v.Mode {
	case apiProofModeNormal, apiProofModeSource, apiProofModeInput:
		if !slices.Equal(v.Artifacts, apiProofArtifacts(v.Mode)) {
			add("external_test.expected_artifacts %q, want %q for mode %s", v.Artifacts, apiProofArtifacts(v.Mode), v.Mode)
		}
	default:
		add("external_test.mode %q is not %s, %s or %s", v.Mode, apiProofModeNormal, apiProofModeSource, apiProofModeInput)
	}
	if v.MustPass {
		add("must_pass is refused: the normal run is the check's own run, and a control expects its clause to fail")
	}
	for _, name := range slices.Sorted(maps.Keys(v.Knobs)) {
		if name != knobAPIProofControl && name != knobAPIProofCase && name != knobAPIProofStep {
			add("knobs.%s is no knob of executor %s", name, ExecutorAPIAccounting)
		}
	}
	if v.Mode == apiProofModeNormal {
		if len(v.Knobs) > 0 {
			add("knobs %v: the normal run names no control", slices.Sorted(maps.Keys(v.Knobs)))
		}
		if len(v.ExpectFail) > 0 {
			add("expect_fail %v: the normal run expects every clause to pass", v.ExpectFail)
		}
		return nil, errors.Join(errs...)
	}
	knob := func(name string) string {
		s, ok := v.Knobs[name].(string)
		if !ok || s == "" {
			add("knobs.%s is required for mode %s", name, v.Mode)
		}
		return s
	}
	plan := &apiProofControlPlan{File: knob(knobAPIProofControl), OwningCase: knob(knobAPIProofCase), Step: knob(knobAPIProofStep)}
	m := apiProofControlFile.FindStringSubmatch(plan.File)
	if m == nil {
		add("knobs.%s %q is not controls/api-proof-<id>.patch or .json", knobAPIProofControl, plan.File)
		return nil, errors.Join(errs...)
	}
	plan.ID = m[1]
	owning, known := apiProofControls[plan.ID]
	input := slices.Contains(apiProofInputControls, plan.ID)
	plan.Kind, plan.ExpectedClause = "source", apiClauseNativeExact
	if input {
		plan.Kind, plan.ExpectedClause = "input", apiClauseCompleteness
	}
	switch {
	case !known:
		add("knobs.%s names %s, which is none of the thirty proof controls", knobAPIProofControl, plan.ID)
	case input != (m[2] == "json") || input != (v.Mode == apiProofModeInput):
		add("control %s is a %s control, so its file is controls/api-proof-%s.%s and its mode %s", plan.ID, plan.Kind, plan.ID,
			map[bool]string{true: "json", false: "patch"}[input], map[bool]string{true: apiProofModeInput, false: apiProofModeSource}[input])
	case plan.OwningCase != owning:
		add("knobs.%s %q, want %s's owning case %s", knobAPIProofCase, plan.OwningCase, plan.ID, owning)
	}
	if input && plan.Step != "" && !slices.Contains(apiProofChecks, plan.Step) {
		add("knobs.%s %q is no completeness check (%s)", knobAPIProofStep, plan.Step, strings.Join(apiProofChecks, ", "))
	}
	if !slices.Equal(v.ExpectFail, []string{plan.ExpectedClause}) {
		add("expect_fail %v, want [%s], the clause control %s fails", v.ExpectFail, plan.ExpectedClause, plan.ID)
	}
	return plan, errors.Join(errs...)
}

// apiProofRunApplies applies the rule to a run of api_accounting, a run of h-v-api-accounting, and
// a run that names a knob of a control of either.
func apiProofRunApplies(rf *RunFile) bool {
	return rf.Executor == ExecutorAPIAccounting || slices.Contains(rf.Checks, apiProofCheck) ||
		slices.ContainsFunc(slices.Collect(maps.Keys(rf.Knobs)), func(k string) bool { return strings.HasPrefix(k, "api_proof_") })
}

// apiProofRunRule refuses a run of h-v-api-accounting that is no run of api_accounting, and a run
// of api_accounting that builds a program, patches the harness's checkout, runs at another commit
// than the head, or breaks apiProofPlanOf.
func apiProofRunRule(rf *RunFile) error {
	if rf.Executor != ExecutorAPIAccounting {
		return fmt.Errorf("executor %s: %s and the api_proof knobs belong to executor %s", rf.Executor, apiProofCheck, ExecutorAPIAccounting)
	}
	var errs []error
	if rf.Variant != VariantNormal {
		errs = append(errs, fmt.Errorf("variant %s: a run of executor %s is normal", rf.Variant, ExecutorAPIAccounting))
	}
	if len(rf.Builds) > 0 {
		errs = append(errs, errors.New("builds: the native test builds its own binaries from the head's checkout"))
	}
	if len(rf.Harness.Controls) > 0 {
		errs = append(errs, errors.New("harness.controls: a source control's patch applies in a worktree of its own, never to the harness's checkout"))
	}
	et := rf.ExternalTest
	if et == nil {
		return errors.Join(append(errs, errors.New("external_test is required"))...)
	}
	if et.SourceCommit != headCommit {
		errs = append(errs, fmt.Errorf("external_test.source_commit %q, want head: the proof runs at the exact consumer head", et.SourceCommit))
	}
	_, err := apiProofPlanOf(apiProofRunView{Checks: rf.Checks, Knobs: rf.Knobs, ExpectFail: rf.ExpectFail, MustPass: rf.MustPass,
		Argv: et.Argv, Env: et.Env, Artifacts: et.ExpectedArtifacts, Mode: et.Mode})
	return errors.Join(append(errs, err)...)
}

// apiProofPostgres is the Job's private Postgres: its DSN, the CI settings line it started with,
// and its socket's directory.
type apiProofPostgres struct {
	DSN      string `json:"dsn"`
	Settings string `json:"settings"`
	Dir      string `json:"socket_dir"`
}

// apiProofExecutor is the api_accounting executor. postgres starts the private Postgres, toolchain
// names the Go toolchain that builds the test, and source makes a source control's patched
// checkout and answers its packages/envoy.
type apiProofExecutor struct {
	postgres  func(ctx context.Context, rec *AttemptRecorder, source string) (apiProofPostgres, error)
	toolchain func(ctx context.Context, source string) (string, error)
	source    func(ctx context.Context, rec *AttemptRecorder, source, commit, patch string) (string, error)
}

// run checks the run's descriptor against the plan, prepares the control, the toolchain and the
// private Postgres, runs a source control's unmodified command, adds the finalizer, and runs the
// native command through RunExternalTest, which publishes the one end record. A step that fails
// before the command writes failed.json, or results.json cut_short where the work deadline cut it,
// with the descriptor and no invented exit.
func (x apiProofExecutor) run(ctx context.Context, in ExecutorInput) (EndRecord, error) {
	rec, cfg := in.Recorder, in.ExternalTest
	if rec == nil {
		return EndRecord{}, errors.New("executor api_accounting: no recorder")
	}
	cfg.Bound = cmp.Or(cfg.Bound, in.Bound)
	spec := cfg.Spec
	ext := ExtensionObject{
		"schema":        1,
		"check":         apiProofCheck,
		"mode":          spec.Mode,
		"source_commit": spec.SourceCommit,
		"command":       map[string]any{"dir": "packages/envoy", "argv": apiProofArgv, "env": apiProofEnv},
		"nats":          "the native test's own in-process server",
	}
	cases := map[string]string{}
	for _, c := range apiProofCases {
		cases[c.id] = c.test
	}
	ext["cases"] = cases
	work, cancel := context.WithDeadline(ctx, rec.DeadlineAt.Add(-DeadlineReserve))
	defer cancel()
	fail := func(kind string, cause error) (EndRecord, error) {
		cut := reserveCut(ctx, work)
		end, _, err := rec.FinalizeAndPublish(context.WithoutCancel(ctx), FinalizeConfig{
			Bound: cfg.Bound, CutShort: cut, Failed: !cut,
			Failures: []FailureRecord{{Kind: kind, Detail: cause.Error(), At: new(time.Now().UTC())}},
			ShutdownEvidence: func(_ context.Context, _ []ProcessOutput, e *ExecutionRecord, _ *LoadSections) []FailureRecord {
				e.Executor = ExecutorAPIAccounting
				if e.ExternalTest == nil {
					e.ExternalTest = new(spec.clone())
				}
				e.Extension = ext
				return nil
			},
		})
		return end, err
	}

	plan, err := apiProofPlanOf(apiProofRunView{Checks: rec.Run.Checks, Knobs: rec.Run.Knobs, ExpectFail: rec.Run.ExpectFail, MustPass: rec.Run.MustPass,
		Argv: spec.Argv, Env: spec.Env, Artifacts: spec.ExpectedArtifacts, Mode: spec.Mode})
	switch {
	case err != nil:
		return fail("setup", err)
	case spec.SourceCommit != rec.Harness.Commit:
		return fail("setup", fmt.Errorf("source_commit %s is not the harness's head %s: the proof runs at the exact consumer head", spec.SourceCommit, rec.Harness.Commit))
	case cfg.Dir == "" || cfg.RunDir == "":
		return fail("setup", errors.New("the native command has no packages/envoy or no $RUN directory"))
	}
	var control *apiProofControlInput
	if plan != nil {
		if control, err = readAPIProofControl(controlsRoot(cfg.Dir), *plan); err != nil {
			return fail("control", err)
		}
		ext["control"] = map[string]any{"id": plan.ID, "kind": plan.Kind, "file": map[string]string{"path": plan.File, "sha256": control.sha256},
			"owning_case": plan.OwningCase, "step": plan.Step, "expected_clause": plan.ExpectedClause, "base_commit": spec.SourceCommit}
	}
	if err := notStarted(work, "the toolchain's check"); err != nil {
		return fail("setup", err)
	}
	goVersion, err := x.toolchain(work, cfg.Dir)
	if err != nil {
		return fail("setup", err)
	}
	ext["toolchain"] = map[string]string{"go": goVersion}
	if err := notStarted(work, "the private Postgres"); err != nil {
		return fail("setup", err)
	}
	pg, err := x.postgres(work, rec, cfg.Dir)
	if err != nil {
		return fail("setup", err)
	}
	ext["postgres"] = pg

	dir := cfg.Dir
	var original *apiProofOriginal
	if plan != nil && plan.Kind == "source" {
		if original, err = runAPIProofOriginal(work, rec, cfg, pg.DSN); err != nil {
			return fail("execution", err)
		}
		if err := notStarted(work, "the control's checkout"); err != nil {
			return fail("control", err)
		}
		if dir, err = x.source(work, rec, cfg.Dir, spec.SourceCommit, control.path); err != nil {
			return fail("control", fmt.Errorf("control %s: %w", plan.ID, err))
		}
	}
	rec.Finalizers = append(rec.Finalizers, apiProofFinalizer(control, cfg.RunDir, rec.Harness.Commit, original))
	return rec.RunExternalTest(ctx, ExternalTestConfig{Spec: spec, Dir: dir, RunDir: cfg.RunDir, PostgresDSN: pg.DSN, BaseEnv: cfg.BaseEnv,
		Binaries: cfg.Binaries, Bound: cfg.Bound, Extension: ext})
}

// apiProofControlInput is a control as committed: its plan, its file's path and SHA-256, and a
// saved-input copy's input.
type apiProofControlInput struct {
	plan   apiProofControlPlan
	path   string
	sha256 string
	input  *apiProofInput
}

// apiProofInput is a saved-input copy's committed JSON input (controls/api-proof-<id>.json).
type apiProofInput struct {
	Comment         string `json:"$comment"`
	Schema          int    `json:"schema"`
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	OwningCase      string `json:"owning_case"`
	ExpectedClause  string `json:"expected_clause"`
	RequiredFailure struct {
		Check     string `json:"check"`
		Assertion string `json:"assertion"`
	} `json:"required_failure"`
	Source struct {
		Export string `json:"export"`
		Writer string `json:"writer"`
	} `json:"source"`
	Select struct {
		Record string `json:"record"`
		Case   string `json:"case"`
		Label  string `json:"label"`
	} `json:"select"`
	Transformation apiProofTransformation `json:"transformation"`
}

// apiProofTransformation is how a saved-input copy changes the selected record: remove_record
// removes it; remove_sample removes from its object the one sample of series with labels.
type apiProofTransformation struct {
	Op          string            `json:"op"`
	Object      string            `json:"object,omitempty"`
	Series      string            `json:"series,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Description string            `json:"description"`
}

// readAPIProofControl reads the control's committed file under root and refuses one that names
// another case, step or clause than the run: a patch's header lines "Owning case:" and "Required
// failing step:", or an input's fields.
func readAPIProofControl(root string, plan apiProofControlPlan) (*apiProofControlInput, error) {
	path := filepath.Join(root, filepath.FromSlash(plan.File))
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("control %s: %w", plan.ID, err)
	}
	c := &apiProofControlInput{plan: plan, path: path, sha256: sha256Hex(data)}
	if plan.Kind == "source" {
		head, _, _ := bytes.Cut(data, []byte("\ndiff --git "))
		var owning, step string
		for line := range strings.Lines(string(head)) {
			line = strings.TrimRight(line, "\n")
			if v, ok := strings.CutPrefix(line, "Owning case: "); ok {
				owning, _, _ = strings.Cut(v, " ")
			}
			if v, ok := strings.CutPrefix(line, "Required failing step: "); ok {
				step = v
			}
		}
		if owning != plan.OwningCase || step != plan.Step {
			return nil, fmt.Errorf("control %s: the run names case %s and step %q; the patch's header names case %s and step %q", plan.ID, plan.OwningCase, plan.Step, owning, step)
		}
		return c, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var in apiProofInput
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("control %s: %w", plan.ID, err)
	}
	switch {
	case in.Schema != 1 || in.ID != plan.ID || in.Kind != "input" || in.OwningCase != plan.OwningCase || in.ExpectedClause != plan.ExpectedClause:
		return nil, fmt.Errorf("control %s: the input names schema %d, id %s, kind %s, case %s, clause %s", plan.ID, in.Schema, in.ID, in.Kind, in.OwningCase, in.ExpectedClause)
	case in.RequiredFailure.Check != plan.Step:
		return nil, fmt.Errorf("control %s: the run names the check %q; the input names %q", plan.ID, plan.Step, in.RequiredFailure.Check)
	case in.Source.Export != apiProofStream || in.Select.Record != "cut":
		return nil, fmt.Errorf("control %s: the input selects a %q of %q, not a cut of %s", plan.ID, in.Select.Record, in.Source.Export, apiProofStream)
	case in.Transformation.Op != "remove_record" && (in.Transformation.Op != "remove_sample" || in.Transformation.Object != "response" || in.Transformation.Series == ""):
		return nil, fmt.Errorf("control %s: transformation %+v is neither remove_record nor remove_sample of the selected cut's response", plan.ID, in.Transformation)
	}
	c.input = &in
	return c, nil
}

// apiProofToolchain is the version of the Go toolchain that builds the native test in source.
func apiProofToolchain(ctx context.Context, source string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "env", "GOVERSION")
	cmd.Dir = source
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("the Go toolchain: go env GOVERSION: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// startAPIProofPostgres starts the Job's private Postgres as recorded children of rec, which the
// finalization stops: initdb, then a supervisor that starts the server on its Unix socket alone
// with the line .github/scripts/postgres-service-settings.sh --command prints (CI's settings,
// max_connections among them) and pg_textsearch preloaded, then pgvector and a read-back of the
// settings. Its directory is a short one of its own, since a socket's path holds at most 107 bytes.
func startAPIProofPostgres(ctx context.Context, rec *AttemptRecorder, source string) (apiProofPostgres, error) {
	script := filepath.Join(source, "..", "..", ".github", "scripts", "postgres-service-settings.sh")
	out, err := exec.CommandContext(ctx, "bash", script, "--command").Output()
	settings := strings.TrimSpace(string(out))
	if err != nil || !strings.HasPrefix(settings, "postgres ") {
		return apiProofPostgres{}, fmt.Errorf("Postgres setup: %s --command printed %q (%v), not a server command line", script, settings, err)
	}
	bin, err := exec.LookPath("pg_ctl")
	if err != nil {
		matches, globErr := filepath.Glob("/usr/lib/postgresql/*/bin/pg_ctl")
		if globErr != nil || len(matches) == 0 {
			return apiProofPostgres{}, errors.New("Postgres setup: pg_ctl is not installed")
		}
		slices.Sort(matches)
		bin = matches[len(matches)-1]
	}
	dir, err := os.MkdirTemp("", "api-proof-pg-")
	if err != nil {
		return apiProofPostgres{}, err
	}
	pg := apiProofPostgres{Settings: settings, Dir: dir}
	pgBin := filepath.Dir(bin)
	if err := apiProofStep(ctx, rec, "initdb", "api-proof-postgres-init", exec.Command(filepath.Join(pgBin, "initdb"), "-D", filepath.Join(dir, "data"),
		"-U", "postgres", "--auth=trust", "--encoding=UTF8", "--locale=C.UTF-8", "--no-sync")); err != nil {
		return pg, err
	}
	supervise := `trap '"$1" -D "$2/data" -m fast -w stop || exit $?' EXIT
trap 'exit 0' TERM INT
"$1" -D "$2/data" -l "$2/server.log" -o "-k $2 -c listen_addresses= -p $3 -c shared_preload_libraries=pg_textsearch $4" -w start || exit
: > "$2/ready"
while :; do sleep 1 & wait $!; done`
	if err := notStarted(ctx, "api-proof-postgres"); err != nil {
		return pg, err
	}
	supervisor, err := rec.StartChild(context.WithoutCancel(ctx), "postgres", "api-proof-postgres",
		exec.Command("/bin/sh", "-c", supervise, "api-proof-postgres", bin, dir, apiProofPostgresPort, strings.TrimPrefix(settings, "postgres ")))
	if err != nil {
		return pg, err
	}
	ready, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return pg, err
		}
		select {
		case <-supervisor.Done():
			return pg, errors.New("Postgres setup: the private Postgres ended before readiness; see output api-proof-postgres")
		default:
		}
		if err := workloadSleep(ready, 100*time.Millisecond); err != nil {
			return pg, fmt.Errorf("Postgres setup: the private Postgres was not ready: %w", err)
		}
	}
	psql := func(args ...string) *exec.Cmd {
		return exec.Command(filepath.Join(pgBin, "psql"), append([]string{"-h", dir, "-p", apiProofPostgresPort, "-U", "postgres", "-d", "postgres", "-XA", "-v", "ON_ERROR_STOP=1"}, args...)...)
	}
	if err := apiProofStep(ready, rec, "psql", "api-proof-postgres-vector", psql("-c", "CREATE EXTENSION IF NOT EXISTS vector")); err != nil {
		return pg, err
	}
	if err := apiProofStep(ready, rec, "psql", "api-proof-postgres-settings", psql("-c",
		"select name, setting from pg_settings where name in ('max_connections', 'superuser_reserved_connections', 'fsync', 'full_page_writes', 'synchronous_commit', 'max_prepared_transactions', 'pg_textsearch.compress_segments', 'shared_preload_libraries', 'listen_addresses', 'unix_socket_directories', 'port') order by name",
		"-c", "select extname, extversion from pg_extension order by extname")); err != nil {
		return pg, err
	}
	pg.DSN = (&url.URL{Scheme: "postgres", User: url.User("postgres"), Host: "localhost:" + apiProofPostgresPort, Path: "/postgres",
		RawQuery: url.Values{"host": {dir}, "sslmode": {"disable"}}.Encode()}).String()
	return pg, nil
}

// apiProofStep runs cmd as the recorded child instance of program, and fails unless it exits 0;
// its output stays in the record. No step starts once ctx has ended.
func apiProofStep(ctx context.Context, rec *AttemptRecorder, program, instance string, cmd *exec.Cmd) error {
	if err := notStarted(ctx, instance); err != nil {
		return err
	}
	spool, err := rec.StartChild(context.WithoutCancel(ctx), program, instance, cmd)
	if err != nil {
		return err
	}
	select {
	case <-spool.Done():
	case <-ctx.Done():
		return fmt.Errorf("%s did not end: %w", instance, ctx.Err())
	}
	if !spool.Output().WaitResult.Succeeded() {
		return fmt.Errorf("%s failed; see its output", instance)
	}
	return nil
}

// prepareAPIProofSource makes a source control's checkout: a detached git worktree of commit, the
// exact head, apart from source's checkout, with the control's patch checked and applied from its
// root, each step a recorded child. It answers the worktree's packages/envoy.
func prepareAPIProofSource(ctx context.Context, rec *AttemptRecorder, source, commit, patch string) (string, error) {
	tmp, err := os.MkdirTemp("", "api-proof-control-")
	if err != nil {
		return "", err
	}
	tree := filepath.Join(tmp, "src")
	for _, s := range []struct {
		instance string
		args     []string
	}{
		{"api-proof-worktree", []string{"-C", source, "worktree", "add", "--detach", tree, commit}},
		{"api-proof-apply-check", []string{"-C", tree, "apply", "--check", patch}},
		{"api-proof-apply", []string{"-C", tree, "apply", patch}},
	} {
		if err := apiProofStep(ctx, rec, "git", s.instance, exec.Command("git", s.args...)); err != nil {
			return "", err
		}
	}
	return filepath.Join(tree, "packages", "envoy"), nil
}

// apiProofOriginal is a source control's run of the unmodified command: its $RUN and whether its
// bound ended it.
type apiProofOriginal struct {
	runDir   string
	timedOut bool
}

// runAPIProofOriginal runs the unmodified native command from cfg.Dir as the recorded child
// apiProofOriginalInstance, with $RUN its own directory under cfg.RunDir and the private Postgres,
// within half the descriptor's max_duration so the control's own command keeps the other half,
// then writes that run's export whole as its archive.
func runAPIProofOriginal(ctx context.Context, rec *AttemptRecorder, cfg ExternalTestConfig, dsn string) (*apiProofOriginal, error) {
	o := &apiProofOriginal{runDir: filepath.Join(cfg.RunDir, apiProofOriginalDir)}
	if err := os.MkdirAll(o.runDir, 0o755); err != nil {
		return nil, err
	}
	spec := cfg.Spec
	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = cfg.Dir
	base := cfg.BaseEnv
	if base == nil {
		base = os.Environ()
	}
	cmd.Env = append(append(slices.Clone(base), "LEGION_TEST_PG_DSN="+dsn), ExpandExternalTestEnv(spec.Env, o.runDir, dsn)...)
	if err := notStarted(ctx, "the unmodified native command"); err != nil {
		return nil, err
	}
	spool, err := rec.StartChild(context.WithoutCancel(ctx), ExecutorExternalTest, apiProofOriginalInstance, cmd)
	if err != nil {
		return nil, err
	}
	timer := time.NewTimer(time.Duration(spec.MaxDurationS * float64(time.Second) / 2))
	defer timer.Stop()
	select {
	case <-spool.Done():
	case <-timer.C:
		o.timedOut = true
	case <-ctx.Done():
		o.timedOut = true
	}
	if o.timedOut {
		_ = spool.Signal(syscall.SIGTERM)
		select {
		case <-spool.Done():
		case <-time.After(killGrace):
		}
	}
	if data, err := apiProofArchiveOf(filepath.Join(o.runDir, apiProofExportDir)); err == nil {
		if err := os.WriteFile(filepath.Join(o.runDir, apiProofArchive), data, 0o644); err != nil {
			return nil, err
		}
	}
	return o, nil
}

// apiProofArchiveOf is the directory dir whole, each regular file under it named
// api-proof/<path>, as one gzip tar.
func apiProofArchiveOf(dir string) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: apiProofExportDir + "/" + filepath.ToSlash(rel), Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// apiProofRecord is the finalizer's record: the measured command's ledger, its export's archive,
// a source control's unmodified run, a saved-input copy, the control's match, and the verdict.
type apiProofRecord struct {
	Schema       int                    `json:"schema"`
	Mode         string                 `json:"mode"`
	SourceCommit string                 `json:"source_commit"`
	Native       apiProofRunResult      `json:"native"`
	Archive      *ObjectRef             `json:"archive"`
	Original     *apiProofRunResult     `json:"original,omitempty"`
	Copy         *apiProofCopyResult    `json:"copy,omitempty"`
	Control      *apiProofControlResult `json:"control"`
	Problems     []string               `json:"problems"`
	Verdict      string                 `json:"verdict"`
}

// apiProofFinalizer is the finalizer that reads back the measured command's evidence: go test's
// output from its stored stream, the export from $RUN, and, for a control, the unmodified run or
// the copy. It stores the export whole and gives the run's verdict: pass for a normal run whose
// every case and completeness check passed, or a control that matched; incomplete where evidence
// is missing; fail otherwise.
func apiProofFinalizer(control *apiProofControlInput, runDir, readerCommit string, original *apiProofOriginal) Finalizer {
	mode := apiProofModeNormal
	if control != nil {
		mode = map[string]string{"source": apiProofModeSource, "input": apiProofModeInput}[control.plan.Kind]
	}
	return Finalizer{Name: apiProofFinalizerName, Observer: ExecutorAPIAccounting, Run: func(ctx context.Context, in *FinalizationInput) (FinalizerResult, error) {
		reader, ok := in.Store.(ObjectReader)
		if !ok {
			return FinalizerResult{}, errors.New("the attempt's store cannot be read back, so go test's output cannot be judged")
		}
		instance := "external-test"
		if in.Execution.InstanceID != nil {
			instance = *in.Execution.InstanceID
		}
		native := apiProofEvidence{exit: in.Execution.Exit, dir: filepath.Join(runDir, apiProofExportDir)}
		native.output, native.outputErr = apiProofStdout(ctx, reader, in.Outputs, instance)
		rec := apiProofRecord{Schema: 1, Mode: mode, SourceCommit: readerCommit, Native: judgeAPIProofRun(native, readerCommit)}
		if data, err := apiProofArchiveOf(native.dir); err != nil {
			rec.Problems = append(rec.Problems, "the export's archive: "+err.Error())
		} else if ref, err := in.Store.InsertOnce(ctx, "artifacts/"+apiProofArchive, "application/gzip", data); err != nil {
			rec.Problems = append(rec.Problems, "storing the export's archive: "+err.Error())
		} else {
			rec.Archive = &ref
		}
		var matched *apiProofControlResult
		switch mode {
		case apiProofModeNormal:
			rec.Verdict = rec.Native.Verdict
		case apiProofModeSource:
			o := apiProofEvidence{exit: apiProofChildExit(in.Outputs, apiProofOriginalInstance, original.timedOut), dir: filepath.Join(original.runDir, apiProofExportDir)}
			o.output, o.outputErr = apiProofStdout(ctx, reader, in.Outputs, apiProofOriginalInstance)
			first := judgeAPIProofRun(o, readerCommit)
			rec.Original = &first
			matched = new(matchAPIProofSourceControl(control.plan, first, rec.Native))
		case apiProofModeInput:
			matched = new(apiProofInputControl(ctx, in.Store, control, rec.Native, &rec))
		}
		if matched != nil {
			matched.File, matched.SHA256, matched.BaseCommit = control.plan.File, control.sha256, readerCommit
			rec.Control, rec.Verdict = matched, matched.Verdict
		}
		if len(rec.Problems) > 0 {
			rec.Verdict = VerdictIncomplete
		}
		record, err := apiProofRecordMap(rec)
		if err != nil {
			return FinalizerResult{}, err
		}
		return FinalizerResult{Verdict: rec.Verdict, Record: record}, nil
	}}
}

// apiProofRecordMap is rec as the JSON object a finalizer's record holds.
func apiProofRecordMap(rec apiProofRecord) (map[string]any, error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(data, &out)
}

// apiProofStdout is the standard output of the child instance, read back from its stored parts.
func apiProofStdout(ctx context.Context, reader ObjectReader, outputs []ProcessOutput, instance string) ([]byte, error) {
	for _, o := range outputs {
		if o.InstanceID != instance {
			continue
		}
		for _, s := range o.Streams {
			if s.Stream == "stdout" {
				return ReconstructStream(ctx, reader, s)
			}
		}
	}
	return nil, fmt.Errorf("the record holds no standard output of %s", instance)
}

// apiProofChildExit is the exit of the child instance from its Wait, nil where it has none.
func apiProofChildExit(outputs []ProcessOutput, instance string, timedOut bool) *ChildExit {
	for _, o := range outputs {
		if o.InstanceID == instance && o.WaitResult != nil {
			w := o.WaitResult
			return &ChildExit{Code: w.ExitCode, Signal: w.Signal, TimedOut: timedOut, StartedAt: o.StartedAt, EndedAt: new(w.At)}
		}
	}
	return nil
}

// apiProofEvidence is one run of the native command as the finalizer reads it: its exit, go test
// -v's standard output (or why it could not be read) and its export's directory.
type apiProofEvidence struct {
	exit      *ChildExit
	output    []byte
	outputErr error
	dir       string
}

// apiProofFailure is one failed step of the native test, as its export names it.
type apiProofFailure struct {
	Case      string `json:"case"`
	Assertion string `json:"assertion"`
	Message   string `json:"message"`
}

// apiProofCaseResult is one case of the ledger: its verdict in go test's output (pass, fail, skip
// or absent), whether the export started and finished it, the export's verdict and skip, its
// steps and the failed ones.
type apiProofCaseResult struct {
	Case       string            `json:"case"`
	Test       string            `json:"test"`
	Go         string            `json:"go"`
	Started    bool              `json:"started"`
	Finished   bool              `json:"finished"`
	Verdict    string            `json:"verdict"`
	Skipped    bool              `json:"skipped"`
	StartedAt  string            `json:"started_at"`
	FinishedAt string            `json:"finished_at"`
	Assertions int               `json:"assertions"`
	Failed     []apiProofFailure `json:"failed"`
}

// executed is whether the case ran to its end in both go test's output and the export, unskipped.
func (c apiProofCaseResult) executed() bool {
	return c.Go != "absent" && c.Started && c.Finished && !c.Skipped && c.Go != "skip"
}

// apiProofExportResult is what the export says of itself.
type apiProofExportResult struct {
	SHA256   string   `json:"sha256"`
	Lines    int      `json:"lines"`
	Started  bool     `json:"started"`
	Finished bool     `json:"finished"`
	Complete bool     `json:"complete"`
	Failures []string `json:"failures"`
}

// apiProofRunResult is the ledger of one run of the native command: its exit, the root tests go
// ran and the root test's verdict, the export, each case, every failed step, the J9 completeness
// copies, every reason its evidence is incomplete, and its verdict as a normal run. evidence is
// whether its exit, output and export are complete, whatever its cases say.
type apiProofRunResult struct {
	Exit         *ChildExit           `json:"exit"`
	TestsRun     int                  `json:"tests_run"`
	Root         string               `json:"root"`
	Export       apiProofExportResult `json:"export"`
	Cases        []apiProofCaseResult `json:"cases"`
	Failures     []apiProofFailure    `json:"failures"`
	Completeness apiProofCompleteness `json:"completeness"`
	Problems     []string             `json:"problems"`
	Verdict      string               `json:"verdict"`

	evidence bool
	view     *apiProofExportView
}

func (r apiProofRunResult) caseOf(id string) (apiProofCaseResult, bool) {
	i := slices.IndexFunc(r.Cases, func(c apiProofCaseResult) bool { return c.Case == id })
	if i < 0 {
		return apiProofCaseResult{}, false
	}
	return r.Cases[i], true
}

var (
	goTestRunLine     = regexp.MustCompile(`^=== RUN\s+(\S+)`)
	goTestVerdictLine = regexp.MustCompile(`^\s*--- (PASS|FAIL|SKIP): (\S+) \(`)
)

// judgeAPIProofRun is the ledger of one run: go test -v's lines "=== RUN" and "--- PASS|FAIL|SKIP"
// against the export's case_started, case_finished and assertion records, and the J9 completeness
// copies of readerCommit's reader on its cuts. A run whose exit, output or export is missing, ran
// no test, lacks or skips a case, or whose output and export disagree is incomplete; one that
// exited other than 0 or failed a case or a completeness check fails.
func judgeAPIProofRun(e apiProofEvidence, readerCommit string) apiProofRunResult {
	r := apiProofRunResult{Exit: e.exit, Root: "absent", Cases: []apiProofCaseResult{}, Failures: []apiProofFailure{}, Problems: []string{}}
	problem := func(format string, args ...any) { r.Problems = append(r.Problems, fmt.Sprintf(format, args...)) }
	switch {
	case e.exit == nil:
		problem("the native command has no exit")
	case e.exit.TimedOut:
		problem("the native command ran past its bound")
	case e.exit.Signal != nil:
		problem("the signal %s ended the native command", *e.exit.Signal)
	case e.exit.Code == nil:
		problem("the native command has no exit code")
	}
	if e.outputErr != nil {
		problem("go test's output: %v", e.outputErr)
	}
	ran, verdicts, noTests := map[string]bool{}, map[string]string{}, false
	for line := range strings.Lines(string(e.output)) {
		line = strings.TrimRight(line, "\r\n")
		if m := goTestRunLine.FindStringSubmatch(line); m != nil {
			ran[m[1]] = true
		} else if m := goTestVerdictLine.FindStringSubmatch(line); m != nil {
			verdicts[m[2]] = strings.ToLower(m[1])
		} else if strings.HasPrefix(line, "testing: warning: no tests to run") {
			noTests = true
		}
	}
	goVerdict := func(name string) string { return cmp.Or(verdicts[name], "absent") }
	for name := range ran {
		if !strings.Contains(name, "/") {
			r.TestsRun++
		}
	}
	r.Root = goVerdict(apiProofTest)
	if r.TestsRun == 0 || noTests || !ran[apiProofTest] {
		problem("the native command ran no test %s: a successful exit with no tests is no proof", apiProofTest)
	} else if r.Root == "absent" {
		problem("go test's output gives %s no verdict", apiProofTest)
	}

	view, err := readAPIProofExport(e.dir)
	if err != nil {
		problem("the export: %v", err)
	} else {
		r.view = view
		r.Export.SHA256, r.Export.Lines = view.sha256, len(view.lines)
		for _, l := range view.lines {
			switch l.Record {
			case "export_started":
				r.Export.Started = true
			case "export_finished":
				r.Export.Finished = true
				r.Export.Complete = l.Complete != nil && *l.Complete
				r.Export.Failures = l.Failures
			}
		}
		if !r.Export.Started || !r.Export.Finished || !r.Export.Complete {
			problem("the export started %t, finished %t, complete %t (%q): an export failure fails the proof", r.Export.Started, r.Export.Finished, r.Export.Complete, r.Export.Failures)
		}
	}
	r.evidence = len(r.Problems) == 0

	for _, c := range apiProofCases {
		cr := apiProofCaseResult{Case: c.id, Test: apiProofTest + "/" + c.test, Failed: []apiProofFailure{}}
		cr.Go = goVerdict(cr.Test)
		if view != nil {
			for _, l := range view.lines {
				switch {
				case l.Case != c.id:
				case l.Record == "assertion":
					cr.Assertions++
					if l.failed() {
						f := apiProofFailure{Case: c.id, Assertion: l.ID, Message: l.Message}
						cr.Failed = append(cr.Failed, f)
						r.Failures = append(r.Failures, f)
					}
				case l.Nested || l.Test != cr.Test:
				case l.Record == "case_started":
					cr.Started, cr.StartedAt = true, l.StartedAt
				case l.Record == "case_finished":
					cr.Finished, cr.FinishedAt, cr.Verdict, cr.Skipped = true, l.FinishedAt, l.Verdict, l.Skipped
				}
			}
		}
		switch {
		case cr.Go == "absent" || !cr.Started || !cr.Finished:
			problem("case %s (%s) is absent: go test's verdict %s, the export started %t and finished %t", c.id, c.test, cr.Go, cr.Started, cr.Finished)
		case cr.Skipped || cr.Go == "skip":
			problem("case %s (%s) was skipped", c.id, c.test)
		case (cr.Go == "pass") != (cr.Verdict == "passed"):
			problem("case %s (%s): go test says %s and the export %s", c.id, c.test, cr.Go, cr.Verdict)
		}
		r.Cases = append(r.Cases, cr)
	}

	if view != nil {
		r.Completeness = apiProofJ9Completeness(view, readerCommit)
	} else {
		r.Completeness = apiProofCompleteness{ReaderCommit: readerCommit, Rows: []apiProofCompletenessRow{}, Verdict: VerdictIncomplete}
	}
	if r.Completeness.Verdict == VerdictIncomplete {
		problem("the J9 completeness copies are incomplete")
	}
	switch {
	case len(r.Problems) > 0:
		r.Verdict = VerdictIncomplete
	case *e.exit.Code != 0 || r.Root != "pass" || len(r.Failures) > 0 || r.Completeness.Verdict != VerdictPass ||
		slices.ContainsFunc(r.Cases, func(c apiProofCaseResult) bool { return c.Go != "pass" }):
		r.Verdict = VerdictFail
	default:
		r.Verdict = VerdictPass
	}
	return r
}

// apiProofControlResult is a control's match: its plan and committed file, whether the unmodified
// run passed, whether the target case ran and its named step or check failed, every actual native
// failure, and its verdict: pass when matched, incomplete where the evidence is missing, fail
// otherwise.
type apiProofControlResult struct {
	apiProofControlPlan
	SHA256         string            `json:"sha256"`
	BaseCommit     string            `json:"base_commit"`
	StepCase       string            `json:"step_case"`
	OriginalPassed bool              `json:"original_passed"`
	TargetExecuted bool              `json:"target_executed"`
	TargetFailed   bool              `json:"target_failed"`
	Matched        bool              `json:"matched"`
	ActualFailures []apiProofFailure `json:"actual_failures"`
	Detail         string            `json:"detail"`
	Verdict        string            `json:"verdict"`
}

// matchAPIProofSourceControl matches a source control's run against its unmodified run: it matches
// when the unmodified run passed, the case that holds the named step ran, that step failed there
// and the command exited other than 0. The step's case is the export's case of its assertion
// record, the owning case where none names it (J5's counts-off parity is a step of counts_off).
func matchAPIProofSourceControl(plan apiProofControlPlan, original, patched apiProofRunResult) apiProofControlResult {
	res := apiProofControlResult{apiProofControlPlan: plan, StepCase: plan.OwningCase, ActualFailures: slices.Clone(patched.Failures)}
	res.OriginalPassed = original.Verdict == VerdictPass
	stepFailed := false
	if patched.view != nil {
		for _, l := range patched.view.lines {
			if l.Record == "assertion" && l.ID == plan.Step {
				res.StepCase = l.Case
				stepFailed = stepFailed || l.failed()
			}
		}
	}
	c, ok := patched.caseOf(res.StepCase)
	res.TargetExecuted = ok && c.executed()
	res.TargetFailed = res.TargetExecuted && stepFailed && c.Go == "fail"
	exitFailed := patched.Exit != nil && patched.Exit.Code != nil && *patched.Exit.Code != 0
	res.Matched = res.OriginalPassed && res.TargetFailed && exitFailed
	switch {
	case original.Verdict == VerdictIncomplete:
		res.Verdict, res.Detail = VerdictIncomplete, "the unmodified run's evidence is incomplete: "+strings.Join(original.Problems, "; ")
	case !patched.evidence:
		res.Verdict, res.Detail = VerdictIncomplete, "the control's run evidence is incomplete: "+strings.Join(patched.Problems, "; ")
	case !res.TargetExecuted:
		res.Verdict, res.Detail = VerdictIncomplete, fmt.Sprintf("case %s, which holds the step %q, did not run to its end", res.StepCase, plan.Step)
	case res.Matched:
		res.Verdict, res.Detail = VerdictPass, fmt.Sprintf("the step %q failed in case %s while the unmodified run passed", plan.Step, res.StepCase)
	case !res.OriginalPassed:
		res.Verdict, res.Detail = VerdictFail, "the unmodified run did not pass"
	default:
		res.Verdict, res.Detail = VerdictFail, fmt.Sprintf("the step %q did not fail in case %s; the run's failed steps are %v", plan.Step, res.StepCase, patched.Failures)
	}
	return res
}

// apiProofCopyResult is a saved-input copy: the source export's SHA-256 and the selected source
// object's, the transformation, the copy's stored stream and changed object, and its completeness.
type apiProofCopyResult struct {
	SourceSHA256       string                 `json:"source_sha256"`
	SourceObjectSHA256 string                 `json:"source_object_sha256,omitempty"`
	Transformation     apiProofTransformation `json:"transformation"`
	Stream             ObjectRef              `json:"stream"`
	Object             *ObjectRef             `json:"object,omitempty"`
	Completeness       apiProofCompleteness   `json:"completeness"`
}

// apiProofInputControl makes the saved-input copy of the unmodified run's export, stores it, runs
// the completeness copies on it, and matches it: the unmodified run passed, J9 ran, and the
// named check fails on the copy. A copy that cannot be made or stored leaves the control
// incomplete.
func apiProofInputControl(ctx context.Context, store ObjectStore, control *apiProofControlInput, native apiProofRunResult, rec *apiProofRecord) apiProofControlResult {
	plan := control.plan
	res := apiProofControlResult{apiProofControlPlan: plan, StepCase: plan.OwningCase, ActualFailures: []apiProofFailure{}}
	res.OriginalPassed = native.Verdict == VerdictPass
	c, ok := native.caseOf(plan.OwningCase)
	res.TargetExecuted = ok && c.executed()
	incomplete := func(detail string) apiProofControlResult {
		res.Verdict, res.Detail = VerdictIncomplete, detail
		return res
	}
	if native.view == nil {
		return incomplete("the unmodified run has no export to copy")
	}
	view, cp, err := copyAPIProofExport(native.view, *control.input)
	if err != nil {
		return incomplete(fmt.Sprintf("the copy %s: %v", plan.ID, err))
	}
	if cp.Stream, err = store.InsertOnce(ctx, "artifacts/"+apiProofCopyDir+"/"+apiProofStream, "application/x-ndjson", view.stream()); err != nil {
		return incomplete("storing the copy: " + err.Error())
	}
	for name, data := range view.replaced {
		ref, err := store.InsertOnce(ctx, "artifacts/"+apiProofCopyDir+"/"+name, octetStream, data)
		if err != nil {
			return incomplete("storing the copy: " + err.Error())
		}
		cp.Object = &ref
	}
	cp.Completeness = apiProofJ9Completeness(view, native.Completeness.ReaderCommit)
	rec.Copy = &cp
	res.TargetFailed = slices.ContainsFunc(cp.Completeness.Rows, func(r apiProofCompletenessRow) bool { return r.Check == plan.Step && r.Verdict != VerdictPass })
	res.Matched = res.OriginalPassed && res.TargetExecuted && res.TargetFailed
	switch {
	case native.Verdict == VerdictIncomplete:
		return incomplete("the unmodified run's evidence is incomplete: " + strings.Join(native.Problems, "; "))
	case res.Matched:
		res.Verdict, res.Detail = VerdictPass, fmt.Sprintf("the check %s fails on the copy while the unmodified run passed", plan.Step)
	case !res.OriginalPassed:
		res.Verdict, res.Detail = VerdictFail, "the unmodified run did not pass"
	default:
		res.Verdict, res.Detail = VerdictFail, fmt.Sprintf("the check %s does not fail on the copy", plan.Step)
	}
	return res
}

// apiProofObjectRef is an export file as a record names it: its path under the export's
// directory, its size and its SHA-256.
type apiProofObjectRef struct {
	Object string `json:"object"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// apiProofLine is the fields of one export record (testdata/api-proof-v1.schema.json,
// $defs.export_line) that the ledger and the reader read. result is an assertion's word and a
// native_result's object, so it is kept raw.
type apiProofLine struct {
	Record              string                        `json:"record"`
	Case                string                        `json:"case"`
	Test                string                        `json:"test"`
	Nested              bool                          `json:"nested"`
	StartedAt           string                        `json:"started_at"`
	FinishedAt          string                        `json:"finished_at"`
	Verdict             string                        `json:"verdict"`
	Skipped             bool                          `json:"skipped"`
	ID                  string                        `json:"id"`
	Result              json.RawMessage               `json:"result"`
	Message             string                        `json:"message"`
	Label               string                        `json:"label"`
	Source              string                        `json:"source"`
	Response            *apiProofObjectRef            `json:"response"`
	Texts               map[string]*apiProofObjectRef `json:"texts"`
	RequestStartedAt    string                        `json:"request_started_at"`
	ResponseCompletedAt string                        `json:"response_completed_at"`
	Seconds             *float64                      `json:"seconds"`
	Complete            *bool                         `json:"complete"`
	Failures            []string                      `json:"failures"`
}

// failed is whether the record is an assertion whose result is other than passed.
func (l apiProofLine) failed() bool {
	var result string
	return l.Record == "assertion" && (json.Unmarshal(l.Result, &result) != nil || result != "passed")
}

// apiProofExportView is an export as written, or a copy of one: each line raw and read, its
// directory, and a copy's replaced objects by name.
type apiProofExportView struct {
	dir      string
	sha256   string
	raw      [][]byte
	lines    []apiProofLine
	replaced map[string][]byte
}

// readAPIProofExport reads the export under dir; a line that is no record refuses it.
func readAPIProofExport(dir string) (*apiProofExportView, error) {
	data, err := os.ReadFile(filepath.Join(dir, apiProofStream))
	if err != nil {
		return nil, err
	}
	v := &apiProofExportView{dir: dir, sha256: sha256Hex(data), replaced: map[string][]byte{}}
	for i, raw := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var l apiProofLine
		if err := json.Unmarshal(raw, &l); err != nil || l.Record == "" {
			return nil, fmt.Errorf("%s line %d is no record (%v)", apiProofStream, i+1, err)
		}
		v.raw, v.lines = append(v.raw, raw), append(v.lines, l)
	}
	return v, nil
}

// stream is the view's records as one stream, a line each.
func (v *apiProofExportView) stream() []byte {
	var b bytes.Buffer
	for _, raw := range v.raw {
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// object is the bytes of the file ref names, a copy's replacement first; bytes that differ from
// the size or SHA-256 the record names are refused.
func (v *apiProofExportView) object(ref *apiProofObjectRef) ([]byte, error) {
	if ref == nil || ref.Object == "" || !filepath.IsLocal(filepath.FromSlash(ref.Object)) {
		return nil, fmt.Errorf("the record names no object of the export (%+v)", ref)
	}
	data, ok := v.replaced[ref.Object]
	if !ok {
		var err error
		if data, err = os.ReadFile(filepath.Join(v.dir, filepath.FromSlash(ref.Object))); err != nil {
			return nil, err
		}
	}
	if int64(len(data)) != ref.Bytes || sha256Hex(data) != ref.SHA256 {
		return nil, fmt.Errorf("%s holds %d bytes of SHA-256 %s; its record names %d of %s", ref.Object, len(data), sha256Hex(data), ref.Bytes, ref.SHA256)
	}
	return data, nil
}

// copyAPIProofExport is a separate copy of v changed as in says: the one record its selection
// names removed, or the one sample of its series and labels removed from that record's response,
// whose record then names the changed bytes. A selection or sample that is not exactly one is
// refused: a copy that changes nothing is no control.
func copyAPIProofExport(v *apiProofExportView, in apiProofInput) (*apiProofExportView, apiProofCopyResult, error) {
	cp := apiProofCopyResult{SourceSHA256: v.sha256, Transformation: in.Transformation}
	var at []int
	for i, l := range v.lines {
		if l.Record == in.Select.Record && l.Case == in.Select.Case && l.Label == in.Select.Label {
			at = append(at, i)
		}
	}
	if len(at) != 1 {
		return nil, cp, fmt.Errorf("the selection %+v names %d records, not one", in.Select, len(at))
	}
	i := at[0]
	out := &apiProofExportView{dir: v.dir, raw: slices.Clone(v.raw), lines: slices.Clone(v.lines), replaced: maps.Clone(v.replaced)}
	switch in.Transformation.Op {
	case "remove_record":
		out.raw, out.lines = slices.Delete(out.raw, i, i+1), slices.Delete(out.lines, i, i+1)
	case "remove_sample":
		ref := v.lines[i].Response
		data, err := v.object(ref)
		if err != nil {
			return nil, cp, err
		}
		cp.SourceObjectSHA256 = ref.SHA256
		var kept []string
		removed := 0
		for line := range strings.Lines(string(data)) {
			text := strings.TrimSpace(line)
			if text != "" && text[0] != '#' {
				if s, err := parseExpositionSample(text); err == nil && s.name == in.Transformation.Series && maps.Equal(s.labels, in.Transformation.Labels) {
					removed++
					continue
				}
			}
			kept = append(kept, line)
		}
		if removed != 1 {
			return nil, cp, fmt.Errorf("%s holds %d samples of %s%v, not one", ref.Object, removed, in.Transformation.Series, in.Transformation.Labels)
		}
		changed := []byte(strings.Join(kept, ""))
		var record map[string]any
		if err := json.Unmarshal(v.raw[i], &record); err != nil {
			return nil, cp, err
		}
		response, _ := record["response"].(map[string]any)
		response["bytes"], response["sha256"] = len(changed), sha256Hex(changed)
		raw, err := json.Marshal(record)
		if err != nil {
			return nil, cp, err
		}
		line := out.lines[i]
		line.Response = &apiProofObjectRef{Object: ref.Object, Bytes: int64(len(changed)), SHA256: sha256Hex(changed)}
		out.raw[i], out.lines[i], out.replaced[ref.Object] = raw, line, changed
	default:
		return nil, cp, fmt.Errorf("transformation %q is not remove_record or remove_sample", in.Transformation.Op)
	}
	out.sha256 = sha256Hex(out.stream())
	return out, cp, nil
}

// apiProofCompletenessRow is one row of the J9 completeness copies: its check, the cut it reads
// (its index among J9's cuts, null for a row of two cuts), its verdict and why.
type apiProofCompletenessRow struct {
	Check    string `json:"check"`
	CutIndex *int   `json:"cut_index"`
	Verdict  string `json:"verdict"`
	Detail   string `json:"detail"`
}

// apiProofCompleteness is the J9 completeness copies of one export: the reader's commit, each row
// and the worst verdict.
type apiProofCompleteness struct {
	ReaderCommit string                    `json:"reader_commit"`
	Rows         []apiProofCompletenessRow `json:"rows"`
	Verdict      string                    `json:"verdict"`
}

// apiProofCut is one J9 cut as side B's reader reads it: its index and name, its record, why its
// object could not be read, and each value with why it is invalid ("" when valid).
type apiProofCut struct {
	index      int
	name       string
	line       apiProofLine
	read       string
	parts      [4]uint32
	partsBad   string
	start, at  float64
	timeBad    string
	families   map[string]*apiProofFamily
	balanceBad string
}

// apiProofFamily is one family's A, R and F summed over its samples, and its served B.
type apiProofFamily struct {
	a, r, f, b int64
	hasB       bool
}

// apiExactLimit is 2^53: a count at or above it has no exact float64, so it is invalid evidence.
const apiExactLimit = 1 << 53

// readValues reads one cut from a /metrics answer or registry text, duplicate-aware: each of the
// four lifetime parts exactly once, an integer from 0 to 2^32-1; the lifetime start, the cut time
// and cut_valid exactly once each; every count a whole number below 2^53 and their sums too; each
// family's balance served once, a whole number. A family absent from a counter reads 0, as the
// sparse counters serve a label set only from its first count; the balance of every family that
// has a count or a balance must equal A - R - F and be 0 or more, and cut_valid must be 1.
func (c *apiProofCut) readValues(data []byte) {
	exp, err := parseExposition(data)
	if err != nil {
		c.read = err.Error()
		return
	}
	var partSeen [4]int
	var parts, times, balance []string
	seen := map[string]int{}
	var valid float64
	c.families = map[string]*apiProofFamily{}
	family := func(name string) *apiProofFamily {
		if c.families[name] == nil {
			c.families[name] = &apiProofFamily{}
		}
		return c.families[name]
	}
	whole := func(v float64) bool { return !math.IsNaN(v) && v == math.Trunc(v) && math.Abs(v) < apiExactLimit }
	for _, s := range exp.samples {
		switch s.name {
		case apiLifetimeIDMetric:
			p, ok := s.labels["part"]
			i := slices.Index([]string{"0", "1", "2", "3"}, p)
			switch {
			case !ok || len(s.labels) != 1 || i < 0:
				parts = append(parts, fmt.Sprintf("a sample with labels %v is no part 0 to 3", s.labels))
			case !whole(s.value) || s.value < 0 || s.value > math.MaxUint32:
				parts = append(parts, fmt.Sprintf("part %s is %v, not an integer from 0 to 4294967295", p, s.value))
				partSeen[i]++
			default:
				partSeen[i]++
				c.parts[i] = uint32(s.value)
			}
		case apiLifetimeStartMetric, bus.JetStreamAPICutTimestampMetric, bus.JetStreamAPICutValidMetric:
			seen[s.name]++
			switch {
			case len(s.labels) != 0:
				times = append(times, fmt.Sprintf("%s has labels %v", s.name, s.labels))
			case math.IsNaN(s.value) || math.IsInf(s.value, 0):
				times = append(times, fmt.Sprintf("%s is %v", s.name, s.value))
			case s.name == apiLifetimeStartMetric:
				c.start = s.value
			case s.name == bus.JetStreamAPICutTimestampMetric:
				c.at = s.value
			default:
				valid = s.value
			}
		case bus.JetStreamAPIAttemptsMetric, bus.JetStreamAPIAnswersMetric, bus.JetStreamAPIRawRefusalsMetric:
			f := family(s.labels["family"])
			if !whole(s.value) || s.value < 0 {
				balance = append(balance, fmt.Sprintf("%s%v is %v, not a whole count below 2^53", s.name, s.labels, s.value))
				continue
			}
			sum := map[string]*int64{bus.JetStreamAPIAttemptsMetric: &f.a, bus.JetStreamAPIAnswersMetric: &f.r, bus.JetStreamAPIRawRefusalsMetric: &f.f}[s.name]
			if *sum += int64(s.value); *sum >= apiExactLimit {
				balance = append(balance, fmt.Sprintf("the sum of %s for family %s overflows 2^53", s.name, s.labels["family"]))
			}
		case bus.JetStreamAPIBalanceMetric:
			f := family(s.labels["family"])
			switch {
			case f.hasB:
				balance = append(balance, fmt.Sprintf("family %s's balance is served twice", s.labels["family"]))
			case !whole(s.value):
				balance = append(balance, fmt.Sprintf("family %s's balance is %v, not a whole number", s.labels["family"], s.value))
			default:
				f.b, f.hasB = int64(s.value), true
			}
		}
	}
	for i, n := range partSeen {
		if n != 1 {
			parts = append(parts, fmt.Sprintf("part %d is served %d times, not once", i, n))
		}
	}
	for _, name := range []string{apiLifetimeStartMetric, bus.JetStreamAPICutTimestampMetric, bus.JetStreamAPICutValidMetric} {
		if seen[name] != 1 {
			times = append(times, fmt.Sprintf("%s is served %d times, not once", name, seen[name]))
		}
	}
	if len(times) == 0 && c.start > c.at {
		times = append(times, fmt.Sprintf("the cut time %v is before the lifetime's start %v", c.at, c.start))
	}
	if seen[bus.JetStreamAPICutValidMetric] == 1 && valid != 1 {
		balance = append(balance, fmt.Sprintf("cut_valid is %v", valid))
	}
	if len(c.families) == 0 {
		balance = append(balance, "the cut serves no family's balance")
	}
	for _, name := range slices.Sorted(maps.Keys(c.families)) {
		f := c.families[name]
		switch {
		case !f.hasB:
			balance = append(balance, fmt.Sprintf("family %s has counts and no balance", name))
		case f.r+f.f > f.a || f.b != f.a-f.r-f.f || f.b < 0:
			balance = append(balance, fmt.Sprintf("family %s serves A %d, R %d, F %d and B %d: B is not A - R - F >= 0", name, f.a, f.r, f.f, f.b))
		}
	}
	c.partsBad, c.timeBad, c.balanceBad = strings.Join(parts, "; "), strings.Join(times, "; "), strings.Join(balance, "; ")
}

// apiProofJ9Completeness is side B's J9 consumer adapter on an export: the duplicate-aware cut
// reader on each J9 cut (the coherent cuts' registry texts and each /metrics answer), and its
// interval checks on the coherent cuts' initial and final texts and on the restart. Missing or
// invalid evidence is incomplete, never clamped or read as zero; a valid cut outside its
// independent host readings, or a restart that serves the old lifetime again, fails.
func apiProofJ9Completeness(v *apiProofExportView, readerCommit string) apiProofCompleteness {
	out := apiProofCompleteness{ReaderCommit: readerCommit, Rows: []apiProofCompletenessRow{}}
	row := func(check string, cut *apiProofCut, verdict, format string, args ...any) {
		r := apiProofCompletenessRow{Check: check, Verdict: verdict, Detail: fmt.Sprintf(format, args...)}
		if cut != nil {
			r.CutIndex = new(cut.index)
		}
		out.Rows = append(out.Rows, r)
	}
	var cuts []*apiProofCut
	coherent := map[string]*apiProofCut{}
	var oldCut, closing *apiProofCut
	hosts := map[string]float64{}
	add := func(name string, l apiProofLine, ref *apiProofObjectRef) *apiProofCut {
		c := &apiProofCut{index: len(cuts), name: name, line: l}
		if data, err := v.object(ref); err != nil {
			c.read = err.Error()
		} else {
			c.readValues(data)
		}
		cuts = append(cuts, c)
		return c
	}
	for _, l := range v.lines {
		if l.Case != "J9" {
			continue
		}
		switch {
		case l.Record == "host_time" && l.Seconds != nil:
			hosts[l.Label] = *l.Seconds
		case l.Record == "cut" && l.Source == "registry_text":
			coherent = map[string]*apiProofCut{}
			for _, name := range slices.Sorted(maps.Keys(l.Texts)) {
				coherent[name] = add("registry text "+name, l, l.Texts[name])
			}
		case l.Record == "cut" && l.Source == "metrics_response":
			c := add(l.Label, l, l.Response)
			switch l.Label {
			case apiProofOldCut:
				oldCut = c
			case apiProofClosingCut:
				closing = c
			}
		}
	}

	for _, c := range cuts {
		if c.read != "" {
			for _, check := range []string{apiCheckFourParts, apiCheckBalance, apiCheckTimeOrder} {
				row(check, c, VerdictIncomplete, "%s cannot be read: %s", c.name, c.read)
			}
			continue
		}
		for _, r := range []struct{ check, bad, good string }{
			{apiCheckFourParts, c.partsBad, "the four lifetime parts, once each"},
			{apiCheckBalance, c.balanceBad, "every family's B is A - R - F >= 0 and cut_valid is 1"},
			{apiCheckTimeOrder, c.timeBad, "the lifetime's start is at or before the cut time"},
		} {
			if r.bad != "" {
				row(r.check, c, VerdictIncomplete, "%s: %s", c.name, r.bad)
			} else {
				row(r.check, c, VerdictPass, "%s: %s", c.name, r.good)
			}
		}
		if c.line.Source != "metrics_response" || c.timeBad != "" {
			continue
		}
		from, okFrom := apiProofSeconds(c.line.RequestStartedAt)
		to, okTo := apiProofSeconds(c.line.ResponseCompletedAt)
		switch {
		case !okFrom || !okTo:
			row(apiCheckHostBracket, c, VerdictIncomplete, "%s has no request start or response end on the host clock", c.name)
		case c.at < from || c.at > to:
			row(apiCheckHostBracket, c, VerdictFail, "%s's cut time %v lies outside its request's [%v, %v] on the host clock", c.name, c.at, from, to)
		default:
			row(apiCheckHostBracket, c, VerdictPass, "%s's cut time lies inside its request on the host clock", c.name)
		}
	}

	valid := func(c *apiProofCut) bool { return c != nil && c.read == "" && c.partsBad == "" && c.timeBad == "" }
	initial, final := coherent["initial"], coherent["final"]
	switch {
	case initial == nil || final == nil || initial.read != "" || final.read != "":
		row(apiCheckBothEndpoints, nil, VerdictIncomplete, "the coherent cuts lack a readable initial or final text")
	default:
		row(apiCheckBothEndpoints, nil, VerdictPass, "the coherent cuts' initial and final texts")
	}
	if valid(initial) && valid(final) {
		var decrease []string
		for name, f := range initial.families {
			g := final.families[name]
			if g == nil {
				g = &apiProofFamily{}
			}
			if g.a < f.a || g.r < f.r || g.f < f.f {
				decrease = append(decrease, name)
			}
		}
		switch {
		case initial.parts != final.parts:
			row(apiCheckOneLifetime, nil, VerdictIncomplete, "the coherent cuts join lifetimes %v and %v", initial.parts, final.parts)
		case len(decrease) > 0:
			row(apiCheckOneLifetime, nil, VerdictIncomplete, "a counter of families %v decreases within one lifetime", slices.Sorted(slices.Values(decrease)))
		default:
			row(apiCheckOneLifetime, nil, VerdictPass, "the coherent cuts hold one lifetime and no count decreases")
		}
		if initial.at > final.at {
			row(apiCheckTimeOrder, nil, VerdictIncomplete, "the coherent cuts' final cut %v is before their initial cut %v", final.at, initial.at)
		} else {
			row(apiCheckTimeOrder, nil, VerdictPass, "the coherent cuts' initial cut is at or before their final cut")
		}
	} else {
		row(apiCheckOneLifetime, nil, VerdictIncomplete, "the coherent cuts' endpoints are not both valid")
	}

	switch {
	case oldCut == nil || closing == nil || oldCut.read != "" || closing.read != "":
		row(apiCheckBothEndpoints, nil, VerdictIncomplete, "the restart lacks a readable %q or %q", apiProofOldCut, apiProofClosingCut)
	default:
		row(apiCheckBothEndpoints, closing, VerdictPass, "the restart's old cut, and its new lifetime's zero start and closing cut")
	}
	switch {
	case !valid(oldCut) || !valid(closing):
		row(apiCheckOneLifetime, nil, VerdictIncomplete, "the restart's two lifetimes are not both read")
	case oldCut.parts == closing.parts:
		row(apiCheckOneLifetime, closing, VerdictFail, "the restarted process serves the old lifetime %v again", oldCut.parts)
	default:
		row(apiCheckOneLifetime, closing, VerdictPass, "the restarted process serves a new lifetime, and its interval opens at that lifetime's own start")
	}
	before, okBefore := hosts[apiProofHostBefore]
	after, okAfter := hosts[apiProofHostAfter]
	switch {
	case closing == nil || closing.read != "" || closing.timeBad != "" || !okBefore || !okAfter:
		row(apiCheckHostBracket, nil, VerdictIncomplete, "the restart lacks its closing cut's times or the host readings %q and %q", apiProofHostBefore, apiProofHostAfter)
	case before > closing.start || closing.start > closing.at || closing.at > after:
		row(apiCheckHostBracket, closing, VerdictFail, "host_before %v <= start %v <= cut %v <= host_after %v does not hold", before, closing.start, closing.at, after)
	default:
		row(apiCheckHostBracket, closing, VerdictPass, "host_before <= start <= cut <= host_after")
	}

	rank := map[string]int{VerdictPass: 0, VerdictIncomplete: 1, VerdictFail: 2}
	out.Verdict = VerdictPass
	for _, r := range out.Rows {
		if rank[r.Verdict] > rank[out.Verdict] {
			out.Verdict = r.Verdict
		}
	}
	return out
}

// apiProofSeconds is an export time in Unix seconds.
func apiProofSeconds(s string) (float64, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0, false
	}
	return float64(t.Unix()) + float64(t.Nanosecond())/1e9, true
}
