package envoyload

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/url"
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

//go:embed job.yaml.tmpl
var jobTemplate string

// DefaultLoadBuildAllowance is the time a load run's deadline keeps, before its phases, for its
// builds, its cluster and its programs' start.
const DefaultLoadBuildAllowance = 30 * time.Minute

const (
	headCommit       = "head"
	servedSeriesPath = "packages/envoy/cmd/listener/testdata/served-series.txt"
	baselineMainRef  = "origin/main"
)

var jobServers = []string{"nats-0", "nats-1", "nats-2"}

// DefaultNATSMemory is each NATS container's memory request and limit where the run file sets
// none, and natsCPU its CPU request and limit: the size the deployed clustered hub gives a server.
const (
	DefaultNATSMemory = "32Gi"
	natsCPU           = "5"
)

// natsStoreDir is where each NATS container mounts the volume that holds its server's store and
// nothing else. DefaultNATSStoreGiB is that volume's size where the run file sets none. It is chosen
// for its rates, not its room: the render's storage class provisions the default rates of its size
// (natsStoreRates), and this size gives productionDiskIOPerS.
const (
	natsStoreDir        = "/store"
	DefaultNATSStoreGiB = 265
)

// PodStartMargin is the time an attempt allows between its pod's start, which the pod's deadline
// counts from, and its container's, which is the start the driver can read.
const PodStartMargin = 2 * time.Minute

const (
	productionDiskIOPerS  = 4590
	productionDiskMiBPerS = 245
)

// StoreVolume is the volume of its own that each NATS server's store is on, with the rates its
// size provisions beside the most that production's servers get from theirs. FasterThanProduction
// is whether it does more operations a second than that: a load that a run on such a volume carried
// is not one that production's disks are shown to carry.
type StoreVolume struct {
	StorageClass         string  `json:"storage_class"`
	SizeGiB              int     `json:"size_gib"`
	IOPerS               float64 `json:"io_per_s"`
	MiBPerS              float64 `json:"mib_per_s"`
	ProductionIOPerS     float64 `json:"production_io_per_s"`
	ProductionMiBPerS    float64 `json:"production_mib_per_s"`
	FasterThanProduction bool    `json:"faster_than_production"`
}

func natsStoreRates(class string, gib int) StoreVolume {
	ioPerS := 3000 + 6*float64(gib)
	return StoreVolume{StorageClass: class, SizeGiB: gib, IOPerS: ioPerS, MiBPerS: min(140+1.5*float64(gib), 2400),
		ProductionIOPerS: productionDiskIOPerS, ProductionMiBPerS: productionDiskMiBPerS, FasterThanProduction: ioPerS > productionDiskIOPerS}
}

var natsMemoryPattern = regexp.MustCompile(`^([1-9][0-9]{0,6})(Mi|Gi)$`)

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

func natsGoMemLimit(memory int64) string {
	return strconv.FormatInt(memory*4/5>>20, 10) + "MiB"
}

const jobUsage = `usage: loadgen envoy-job render -run <run file> -results-folder <folder> -bucket <bucket>
  -label-domain <label domain> -harness-commit <commit> -session <session> -title <title>
  -owner <owner> -project <project> -image <image>@sha256:<digest>
  -compute-class <class> -storage-class <class>
  (-repo <git url> | -bundle-object <object> -bundle-generation <n> -bundle-sha256 <sha256>)
  [-merge-commit <commit>] [-observers <a,b>] [-run-id <id>] -out <file>`

var (
	runIDPattern        = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,38}[a-z0-9])?$`)
	labelValuePattern   = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	bucketPattern       = regexp.MustCompile(`^[a-z0-9][-a-z0-9_.]{1,61}[a-z0-9]$`)
	labelDomainPattern  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)+$`)
	storageClassPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	folderPattern       = regexp.MustCompile(`^[A-Za-z0-9][-A-Za-z0-9_.]{0,127}$`)
	generationPattern   = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	runIDCutPattern     = regexp.MustCompile(`[^a-z0-9]+`)
	templateHostPattern = regexp.MustCompile(`\b[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.(com|net|org|io|dev|app|cloud|internal|goog)\b`)
	publicTemplateHosts = []string{"cloud.google.com", "storage.googleapis.com", "batch.kubernetes.io", "kubernetes.io"}
)

// JobRenderOptions are the render's inputs. Every private value is one of them, never a default.
// The harness source is HarnessRepo, or the git bundle BundleObject at BundleGeneration with
// BundleSHA256 that `loadgen envoy-stage bundle` staged. ComputeClass is the class the pod's node
// is of, and StorageClass the class of each NATS server's store volume. Observers, where not nil,
// overrides the run file's list. BaselineResolver resolves a build's `commit: baseline` for its
// program; RunJobCommand sets it to ResolveBaselineCommit, and a run file that names baseline is
// refused where it is nil. MergeCommit is what a build's `commit: merge` names, required exactly
// where the run file has such a build.
type JobRenderOptions struct {
	RunID            string
	RunFile          string
	RunFileData      []byte
	ResultsFolder    string
	Bucket           string
	LabelDomain      string
	HarnessCommit    string
	MergeCommit      string
	HarnessRepo      string
	BundleObject     string
	BundleGeneration string
	BundleSHA256     string
	Session          string
	Title            string
	Owner            string
	Project          string
	Image            string
	ComputeClass     string
	StorageClass     string
	Observers        []string
	BaselineResolver func(program string) (string, error)
}

