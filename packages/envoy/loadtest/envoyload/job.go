package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"
)

// jobTemplate is the production Job of a harness run.
//
//go:embed job.yaml.tmpl
var jobTemplate string

// DefaultLoadBuildAllowance is the time a load run's deadline keeps, before its phases, for its
// builds, its cluster and its programs' start.
const DefaultLoadBuildAllowance = 30 * time.Minute

// The commits a build may name that the render resolves before submission (README "Builds"):
// `head` is the render's -harness-commit, and `baseline` is ResolveBaselineCommit's commit.
const (
	headCommit = "head"
	// servedSeriesPath is the file the delivery change adds: a commit that holds it holds that
	// change.
	servedSeriesPath = "packages/envoy/cmd/listener/testdata/served-series.txt"
	// baselineMainRef is the branch whose first-parent history takes the delivery change's merge.
	baselineMainRef = "origin/main"
)

// jobServers are the NATS servers of a run, one container of the driver's pod each.
var jobServers = []string{"nats-0", "nats-1", "nats-2"}

// DefaultNATSMemory is each NATS container's memory request and limit where the run file sets
// none: production's, whose clustered hub runs each server at a 10 GiB limit.
const DefaultNATSMemory = "10Gi"

// jobNATSCPU is each NATS container's CPU request and limit on the listener.
const jobNATSCPU = "2"

// The CPU and memory, requests equal to limits, of each NATS server's container and each fan-out
// replica's container of a native run: the limits the deciding fan-out benchmark records as its
// inputs for a NATS server and for a replica. The run measures each layout against 60% of a
// replica's, and a layout above that mark is the run's result, never a reason to raise them. The
// inputs name no ephemeral storage and no GOMEMLIMIT for a replica, so its container sets neither.
const (
	nativeNATSCPU    = "5"
	nativeNATSMemory = "32Gi"
	jobReplicaCPU    = "2"
	jobReplicaMemory = "8Gi"
)

// The CPU and memory, requests equal to limits, of a native run's route-proxies container, which
// runs every server's route delay proxies: provisional until a run's measured CPU of the container
// (ProxyContainer) sizes it.
const (
	routeProxiesCPU    = "2"
	routeProxiesMemory = "1Gi"
)

// natsMemoryPattern is a NATS container's memory as a run file writes it: a whole number of Mi or
// Gi.
var natsMemoryPattern = regexp.MustCompile(`^([1-9][0-9]{0,6})(Mi|Gi)$`)

// natsMemoryBytes is memory, as natsMemoryPattern writes it, in bytes.
func natsMemoryBytes(memory string) (int64, error) {
	m := natsMemoryPattern.FindStringSubmatch(memory)
	if m == nil {
		return 0, fmt.Errorf("nats.memory %q is not a whole number of Mi or Gi", memory)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if m[2] == "Gi" {
		return n << 30, err
	}
	return n << 20, err
}

// natsGoMemLimit is a NATS server's GOMEMLIMIT in a container of memory bytes, by the clustered
// hub's rule: ⌊80% of memory⌋ in whole MiB (clusteredHubGoMemLimit and
// clusteredHubGoMemLimitFraction in infra/gcp/clusteredhub.go; infra/README.md, "Sizing"). infra
// is a Go module of its own that this one does not require, so the rule is stated here, and
// TestTheNATSGoMemLimitIsTheClusteredHubsRule holds it to the values the hub's tests pin.
func natsGoMemLimit(memory int64) string {
	return strconv.FormatInt(memory*4/5>>20, 10) + "MiB"
}

const jobUsage = `usage: loadgen envoy-job render -run <run file> -results-folder <folder> -bucket <bucket>
  -label-domain <label domain> -harness-commit <commit> -session <session> -title <title>
  -owner <owner> -project <project> -image <image>@sha256:<digest>
  (-repo <git url> | -bundle-object <object> -bundle-generation <n> -bundle-sha256 <sha256>)
  [-profiles <measured profiles file> -benchmark-commit <commit> -worker <cluster>
   [-nats-image <image>@sha256:<digest> -nats-version <version>] [-gate-only | -snapshot-build <phase>]]
  [-observers <a,b>] [-run-id <id>] -out <file>
       loadgen envoy-job launch -manifest <rendered Job> [-bound 30m]`

var (
	runIDPattern       = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,38}[a-z0-9])?$`)
	labelValuePattern  = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	bucketPattern      = regexp.MustCompile(`^[a-z0-9][-a-z0-9_.]{1,61}[a-z0-9]$`)
	labelDomainPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)+$`)
	folderPattern      = regexp.MustCompile(`^[A-Za-z0-9][-A-Za-z0-9_.]{0,127}$`)
	generationPattern  = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	runIDCutPattern    = regexp.MustCompile(`[^a-z0-9]+`)
	// templateHostPattern finds a host name written in the committed template.
	templateHostPattern = regexp.MustCompile(`\b[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.(com|net|org|io|dev|app|cloud|internal|goog)\b`)
	// publicTemplateHosts are the hosts and key domains of Google Cloud, Kubernetes and Kueue that
	// the template may name.
	publicTemplateHosts = []string{"cloud.google.com", "storage.googleapis.com", "batch.kubernetes.io", "kubernetes.io", "kueue.x-k8s.io"}
)

