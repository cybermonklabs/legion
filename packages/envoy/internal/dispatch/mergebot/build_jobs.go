package mergebot

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The limits of a build-service run (spec, "Testing a group on the build service", "The limits").
// Each is a setting of the deployment; these are the spec's values.
const (
	DefaultBuildParts      = 4
	MaxBuildParts          = 12
	DefaultBuildAdmitLimit = 60 * time.Minute
	DefaultBuildEndGrace   = 15 * time.Minute
	DefaultBuildDeadline   = 10800 * time.Second
	DefaultBuildInterval   = 30 * time.Second
	// BuildServiceWork is the work that a run with no result counts as cancelled, so the existing
	// lost-runner path runs the same commit again and ends the staging at its third such end.
	BuildServiceWork = "build-service"
	// buildTestContainer is the command's container in the route's Job.
	buildTestContainer = "test"
)

// WriterPin is a released merge-bot-check archive for one architecture, by its SHA-256.
type WriterPin struct {
	URL, SHA256 string
}

// BuildSettings names everything of the build service that the tester uses. Legion names none of
// it; the deployment gives each value (plan task t-build-deploy).
type BuildSettings struct {
	// Namespace is the Jobs' namespace on the manager and on the worker.
	Namespace string
	// Worker is the one worker cluster whose pods Dispatch can read; a Job placed elsewhere is lost.
	Worker string
	// TokenLabel is the label key that carries each Job's run token.
	TokenLabel string
	// Bucket and Prefix locate a Job's objects: gs://Bucket/Prefix<job name>/.
	Bucket, Prefix string
	// NativeJob and ArmJob are the route's rendered Jobs: the native one-shot mode and the Arm mode.
	NativeJob, ArmJob json.RawMessage
	Parts             int
	AdmitLimit        time.Duration
	EndGrace          time.Duration
	Deadline          time.Duration
	Interval          time.Duration
	// BazelOptions are the options of each Job's bazel calls, after --config=ci.
	BazelOptions []string
	// CacheKeyRef names the shared cache's key for the Jobs.
	CacheKeyRef string
	WriterPin   map[string]WriterPin
}

// WithDefaults fills each unset limit with the spec's value.
func (s BuildSettings) WithDefaults() BuildSettings {
	if s.Parts == 0 {
		s.Parts = DefaultBuildParts
	}
	if s.AdmitLimit == 0 {
		s.AdmitLimit = DefaultBuildAdmitLimit
	}
	if s.EndGrace == 0 {
		s.EndGrace = DefaultBuildEndGrace
	}
	if s.Deadline == 0 {
		s.Deadline = DefaultBuildDeadline
	}
	if s.Interval == 0 {
		s.Interval = DefaultBuildInterval
	}
	return s
}

// Validate refuses settings that leave a name of the build service unset.
func (s BuildSettings) Validate() error {
	var missing []string
	for name, v := range map[string]string{"namespace": s.Namespace, "worker": s.Worker, "token label": s.TokenLabel, "bucket": s.Bucket, "prefix": s.Prefix} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(s.NativeJob) == 0 {
		missing = append(missing, "native Job")
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		return fmt.Errorf("build-service tester: no %s", strings.Join(missing, ", "))
	}
	if s.Parts < 1 || s.Parts > MaxBuildParts {
		return fmt.Errorf("build-service tester: %d parts, want 1 to %d", s.Parts, MaxBuildParts)
	}
	if !strings.HasSuffix(s.Prefix, "/") {
		return fmt.Errorf("build-service tester: prefix %q does not end in /", s.Prefix)
	}
	return nil
}

func (s BuildSettings) object(job, name string) string { return s.Prefix + job + "/" + name }

//go:embed build_command/common.sh
var buildCommonScript string

//go:embed build_command/plan.sh
var buildPlanScript string

//go:embed build_command/part.sh
var buildPartScript string

// buildJobRequest is what one Job of a run needs.
type buildJobRequest struct {
	Name, Token, Role, Arch string
	Part, Parts             int
	Commit, Base            string
	// PlanJob names the plan Job, whose objects a part reads.
	PlanJob string
}

func randomLower(n int) (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b), nil
}

func newBuildToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// buildJobStem names a run's Jobs: mbb-<staging>-<push>-<random>; the plan adds -plan, a part -p<i>.
func buildJobStem(s Staging, push int) (string, error) {
	r, err := randomLower(6)
	if err != nil {
		return "", err
	}
	id := strings.ReplaceAll(s.ID.String(), "-", "")
	return fmt.Sprintf("mbb-%s-%d-%s", id[:8], push, r), nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// command is the Job's command text: its inputs as shell variables, then the script.
func (s BuildSettings) command(req buildJobRequest) string {
	vars := [][2]string{
		{"MB_ROLE", req.Role}, {"MB_JOB", req.Name}, {"MB_COMMIT", req.Commit}, {"MB_BASE", req.Base},
		{"MB_PART", fmt.Sprint(req.Part)}, {"MB_PARTS", fmt.Sprint(req.Parts)}, {"MB_ARCH", req.Arch},
		{"MB_PLAN_JOB", req.PlanJob}, {"MB_BUCKET", s.Bucket}, {"MB_PREFIX", s.Prefix},
		{"MB_BAZEL_OPTIONS", strings.Join(s.BazelOptions, " ")}, {"MB_CACHE_KEY_REF", s.CacheKeyRef},
	}
	if pin, ok := s.WriterPin[req.Arch]; ok {
		vars = append(vars, [2]string{"MB_WRITER_URL", pin.URL}, [2]string{"MB_WRITER_SHA256", pin.SHA256})
	}
	var b strings.Builder
	for _, v := range vars {
		fmt.Fprintf(&b, "%s=%s\n", v[0], shellQuote(v[1]))
	}
	b.WriteString(buildCommonScript)
	if req.Role == BuildRolePlan {
		b.WriteString(buildPlanScript)
	} else {
		b.WriteString(buildPartScript)
	}
	return b.String()
}

// renderJob fills the deployment's rendered Job with one Job of the run: its name, its run token
// as a label, its deadline, and the commit, run name and command of its test container. Kubernetes
// expands $(NAME) and reduces $$ to $ in a container's env values, so each $ is doubled, as the
// route does.
func (s BuildSettings) renderJob(req buildJobRequest) (json.RawMessage, error) {
	template := s.NativeJob
	if req.Arch == "arm64" {
		template = s.ArmJob
	}
	if len(template) == 0 {
		return nil, fmt.Errorf("build-service tester: no Job template for %s", req.Arch)
	}
	var job map[string]any
	if err := json.Unmarshal(template, &job); err != nil {
		return nil, fmt.Errorf("build-service tester: the Job template: %w", err)
	}
	meta, _ := job["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		job["metadata"] = meta
	}
	delete(meta, "generateName")
	delete(meta, "uid")
	delete(meta, "resourceVersion")
	meta["name"] = req.Name
	meta["namespace"] = s.Namespace
	labels, _ := meta["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
	}
	for k := range labels {
		if k == "legion-remote-test/run" {
			labels[k] = req.Name
		}
	}
	labels[s.TokenLabel] = req.Token
	meta["labels"] = labels
	spec, _ := job["spec"].(map[string]any)
	if spec == nil {
		return nil, errors.New("build-service tester: the Job template has no spec")
	}
	spec["activeDeadlineSeconds"] = int64(s.Deadline / time.Second)
	podTemplate, _ := spec["template"].(map[string]any)
	podSpec, _ := podTemplate["spec"].(map[string]any)
	containers, _ := podSpec["containers"].([]any)
	found := false
	for _, c := range containers {
		container, _ := c.(map[string]any)
		if container["name"] != buildTestContainer {
			continue
		}
		found = true
		set := map[string]string{"RT_REF": req.Commit, "RT_RUN": req.Name, "RT_CMD": s.command(req)}
		env, _ := container["env"].([]any)
		for _, e := range env {
			entry, _ := e.(map[string]any)
			name, _ := entry["name"].(string)
			if v, ok := set[name]; ok {
				entry["value"] = strings.ReplaceAll(v, "$", "$$")
				delete(set, name)
			}
		}
		for _, name := range []string{"RT_REF", "RT_RUN", "RT_CMD"} {
			if v, ok := set[name]; ok {
				env = append(env, map[string]any{"name": name, "value": strings.ReplaceAll(v, "$", "$$")})
			}
		}
		container["env"] = env
	}
	if !found {
		return nil, fmt.Errorf("build-service tester: the Job template has no container %q", buildTestContainer)
	}
	return json.Marshal(job)
}