func planJob(data []byte, harnessCommit string, override []string) (*EffectiveRun, error) {
	rf, err := ParseRunFile(data)
	if err != nil {
		return nil, err
	}
	rf.Harness.Commit = harnessCommit
	return ValidateRunFile(rf, override)
}

func resolveBuildCommits(data []byte, harnessCommit string, baseline, merge func(program string) (string, error)) ([]byte, error) {
	resolvers := map[string]func(string) (string, error){BaselineCommit: baseline, MergeCommit: merge}
	rf, err := ParseRunFile(data)
	if err != nil || !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { _, named := resolvers[b.Commit]; return named || b.Commit == headCommit }) {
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
		case BaselineCommit, MergeCommit:
			resolve := resolvers[b.Commit]
			if resolve == nil {
				return nil, fmt.Errorf("builds[%d] (%s): commit %s is resolved by the render, which has no resolver", i, b.Program, b.Commit)
			}
			resolved, err := resolve(b.Program)
			if err != nil {
				return nil, fmt.Errorf("builds[%d] (%s): commit %s: %w", i, b.Program, b.Commit, err)
			}
			if !commitPattern.MatchString(resolved) {
				return nil, fmt.Errorf("builds[%d] (%s): commit %s resolved to %q, not a full commit", i, b.Program, b.Commit, resolved)
			}
			commit.SetString(resolved)
			if b.Commit == MergeCommit {
				continue
			}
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

func treeHolds(ctx context.Context, repoDir, commit, path string) (bool, error) {
	out, err := gitOutput(ctx, repoDir, "ls-tree", "--full-tree", "--name-only", commit, path)
	return out != "", err
}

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

func jobDeadlines(d time.Duration) (pod, job int64) {
	pod = int64(math.Ceil((d + DeadlineReserve + PodStartMargin).Seconds()))
	return pod, 2 * pod
}

func (o JobRenderOptions) validate() error {
	var errs []error
	required := []struct{ flag, value string }{
		{"-bucket", o.Bucket}, {"-label-domain", o.LabelDomain}, {"-results-folder", o.ResultsFolder},
		{"-harness-commit", o.HarnessCommit}, {"-session", o.Session}, {"-title", o.Title},
		{"-owner", o.Owner}, {"-project", o.Project}, {"-image", o.Image}, {"-run-id", o.RunID},
		{"-compute-class", o.ComputeClass}, {"-storage-class", o.StorageClass},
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
	check(o.MergeCommit == "" || commitPattern.MatchString(o.MergeCommit), "-merge-commit %q is not a full commit", o.MergeCommit)
	check(o.RunID == "" || runIDPattern.MatchString(o.RunID), "-run-id %q must be lower-case letters, digits and '-', at most 40", o.RunID)
	check(o.Image == "" || digestPattern.MatchString(o.Image), "-image %q is not pinned by its index digest (<image>@sha256:<digest>)", o.Image)
	check(o.StorageClass == "" || storageClassPattern.MatchString(o.StorageClass), "-storage-class %q is not a storage class name", o.StorageClass)
	for _, l := range []struct{ flag, value string }{{"-session", o.Session}, {"-owner", o.Owner}, {"-project", o.Project}, {"-compute-class", o.ComputeClass}} {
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
		if err := checkHarnessRepo(o.HarnessRepo); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("envoy-job render: %w", err)
	}
	return nil
}

func checkHarnessRepo(repo string) error {
	u, err := url.Parse(repo)
	if err != nil || strings.ContainsAny(repo, " \t\n\"'\\") {
		return errors.New("-repo is not one URL")
	}
	if _, credentials := removeCredentials([]byte(repo)); u.User != nil || credentials > 0 {
		return errors.New("-repo carries a user part or a credential, which the Job's text would hold: the pod reads the repository with none")
	}
	return nil
}

func checkRunFileText(data []byte) error {
	for _, empty := range []string{`""`, "''"} {
		data = bytes.ReplaceAll(data, []byte(empty), nil)
	}
	if _, credentials := removeCredentials(data); credentials == 0 {
		return nil
	}
	n := 0
	for line := range bytes.Lines(data) {
		n++
		if _, credentials := removeCredentials(line); credentials > 0 {
			return fmt.Errorf("run file: line %d holds a credential, which the Job's text and the stored record would hold", n)
		}
	}
	return errors.New("run file: it holds a credential, which the Job's text and the stored record would hold")
}

var objectNamePattern = regexp.MustCompile(`^[-A-Za-z0-9_./]+$`)

type jobTemplateData struct {
	RunID               string
	LabelDomain         string
	Owner               string
	Project             string
	Session             string
	Title               string
	Image               string
	ComputeClass        string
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
	ReserveSeconds      int64
	FinalizationSeconds int64
	Servers             []string
	NATSCPU             string
	NATSMemory          string
	NATSGoMemLimit      string
	NATSStoreClass      string
	NATSStoreGiB        int
	NATSStoreDir        string
}

// RenderJobManifest fills the Job of one run. It refuses an unset or malformed input, a run file
// that breaks a rule the Job depends on, and a committed template that names a private value. The
// Job stages the run file with each build's head, baseline and merge commit resolved.
func RenderJobManifest(opts JobRenderOptions) (string, error) {
	if err := checkTemplateLiterals(jobTemplate); err != nil {
		return "", err
	}
	if err := opts.validate(); err != nil {
		return "", err
	}
	merged := false
	staged, err := resolveBuildCommits(opts.RunFileData, opts.HarnessCommit, opts.BaselineResolver, func(string) (string, error) {
		merged = true
		if opts.MergeCommit == "" {
			return "", errors.New("-merge-commit is required: it names the merge commit to build")
		}
		return opts.MergeCommit, nil
	})
	if err != nil {
		return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
	}
	if opts.MergeCommit != "" && !merged {
		return "", fmt.Errorf("envoy-job render: %s: -merge-commit is given, and no build of the run file has commit %s", opts.RunFile, MergeCommit)
	}
	plan, err := planJob(staged, opts.HarnessCommit, opts.Observers)
	if err != nil {
		return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
	}
	if err := checkRunFileText(opts.RunFileData); err != nil {
		return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
	}
	if err := checkAxesHeld(plan); err != nil {
		return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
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
		ComputeClass:        opts.ComputeClass,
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
		ReserveSeconds:      int64(DeadlineReserve.Seconds()),
		FinalizationSeconds: int64(DefaultFinalizationBound.Seconds()),
		Servers:             jobServers,
		NATSCPU:             natsCPU,
		NATSMemory:          plan.Run.NATS.Memory,
		NATSGoMemLimit:      natsGoMemLimit(plan.NATSMemory),
		NATSStoreClass:      opts.StorageClass,
		NATSStoreGiB:        plan.Run.NATS.StoreGiB,
		NATSStoreDir:        natsStoreDir,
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

func yamlQuote(s string) (string, error) {
	b, err := json.Marshal(s)
	return string(b), err
}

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

func checkRenderedKeys(manifest []byte, domain string) error {
	var doc struct {
		Metadata jobMeta `yaml:"metadata"`
		Spec     struct {
			Template struct {
				Metadata jobMeta `yaml:"metadata"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(manifest, &doc); err != nil {
		return fmt.Errorf("envoy-job render: the rendered Job is not YAML: %w", err)
	}
	for _, m := range []jobMeta{doc.Metadata, doc.Spec.Template.Metadata} {
		for _, keys := range []map[string]string{m.Labels, m.Annotations} {
			for key := range keys {
				prefix, _, ok := strings.Cut(key, "/")
				if ok && prefix != domain && prefix != "size."+domain {
					return fmt.Errorf("envoy-job render: key %q is not under the label domain", key)
				}
			}
		}
	}
	return nil
}

type jobMeta struct {
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations"`
}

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
// prints the run id it gives the run.
func RunJobCommand(args []string) error {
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
	fs.StringVar(&opts.MergeCommit, "merge-commit", "", "the commit that the run file's `commit: merge` builds are built from; required where it has one")
	fs.StringVar(&opts.HarnessRepo, "repo", "", "the git URL that holds the harness commit")
	fs.StringVar(&opts.BundleObject, "bundle-object", "", "the staged git bundle that holds the harness commit")
	fs.StringVar(&opts.BundleGeneration, "bundle-generation", "", "the staged bundle's generation")
	fs.StringVar(&opts.BundleSHA256, "bundle-sha256", "", "the staged bundle's SHA-256")
	fs.StringVar(&opts.Session, "session", "", "the omp session id (required)")
	fs.StringVar(&opts.Title, "title", "", "the omp session title (required)")
	fs.StringVar(&opts.Owner, "owner", "", "the owner label (required)")
	fs.StringVar(&opts.Project, "project", "", "the project label (required)")
	fs.StringVar(&opts.Image, "image", "", "the worker image by its index digest (required)")
	fs.StringVar(&opts.ComputeClass, "compute-class", "", "the build farm's compute class for the pod (required, no default)")
	fs.StringVar(&opts.StorageClass, "storage-class", "", "the build farm's storage class for the NATS servers' store volumes (required, no default)")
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
	opts.BaselineResolver = func(program string) (string, error) {
		return ResolveBaselineCommit(context.Background(), "", baselineMainRef, opts.HarnessCommit, program)
	}
	if opts.RunID == "" {
		if opts.RunID, err = newRunID(opts.RunFile, time.Now()); err != nil {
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