// JobRenderOptions are the render's inputs. Every private value is one of them, never a default.
// The harness source is HarnessRepo, or the git bundle BundleObject at BundleGeneration with
// BundleSHA256 that `loadgen envoy-stage bundle` staged. Observers, where not nil, overrides the
// run file's list. BaselineResolver resolves a build's `commit: baseline` for its program;
// RunJobCommand sets it to ResolveBaselineCommit, and a run file that names baseline is refused
// where it is nil. A native run's external inputs are Profiles, the measured profiles file
// (ProfilesFile its name), BenchmarkCommit, the commit whose cmd/fanoutproto it builds, NATSImage
// and NATSVersion, the NATS image and the version it runs (benchmarkNATSImage and
// benchmarkNATSVersion where empty; stageNativeInputs), Worker, the cluster its Job is pinned to,
// RouteRTT, production's route round trip, which RunJobCommand reads from production and the run
// adds on each route of its cluster, and GateOnly, which stops the run after the gate. SnapshotBuild
// renders the native run as the build of that phase's snapshot, and SnapshotIndex reads the index
// of a snapshot by its id, nil where none is written, from which the render stages each warm
// phase's snapshot (README "Warm starts"); RunJobCommand reads it from the run's bucket.
type JobRenderOptions struct {
	RunID            string
	RunFile          string
	RunFileData      []byte
	ResultsFolder    string
	Bucket           string
	LabelDomain      string
	HarnessCommit    string
	HarnessRepo      string
	BundleObject     string
	BundleGeneration string
	BundleSHA256     string
	Session          string
	Title            string
	Owner            string
	Project          string
	Image            string
	Observers        []string
	BaselineResolver func(program string) (string, error)
	ProfilesFile     string
	Profiles         []byte
	BenchmarkCommit  string
	NATSImage        string
	NATSVersion      string
	Worker           string
	RouteRTT         *ProductionRouteRTT
	GateOnly         bool
	SnapshotBuild    string
	SnapshotIndex    func(ctx context.Context, key string) (*SnapshotIndex, error)
}

// planJob reads and checks the run file as the driver will apply it, with the render's
// -harness-commit and -observers: every rule of README "The run file", and the executor, the
// observers and the duration the Job's deadlines hold.
func planJob(data []byte, harnessCommit string, override []string) (*EffectiveRun, error) {
	rf, err := ParseRunFile(data)
	if err != nil {
		return nil, err
	}
	rf.Harness.Commit = harnessCommit
	return ValidateRunFile(rf, override)
}

