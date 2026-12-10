package envoyload

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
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

// jobServers are the NATS containers of the pod, one server each.
var jobServers = []string{"nats-0", "nats-1", "nats-2"}

const jobUsage = `usage: loadgen envoy-job render -run <run file> -results-folder <folder> -bucket <bucket>
  -label-domain <label domain> -harness-commit <commit> -session <session> -title <title>
  -owner <owner> -project <project> -image <image>@sha256:<digest>
  (-repo <git url> | -bundle-object <object> -bundle-generation <n> -bundle-sha256 <sha256>)
  [-observers <a,b>] [-run-id <id>] -out <file>`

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
	// publicTemplateHosts are the hosts and key domains of Google Cloud and Kubernetes that the
	// template may name.
	publicTemplateHosts = []string{"cloud.google.com", "storage.googleapis.com", "batch.kubernetes.io"}
)

var observerRegistry = struct {
	sync.RWMutex
	m map[string]bool
}{m: map[string]bool{"core": true}}

// RegisterObserver adds an observer a run file or -observers may name; core is side A's. It
// panics on an empty or taken name, as a registration at init does.
func RegisterObserver(name string) {
	observerRegistry.Lock()
	defer observerRegistry.Unlock()
	if name == "" || observerRegistry.m[name] {
		panic("envoyload: observer " + name + " is empty or registered twice")
	}
	observerRegistry.m[name] = true
}

func knownObserver(name string) bool {
	observerRegistry.RLock()
	defer observerRegistry.RUnlock()
	return observerRegistry.m[name]
}

// JobRenderOptions are the render's inputs. Every private value is one of them, never a default.
// The harness source is HarnessRepo, or the git bundle BundleObject at BundleGeneration with
// BundleSHA256 that `loadgen envoy-stage bundle` staged. Observers, where not nil, overrides the
// run file's list.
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
}

// jobRunFile is the part of a run file the render reads; the driver reads the rest.
type jobRunFile struct {
	Checks       []string            `yaml:"checks"`
	Driver       string              `yaml:"driver"`
	Executor     string              `yaml:"executor"`
	ExternalTest *jobRunExternalTest `yaml:"external_test"`
	Observers    []string            `yaml:"observers"`
	Phases       []jobRunPhase       `yaml:"phases"`
	Settle       jobRunSettle        `yaml:"settle"`
}

type jobRunSettle struct {
	Bound string `yaml:"bound"`
}

type jobRunExternalTest struct {
	SourceCommit      string            `yaml:"source_commit"`
	Argv              []string          `yaml:"argv"`
	Env               map[string]string `yaml:"env"`
	MaxDuration       string            `yaml:"max_duration"`
	ExpectedArtifacts []string          `yaml:"expected_artifacts"`
	Mode              string            `yaml:"mode"`
}

type jobRunPhase struct {
	Name     string `yaml:"name"`
	Ramp     string `yaml:"ramp"`
	Duration string `yaml:"duration"`
}

// jobPlan is what the render takes from the run file: its executor, its observers and the
// duration its deadlines hold.
type jobPlan struct {
	Executor  string
	Observers []string
	Duration  time.Duration
}

// planJob reads and checks the run file's executor, observers and duration. A non-load executor
// runs its external_test descriptor, whose max_duration is its duration; a load run's is
// DefaultLoadBuildAllowance, each phase's ramp and duration, and the settle bound.
func planJob(data []byte, harnessCommit string, override []string) (jobPlan, error) {
	var rf jobRunFile
	if err := yaml.Unmarshal(data, &rf); err != nil {
		return jobPlan{}, fmt.Errorf("run file: %w", err)
	}
	var errs []error
	if len(rf.Checks) == 0 {
		errs = append(errs, errors.New("checks is required"))
	}
	if rf.Driver != "" && rf.Driver != "listener" {
		errs = append(errs, fmt.Errorf("driver %q is refused: only listener is a session driver", rf.Driver))
	}
	plan := jobPlan{Executor: rf.Executor, Observers: rf.Observers}
	if plan.Executor == "" {
		plan.Executor = ExecutorLoad
	}
	if _, ok := LookupExecutor(plan.Executor); !ok {
		errs = append(errs, fmt.Errorf("executor %q is not registered", plan.Executor))
	}
	if override != nil {
		plan.Observers = override
	}
	if len(plan.Observers) == 0 {
		plan.Observers = []string{"core"}
	}
	for i, o := range plan.Observers {
		if !knownObserver(o) {
			errs = append(errs, fmt.Errorf("observer %q is not registered", o))
		} else if slices.Contains(plan.Observers[:i], o) {
			errs = append(errs, fmt.Errorf("observer %q is named twice", o))
		}
	}
	if plan.Executor == ExecutorLoad {
		if rf.ExternalTest != nil {
			errs = append(errs, errors.New("external_test is refused beside executor load"))
		}
		d, err := loadRunDuration(rf)
		errs = append(errs, err)
		plan.Duration = d
	} else {
		d, err := externalTestDuration(rf.ExternalTest, harnessCommit)
		errs = append(errs, err)
		plan.Duration = d
	}
	if err := errors.Join(errs...); err != nil {
		return jobPlan{}, fmt.Errorf("run file: %w", err)
	}
	return plan, nil
}