// resolveBuildCommits is the run file as the render stages it: each build's `commit: head` made
// the harness commit, and each `commit: baseline` made the commit baseline resolves for its
// program, marked `baseline: true`, so the worker builds no commit it would have to resolve. A
// file that names neither, or that does not parse (planJob names why), is staged as it is.
func resolveBuildCommits(data []byte, harnessCommit string, baseline func(program string) (string, error)) ([]byte, error) {
	rf, err := ParseRunFile(data)
	if err != nil || !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return b.Commit == headCommit || b.Commit == BaselineCommit }) {
		return data, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	var builds *yaml.Node
	if len(doc.Content) == 1 {
		builds = mappingValue(doc.Content[0], "builds")
	}
	if builds == nil || builds.Kind != yaml.SequenceNode || len(builds.Content) != len(rf.Builds) {
		return nil, errors.New("run file: builds is not one list of builds")
	}
	for i, b := range rf.Builds {
		entry := builds.Content[i]
		commit := mappingValue(entry, "commit")
		switch b.Commit {
		case headCommit:
			commit.SetString(harnessCommit)
		case BaselineCommit:
			if baseline == nil {
				return nil, fmt.Errorf("builds[%d] (%s): commit baseline is resolved by the render, which has no resolver", i, b.Program)
			}
			resolved, err := baseline(b.Program)
			if err != nil {
				return nil, fmt.Errorf("builds[%d] (%s): commit baseline: %w", i, b.Program, err)
			}
			if !commitPattern.MatchString(resolved) {
				return nil, fmt.Errorf("builds[%d] (%s): commit baseline resolved to %q, not a full commit", i, b.Program, resolved)
			}
			commit.SetString(resolved)
			marked := mappingValue(entry, "baseline")
			if marked == nil {
				marked = &yaml.Node{}
				entry.Content = append(entry.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "baseline"}, marked)
			}
			*marked = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"}
		}
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	return out.Bytes(), nil
}

// mappingValue is the value of key in the mapping m, nil where m is no mapping or lacks key.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// ResolveBaselineCommit is the commit that a build's `commit: baseline` names (README "Builds"),
// in the git checkout repoDir ("" for the working directory): the merge-base of mainRef and
// headRef while that commit lacks servedSeriesPath, which the delivery change adds; else the first
// parent of the oldest first-parent commit of mainRef that holds that file, the delivery change's
// merge. It refuses a program whose directory packages/envoy/cmd/<program> that commit lacks.
func ResolveBaselineCommit(ctx context.Context, repoDir, mainRef, headRef, program string) (string, error) {
	if program == "" || program == "." || program == ".." || strings.ContainsAny(program, `/\`) {
		return "", fmt.Errorf("baseline: program %q is not a directory name under cmd/", program)
	}
	base, err := gitOutput(ctx, repoDir, "merge-base", mainRef, headRef)
	if err != nil {
		return "", fmt.Errorf("baseline: %w", err)
	}
	held, err := treeHolds(ctx, repoDir, base, servedSeriesPath)
	if err != nil {
		return "", fmt.Errorf("baseline: %w", err)
	}
	if held {
		changes, err := gitOutput(ctx, repoDir, "log", "--first-parent", "--reverse", "--format=%H", mainRef, "--", ":(top)"+servedSeriesPath)
		if err != nil {
			return "", fmt.Errorf("baseline: %w", err)
		}
		merge, _, _ := strings.Cut(changes, "\n")
		if merge == "" {
			return "", fmt.Errorf("baseline: the merge-base %s of %s and %s holds %s, and no first-parent commit of %s does", base, mainRef, headRef, servedSeriesPath, mainRef)
		}
		if base, err = gitOutput(ctx, repoDir, "rev-parse", "--verify", merge+"^1"); err != nil {
			return "", fmt.Errorf("baseline: the first parent of %s, the delivery change's merge on %s: %w", merge, mainRef, err)
		}
	}
	dir := "packages/envoy/cmd/" + program
	present, err := treeHolds(ctx, repoDir, base, dir)
	if err != nil {
		return "", fmt.Errorf("baseline: %w", err)
	}
	if !present {
		return "", fmt.Errorf("baseline: program %s is absent at the baseline commit %s, which has no %s", program, base, dir)
	}
	return base, nil
}

// treeHolds is whether commit's tree holds path, a path from the repository's root.
func treeHolds(ctx context.Context, repoDir, commit, path string) (bool, error) {
	out, err := gitOutput(ctx, repoDir, "ls-tree", "--full-tree", "--name-only", commit, path)
	return out != "", err
}

// gitOutput is git's standard output for args in dir, trimmed; a failure names git's own error.
func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(string(out)), nil
}

// jobDeadlines are the pod's and the Job's activeDeadlineSeconds of a run of duration d: the pod's
// holds the run and DeadlineReserve, the Job's two attempts.
func jobDeadlines(d time.Duration) (pod, job int64) {
	pod = int64(math.Ceil((d + DeadlineReserve).Seconds()))
	return pod, 2 * pod
}

func (o JobRenderOptions) validate() error {
	var errs []error
	required := []struct{ flag, value string }{
		{"-bucket", o.Bucket}, {"-label-domain", o.LabelDomain}, {"-results-folder", o.ResultsFolder},
		{"-harness-commit", o.HarnessCommit}, {"-session", o.Session}, {"-title", o.Title},
		{"-owner", o.Owner}, {"-project", o.Project}, {"-image", o.Image}, {"-run-id", o.RunID},
	}
	for _, r := range required {
		if r.value == "" {
			errs = append(errs, fmt.Errorf("%s is required and has no default", r.flag))
		}
	}
	check := func(ok bool, format string, args ...any) {
		if !ok {
			errs = append(errs, fmt.Errorf(format, args...))
		}
	}
	check(o.Bucket == "" || bucketPattern.MatchString(o.Bucket), "-bucket %q is not a bucket name", o.Bucket)
	check(o.LabelDomain == "" || labelDomainPattern.MatchString(o.LabelDomain), "-label-domain %q is not a domain", o.LabelDomain)
	check(o.ResultsFolder == "" || folderPattern.MatchString(o.ResultsFolder), "-results-folder %q is not one plain folder name", o.ResultsFolder)
	check(o.HarnessCommit == "" || commitPattern.MatchString(o.HarnessCommit), "-harness-commit %q is not a full commit", o.HarnessCommit)
	check(o.RunID == "" || runIDPattern.MatchString(o.RunID), "-run-id %q must be lower-case letters, digits and '-', at most 40", o.RunID)
	check(o.Image == "" || digestPattern.MatchString(o.Image), "-image %q is not pinned by its index digest (<image>@sha256:<digest>)", o.Image)
	for _, l := range []struct{ flag, value string }{{"-session", o.Session}, {"-owner", o.Owner}, {"-project", o.Project}} {
		check(l.value == "" || labelValuePattern.MatchString(l.value), "%s %q is not a label value", l.flag, l.value)
	}
	check(len(o.Title) <= 200 && !strings.ContainsFunc(o.Title, func(r rune) bool { return r < ' ' || r == 0x7f }), "-title must be one line of at most 200 characters")
	check(len(o.RunFileData) > 0 && o.RunFile != "", "-run names no run file with content")
	bundle := o.BundleObject != "" || o.BundleGeneration != "" || o.BundleSHA256 != ""
	switch {
	case bundle && o.HarnessRepo != "":
		errs = append(errs, errors.New("-repo and -bundle-* are exclusive"))
	case bundle:
		check(strings.HasPrefix(o.BundleObject, "in/"+o.ResultsFolder+"/envoy-harness/") && objectNamePattern.MatchString(o.BundleObject) && !strings.Contains(o.BundleObject, ".."),
			"-bundle-object %q is not a plain object under in/<results folder>/envoy-harness/", o.BundleObject)
		check(generationPattern.MatchString(o.BundleGeneration), "-bundle-generation %q is not a generation number", o.BundleGeneration)
		check(sha256Pattern.MatchString(o.BundleSHA256), "-bundle-sha256 %q is not 64 lower-case hex digits", o.BundleSHA256)
	case o.HarnessRepo == "":
		errs = append(errs, errors.New("-repo or -bundle-object, -bundle-generation and -bundle-sha256 is required: the harness's source"))
	default:
		check(!strings.ContainsAny(o.HarnessRepo, " \t\n\"'\\"), "-repo %q is not one URL", o.HarnessRepo)
	}
	errs = append(errs, o.nativeInputProblems()...)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("envoy-job render: %w", err)
	}
	return nil
}

// objectNamePattern is a plain object name.
var objectNamePattern = regexp.MustCompile(`^[-A-Za-z0-9_./]+$`)

// jobTemplateData fills job.yaml.tmpl.
type jobTemplateData struct {
	RunID               string
	LabelDomain         string
	Owner               string
	Project             string
	Session             string
	Title               string
	Image               string
	Bucket              string
	ResultsFolder       string
	HarnessCommit       string
	HarnessControls     string
	HarnessRepo         string
	BundleObject        string
	BundleGeneration    string
	BundleSHA256        string
	RunFile             string
	RunFileSHA256       string
	RunFileBase64       string
	Executor            string
	Observers           string
	PodDeadlineSeconds  int64
	JobDeadlineSeconds  int64
	ReadyWaitSeconds    int64
	ReserveSeconds      int64
	FinalizationSeconds int64
	// Servers are the NATS containers of the driver's pod.
	Servers        []string
	NATSCPU        string
	NATSMemory     string
	NATSGoMemLimit string
	// WorkSizeLimit is the size limit of the pod's work volume and NATSEphemeral each NATS
	// container's ephemeral storage: on a native run nativeStorage's, which hold its stores.
	WorkSizeLimit string
	NATSEphemeral string
	// NATSSizePurpose is where each NATS container's size annotation says its size comes from.
	NATSSizePurpose string
	// NATSBin is the nats-server each node runs: a native run's, which the driver fetches from the
	// NATS image, or "" for the worker image's own.
	NATSBin string
	// Replicas are a native run's fan-out replicas, one container each, none on the listener.
	Replicas      []string
	ReplicaCPU    string
	ReplicaMemory string
	// Native says the run is native: its Job is pinned to Worker by its pod template's annotation
	// and held by Kueue to PodsReadyTimeoutSeconds. Deciding says it is a run of the deciding
	// benchmark, whose pod shares its node with no other pod of its namespace. RouteProxies is its
	// route-proxies container, "" on the listener, at RouteProxiesCPU and RouteProxiesMemory, whose
	// supervisor runs the route delay proxies of each of RouteProxyFiles, every server's, so that
	// none runs in a NATS container.
	Native                  bool
	Deciding                bool
	Worker                  string
	PodsReadyTimeoutSeconds int64
	RouteProxies            string
	RouteProxiesCPU         string
	RouteProxiesMemory      string
	RouteProxyFiles         []string
}

// RenderJobManifest fills the one Job of a run. It refuses an unset or malformed input, a run file
// that breaks a rule the Job depends on, and a committed template that names a private value. The
// Job stages the run file with each build's head and baseline commit resolved.
func RenderJobManifest(opts JobRenderOptions) (string, error) {
	if err := checkTemplateLiterals(jobTemplate); err != nil {
		return "", err
	}
	if runFileDriver(opts.RunFileData) == DriverNative {
		opts.NATSImage, opts.NATSVersion = cmp.Or(opts.NATSImage, benchmarkNATSImage), cmp.Or(opts.NATSVersion, benchmarkNATSVersion)
	}
	if err := opts.validate(); err != nil {
		return "", err
	}
	staged, err := stageNativeInputs(opts.RunFileData, opts)
	if err != nil {
		return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
	}
	staged, err = resolveBuildCommits(staged, opts.HarnessCommit, opts.BaselineResolver)
	if err != nil {
		return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
	}
	plan, err := planJob(staged, opts.HarnessCommit, opts.Observers)
	if err != nil {
		return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
	}
	if plan.Native != nil && !plan.Native.GateOnly {
		if staged, err = stageSnapshots(staged, plan, opts); err != nil {
			return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
		}
		if plan, err = planJob(staged, opts.HarnessCommit, opts.Observers); err != nil {
			return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
		}
	}
	pod, job := jobDeadlines(plan.Duration)
	override := ""
	if opts.Observers != nil {
		override = strings.Join(plan.Observers, ",")
	}
	controls, err := json.Marshal(plan.Run.Harness.Controls)
	if err != nil {
		return "", err
	}
	tmpl, err := template.New("job.yaml.tmpl").Option("missingkey=error").Funcs(template.FuncMap{"q": yamlQuote}).Parse(jobTemplate)
	if err != nil {
		return "", err
	}
	data := jobTemplateData{
		RunID:               opts.RunID,
		LabelDomain:         opts.LabelDomain,
		Owner:               opts.Owner,
		Project:             opts.Project,
		Session:             opts.Session,
		Title:               opts.Title,
		Image:               opts.Image,
		Bucket:              opts.Bucket,
		ResultsFolder:       opts.ResultsFolder,
		HarnessCommit:       opts.HarnessCommit,
		HarnessControls:     string(controls),
		HarnessRepo:         opts.HarnessRepo,
		BundleObject:        opts.BundleObject,
		BundleGeneration:    opts.BundleGeneration,
		BundleSHA256:        opts.BundleSHA256,
		RunFile:             opts.RunFile,
		RunFileSHA256:       sha256Hex(staged),
		RunFileBase64:       base64.StdEncoding.EncodeToString(staged),
		Executor:            plan.Executor,
		Observers:           override,
		PodDeadlineSeconds:  pod,
		JobDeadlineSeconds:  job,
		ReadyWaitSeconds:    int64(math.Ceil(plan.Duration.Seconds())),
		ReserveSeconds:      int64(DeadlineReserve.Seconds()),
		FinalizationSeconds: int64(DefaultFinalizationBound.Seconds()),
		Servers:             jobServers,
		NATSCPU:             jobNATSCPU,
		NATSSizePurpose:     "template default allocation",
		NATSMemory:          plan.Run.NATS.Memory,
		NATSGoMemLimit:      natsGoMemLimit(plan.NATSMemory),
		WorkSizeLimit:       "16Gi",
		NATSEphemeral:       "4Gi",
		ReplicaCPU:          jobReplicaCPU,
		ReplicaMemory:       jobReplicaMemory,
	}
	if plan.Native != nil {
		data.NATSBin, data.NATSCPU, data.NATSSizePurpose = jobNATSBin, nativeNATSCPU, "recorded NATS limit of the deciding run"
		for i := range plan.Native.Settings.Replicas {
			data.Replicas = append(data.Replicas, fanoutInstanceID(i))
		}
		data.Native, data.Deciding, data.Worker = true, plan.Native.Deciding, opts.Worker
		data.RouteProxies, data.RouteProxiesCPU, data.RouteProxiesMemory = routeProxiesContainer, routeProxiesCPU, routeProxiesMemory
		for _, server := range jobServers {
			data.RouteProxyFiles = append(data.RouteProxyFiles, "/work/control/"+routeProxiesContainer+"/"+routeProxyFile(server))
		}
		storage := nativeStorage(plan.Native.Settings)
		data.WorkSizeLimit, data.NATSEphemeral = storage.WorkSizeLimit, storage.NATSEphemeralStorage
		data.PodsReadyTimeoutSeconds = int64(NativePodReadyBound.Seconds())
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		return "", err
	}
	if err := checkRenderedKeys(out.Bytes(), opts.LabelDomain); err != nil {
		return "", err
	}
	return out.String(), nil
}

// yamlQuote is s as a YAML double-quoted scalar.
func yamlQuote(s string) (string, error) {
	b, err := json.Marshal(s)
	return string(b), err
}

// checkTemplateLiterals refuses a template that writes a host or a gs:// path: every bucket,
// domain and registry must come from a render input.
func checkTemplateLiterals(text string) error {
	var found []string
	for _, host := range templateHostPattern.FindAllString(text, -1) {
		if !slices.Contains(publicTemplateHosts, host) {
			found = append(found, host)
		}
	}
	if strings.Contains(text, "gs://") {
		found = append(found, "gs://")
	}
	if len(found) > 0 {
		return fmt.Errorf("envoy-job render: the committed template names %s; a private value must come from a flag", strings.Join(found, ", "))
	}
	return nil
}

// podsReadyAnnotation is Kueue's annotation on a Job that holds its Workload's wait for its pod's
// Ready past the worker's own timeout; a native run's Job carries it (job.yaml.tmpl).
const podsReadyAnnotation = "kueue.x-k8s.io/wait-for-pods-ready"

// checkRenderedKeys checks that every label and annotation key with a domain, of every rendered
// Job, uses the render's label domain, so no key of the template carries another, but Kueue's
// wait-for-pods-ready annotation on a Job's own metadata.
func checkRenderedKeys(manifest []byte, domain string) error {
	dec := yaml.NewDecoder(bytes.NewReader(manifest))
	for {
		var doc struct {
			Metadata jobMeta `yaml:"metadata"`
			Spec     struct {
				Template struct {
					Metadata jobMeta `yaml:"metadata"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("envoy-job render: the rendered Job is not YAML: %w", err)
		}
		for i, m := range []jobMeta{doc.Metadata, doc.Spec.Template.Metadata} {
			for j, keys := range []map[string]string{m.Labels, m.Annotations} {
				for key := range keys {
					prefix, _, ok := strings.Cut(key, "/")
					kueue := i == 0 && j == 1 && key == podsReadyAnnotation
					if ok && prefix != domain && prefix != "size."+domain && !kueue {
						return fmt.Errorf("envoy-job render: key %q is not under the label domain", key)
					}
				}
			}
		}
	}
}