func loadRunDuration(rf jobRunFile) (time.Duration, error) {
	if len(rf.Phases) == 0 {
		return 0, errors.New("phases is required for executor load")
	}
	total := DefaultLoadBuildAllowance
	settle, err := positiveDuration("settle.bound", rf.Settle.Bound)
	if err != nil {
		return 0, err
	}
	total += settle
	for i, p := range rf.Phases {
		d, err := positiveDuration(fmt.Sprintf("phases[%d].duration", i), p.Duration)
		if err != nil {
			return 0, err
		}
		total += d
		if p.Ramp != "" {
			r, err := time.ParseDuration(p.Ramp)
			if err != nil || r < 0 {
				return 0, fmt.Errorf("phases[%d].ramp %q is not a duration", i, p.Ramp)
			}
			total += r
		}
	}
	return total, nil
}

func externalTestDuration(et *jobRunExternalTest, harnessCommit string) (time.Duration, error) {
	if et == nil {
		return 0, errors.New("external_test is required for an executor other than load")
	}
	d, err := positiveDuration("external_test.max_duration", et.MaxDuration)
	if err != nil {
		return 0, err
	}
	commit := et.SourceCommit
	if commit == "head" {
		commit = harnessCommit
	}
	spec := ExternalTestSpec{SourceCommit: commit, Argv: et.Argv, Env: et.Env, MaxDurationS: d.Seconds(), ExpectedArtifacts: et.ExpectedArtifacts, Mode: et.Mode}
	return d, spec.Validate()
}

func positiveDuration(field, value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s %q is not a positive duration", field, value)
	}
	return d, nil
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
	Servers             []string
}

// RenderJobManifest fills the Job of one run. It refuses an unset or malformed input, a run file
// that breaks a rule the Job depends on, and a committed template that names a private value.
func RenderJobManifest(opts JobRenderOptions) (string, error) {
	if err := checkTemplateLiterals(jobTemplate); err != nil {
		return "", err
	}
	if err := opts.validate(); err != nil {
		return "", err
	}
	plan, err := planJob(opts.RunFileData, opts.HarnessCommit, opts.Observers)
	if err != nil {
		return "", fmt.Errorf("envoy-job render: %s: %w", opts.RunFile, err)
	}
	pod, job := jobDeadlines(plan.Duration)
	override := ""
	if opts.Observers != nil {
		override = strings.Join(plan.Observers, ",")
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
		HarnessRepo:         opts.HarnessRepo,
		BundleObject:        opts.BundleObject,
		BundleGeneration:    opts.BundleGeneration,
		BundleSHA256:        opts.BundleSHA256,
		RunFile:             opts.RunFile,
		RunFileSHA256:       sha256Hex(opts.RunFileData),
		RunFileBase64:       base64.StdEncoding.EncodeToString(opts.RunFileData),
		Executor:            plan.Executor,
		Observers:           override,
		PodDeadlineSeconds:  pod,
		JobDeadlineSeconds:  job,
		ReadyWaitSeconds:    int64(math.Ceil(plan.Duration.Seconds())),
		ReserveSeconds:      int64(DeadlineReserve.Seconds()),
		FinalizationSeconds: int64(DefaultFinalizationBound.Seconds()),
		Servers:             jobServers,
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

// checkRenderedKeys checks that every label and annotation key with a domain uses the render's
// label domain, so no key of the template carries another.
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
	fs.StringVar(&opts.HarnessRepo, "repo", "", "the git URL that holds the harness commit")
	fs.StringVar(&opts.BundleObject, "bundle-object", "", "the staged git bundle that holds the harness commit")
	fs.StringVar(&opts.BundleGeneration, "bundle-generation", "", "the staged bundle's generation")
	fs.StringVar(&opts.BundleSHA256, "bundle-sha256", "", "the staged bundle's SHA-256")
	fs.StringVar(&opts.Session, "session", "", "the omp session id (required)")
	fs.StringVar(&opts.Title, "title", "", "the omp session title (required)")
	fs.StringVar(&opts.Owner, "owner", "", "the owner label (required)")
	fs.StringVar(&opts.Project, "project", "", "the project label (required)")
	fs.StringVar(&opts.Image, "image", "", "the worker image by its index digest (required)")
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