type jobMeta struct {
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations"`
}

// newRunID is a run id from the run file's name, the time and 4 random hex digits.
func newRunID(runFile string, now time.Time) (string, error) {
	base := strings.Trim(runIDCutPattern.ReplaceAllString(strings.ToLower(strings.TrimSuffix(filepath.Base(runFile), filepath.Ext(runFile))), "-"), "-")
	if len(base) > 16 {
		base = strings.TrimRight(base[:16], "-")
	}
	var random [2]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	id := now.UTC().Format("060102-150405") + "-" + hex.EncodeToString(random[:])
	if base != "" {
		id = base + "-" + id
	}
	return id, nil
}

// RunJobCommand is `loadgen envoy-job render`: it renders a run file into the Job file -out and
// prints the run id it gives the run; `loadgen envoy-job launch` submits a native run's rendered
// Job and records its admission (runLaunchCommand).
func RunJobCommand(args []string) error {
	if len(args) > 0 && args[0] == "launch" {
		return runLaunchCommand(args[1:])
	}
	if len(args) == 0 || args[0] != "render" {
		return errors.New(jobUsage)
	}
	fs := flag.NewFlagSet("envoy-job render", flag.ContinueOnError)
	var opts JobRenderOptions
	fs.StringVar(&opts.RunFile, "run", "", "the run file")
	fs.StringVar(&opts.ResultsFolder, "results-folder", "", "the <folder> of results/<folder>/envoy-harness/ (required)")
	fs.StringVar(&opts.Bucket, "bucket", "", "the build farm's bucket (required, no default)")
	fs.StringVar(&opts.LabelDomain, "label-domain", "", "the domain of the build farm's label keys (required, no default)")
	fs.StringVar(&opts.HarnessCommit, "harness-commit", "", "the commit of the harness's own programs (required)")
	fs.StringVar(&opts.HarnessRepo, "repo", "", "the git URL that holds the harness commit")
	fs.StringVar(&opts.BundleObject, "bundle-object", "", "the staged git bundle that holds the harness commit")
	fs.StringVar(&opts.BundleGeneration, "bundle-generation", "", "the staged bundle's generation")
	fs.StringVar(&opts.BundleSHA256, "bundle-sha256", "", "the staged bundle's SHA-256")
	fs.StringVar(&opts.Session, "session", "", "the omp session id (required)")
	fs.StringVar(&opts.Title, "title", "", "the omp session title (required)")
	fs.StringVar(&opts.Owner, "owner", "", "the owner label (required)")
	fs.StringVar(&opts.Project, "project", "", "the project label (required)")
	fs.StringVar(&opts.Image, "image", "", "the worker image by its index digest (required)")
	fs.StringVar(&opts.ProfilesFile, "profiles", "", "a native run's measured profiles file (required for driver native)")
	fs.StringVar(&opts.BenchmarkCommit, "benchmark-commit", "", "the commit whose cmd/fanoutproto a native run builds (required for driver native)")
	fs.StringVar(&opts.NATSImage, "nats-image", "", "a native run's NATS image by its digest (testnats.HubImage's where empty)")
	fs.StringVar(&opts.NATSVersion, "nats-version", "", "the nats-server version of -nats-image ("+benchmarkNATSVersion+" where empty)")
	fs.StringVar(&opts.Worker, "worker", "", "the cluster a native run's Job is pinned to (required for driver native)")
	fs.BoolVar(&opts.GateOnly, "gate-only", false, "a native run that stops once every NATS server serves and is reached, before any phase")
	fs.StringVar(&opts.SnapshotBuild, "snapshot-build", "", "render a native run as the build of this phase's snapshot")
	fs.StringVar(&opts.RunID, "run-id", "", "the run id; generated from the run file's name and the time where empty")
	observers := fs.String("observers", "", "a comma-separated list that overrides the run file's observers")
	out := fs.String("out", "", "the Job file to write (required)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 || *out == "" || opts.RunFile == "" {
		return errors.New(jobUsage)
	}
	if *observers != "" {
		opts.Observers = strings.Split(*observers, ",")
	}
	data, err := os.ReadFile(opts.RunFile)
	if err != nil {
		return fmt.Errorf("envoy-job render: %w", err)
	}
	opts.RunFileData = data
	if opts.ProfilesFile != "" {
		if opts.Profiles, err = os.ReadFile(opts.ProfilesFile); err != nil {
			return fmt.Errorf("envoy-job render: -profiles: %w", err)
		}
	}
	if runFileDriver(data) == DriverNative {
		ctx := context.Background()
		spread, err := ReadProductionSpread(ctx, runKubectl)
		if err != nil {
			return fmt.Errorf("envoy-job render: production's route round trip: %w", err)
		}
		project, err := metadataProject(ctx)
		if err != nil {
			return fmt.Errorf("envoy-job render: production's route round trip: %w", err)
		}
		reading, err := ReadProductionRouteRTT(ctx, promQLClient{Project: project, Tokens: MetadataTokenSource{}}.Query, spread)
		if err != nil {
			return fmt.Errorf("envoy-job render: %w", err)
		}
		opts.RouteRTT = &reading
		snapshots := snapshotStorage{client: &StorageClient{Tokens: MetadataTokenSource{}}, bucket: opts.Bucket, folder: opts.ResultsFolder}
		opts.SnapshotIndex = func(ctx context.Context, key string) (*SnapshotIndex, error) {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			return snapshots.readIndex(ctx, key)
		}
	}
	opts.BaselineResolver = func(program string) (string, error) {
		return ResolveBaselineCommit(context.Background(), "", baselineMainRef, opts.HarnessCommit, program)
	}
	if opts.RunID == "" {
		name := opts.RunFile
		if opts.SnapshotBuild != "" {
			name = "snap-" + opts.SnapshotBuild + "-" + filepath.Base(opts.RunFile)
		}
		if opts.RunID, err = newRunID(name, time.Now()); err != nil {
			return err
		}
	}
	manifest, err := RenderJobManifest(opts)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, []byte(manifest), 0o644); err != nil {
		return fmt.Errorf("envoy-job render: %w", err)
	}
	fmt.Printf("rendered %s: run %s\nresults: results/%s/envoy-harness/%s/<pod uid>/ in the bucket\n", *out, opts.RunID, opts.ResultsFolder, opts.RunID)
	return nil
}
