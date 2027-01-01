package mergebotbuild

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/impersonate"
	"google.golang.org/api/option"
)

// Config is the build-service tester's settings file, which the deployment writes and
// DISPATCH_MERGE_BOT_BUILD_TESTER_FILE names. Every name of the build service comes from it.
// Workers holds each worker cluster where the Job templates place Dispatch's Jobs, by its name
// as the manager's Workloads give it. RemoteCAFile names the file of the build service's
// certificate authority, whose PEM text each Job's command carries. MainSuite, where a deployment
// gives it, says where main's full suite runs its tests, whose client values the native parts
// then give theirs.
type Config struct {
	Namespace            string                        `json:"namespace"`
	TokenLabel           string                        `json:"token_label"`
	Bucket               string                        `json:"bucket"`
	Prefix               string                        `json:"prefix"`
	Parts                int                           `json:"parts"`
	AdmitLimit           string                        `json:"admit_limit"`
	EndGrace             string                        `json:"end_grace"`
	Deadline             string                        `json:"deadline"`
	MaxObjectBytes       int64                         `json:"max_object_bytes"`
	MaxRunBytes          int64                         `json:"max_run_bytes"`
	NativePlatform       string                        `json:"native_platform"`
	ArmPlatform          string                        `json:"arm_platform"`
	BazelOptions         []string                      `json:"bazel_options"`
	RemoteExecutor       string                        `json:"remote_executor"`
	RemoteInstanceName   string                        `json:"remote_instance_name"`
	RemoteAudience       string                        `json:"remote_audience"`
	RemoteCAFile         string                        `json:"remote_ca_file"`
	RemoteExecImage      string                        `json:"remote_exec_image"`
	MaxRunningParts      int                           `json:"max_running_parts"`
	WriterPin            map[string]mergebot.WriterPin `json:"writer_pin"`
	MainSuite            *MainSuiteFile                `json:"main_suite"`
	NativeJobFile        string                        `json:"native_job_file"`
	ArmJobFile           string                        `json:"arm_job_file"`
	KataJobFile          string                        `json:"kata_job_file"`
	Manager              EndpointFile                  `json:"manager"`
	Workers              map[string]EndpointFile       `json:"workers"`
	LegacyKataWorker     json.RawMessage               `json:"kata_worker"`
	GoogleServiceAccount string                        `json:"google_service_account"`
	WorkloadAPIVersion   string                        `json:"workload_api_version"`
}

// MainSuiteFile is where main's full suite runs its tests: its checkout, Bazel's output root, the
// home of its Go caches, the suffix of its LEGION_PLATFORM after the container image, and the
// checkout's helper that gives the Go SDK's path under Bazel's output base.
type MainSuiteFile struct {
	Checkout       string `json:"checkout"`
	OutputRoot     string `json:"output_root"`
	Home           string `json:"home"`
	PlatformSuffix string `json:"platform_suffix"`
	GoSDKHelper    string `json:"go_sdk_helper"`
}

// EndpointFile is one cluster's API server and the file of its certificate authority.
type EndpointFile struct {
	Server string `json:"server"`
	CAFile string `json:"ca_file"`
}

// Loaded is a settings file with the tester's settings and cluster endpoints.
type Loaded struct {
	Settings             mergebot.BuildSettings
	Manager              Endpoint
	Workers              map[string]Endpoint
	GoogleServiceAccount string
	WorkloadAPIVersion   string
}

// LoadConfig reads the settings file at path, the Job templates and certificate authorities it
// names, and refuses a file that leaves any name of the build service unset, names an unknown
// field, or gives a server that is not https.
func LoadConfig(path string) (Loaded, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Loaded{}, err
	}
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Loaded{}, fmt.Errorf("%s: %w", path, err)
	}
	s := mergebot.BuildSettings{
		Namespace: c.Namespace, TokenLabel: c.TokenLabel, Bucket: c.Bucket, Prefix: c.Prefix,
		Parts: c.Parts, MaxObjectBytes: c.MaxObjectBytes, MaxRunBytes: c.MaxRunBytes, NativePlatform: c.NativePlatform, ArmPlatform: c.ArmPlatform,
		BazelOptions: c.BazelOptions, RemoteExecutor: c.RemoteExecutor, RemoteInstanceName: c.RemoteInstanceName,
		RemoteAudience: c.RemoteAudience, RemoteExecImage: c.RemoteExecImage, MaxRunningParts: c.MaxRunningParts, WriterPin: c.WriterPin,
	}
	if m := c.MainSuite; m != nil {
		s.MainSuite = &mergebot.BuildMainSuite{Checkout: m.Checkout, OutputRoot: m.OutputRoot, Home: m.Home, PlatformSuffix: m.PlatformSuffix,
			GoSDKHelper: m.GoSDKHelper}
	}
	if c.RemoteCAFile != "" {
		ca, err := os.ReadFile(c.RemoteCAFile)
		if err != nil {
			return Loaded{}, fmt.Errorf("%s: remote_ca_file: %w", path, err)
		}
		s.RemoteCA = string(ca)
	}
	for name, d := range map[string]struct {
		text string
		to   *time.Duration
	}{"admit_limit": {c.AdmitLimit, &s.AdmitLimit}, "end_grace": {c.EndGrace, &s.EndGrace}, "deadline": {c.Deadline, &s.Deadline}} {
		if d.text == "" {
			continue
		}
		v, err := time.ParseDuration(d.text)
		if err != nil || v <= 0 {
			return Loaded{}, fmt.Errorf("%s: %s %q is not a positive duration", path, name, d.text)
		}
		*d.to = v
	}
	if c.NativeJobFile == "" {
		return Loaded{}, fmt.Errorf("%s: no native_job_file", path)
	}
	if s.NativeJob, err = readJob(c.NativeJobFile); err != nil {
		return Loaded{}, fmt.Errorf("%s: native_job_file: %w", path, err)
	}
	if c.ArmJobFile != "" {
		if s.ArmJob, err = readJob(c.ArmJobFile); err != nil {
			return Loaded{}, fmt.Errorf("%s: arm_job_file: %w", path, err)
		}
	}
	if c.KataJobFile != "" {
		if s.KataJob, err = readJob(c.KataJobFile); err != nil {
			return Loaded{}, fmt.Errorf("%s: kata_job_file: %w", path, err)
		}
	}
	s = s.WithDefaults()
	if err := s.Validate(); err != nil {
		return Loaded{}, fmt.Errorf("%s: %w", path, err)
	}
	if c.WorkloadAPIVersion == "" {
		c.WorkloadAPIVersion = "v1beta2"
	}
	switch c.WorkloadAPIVersion {
	case "v1beta1", "v1beta2":
	default:
		return Loaded{}, fmt.Errorf("%s: workload_api_version %q is neither v1beta1 nor v1beta2", path, c.WorkloadAPIVersion)
	}
	out := Loaded{Settings: s, GoogleServiceAccount: c.GoogleServiceAccount, WorkloadAPIVersion: c.WorkloadAPIVersion}
	if out.Manager, err = c.Manager.load("manager"); err != nil {
		return Loaded{}, fmt.Errorf("%s: %w", path, err)
	}
	if len(c.Workers) == 0 {
		return Loaded{}, fmt.Errorf("%s: no workers", path)
	}
	out.Workers = make(map[string]Endpoint, len(c.Workers))
	for _, name := range slices.Sorted(maps.Keys(c.Workers)) {
		if name == "" {
			return Loaded{}, fmt.Errorf("%s: a worker name is empty", path)
		}
		if out.Workers[name], err = c.Workers[name].load(fmt.Sprintf("worker %q", name)); err != nil {
			return Loaded{}, fmt.Errorf("%s: %w", path, err)
		}
	}
	return out, nil
}

func readJob(path string) (json.RawMessage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !json.Valid(raw) {
		return nil, errors.New("not JSON")
	}
	return raw, nil
}

func (e EndpointFile) load(name string) (Endpoint, error) {
	if e.Server == "" {
		return Endpoint{}, fmt.Errorf("the %s has no server", name)
	}
	if len(e.Server) < len("https://") || e.Server[:len("https://")] != "https://" {
		return Endpoint{}, fmt.Errorf("the %s server %q is not https", name, e.Server)
	}
	out := Endpoint{Server: e.Server}
	if e.CAFile != "" {
		ca, err := os.ReadFile(e.CAFile)
		if err != nil {
			return Endpoint{}, fmt.Errorf("the %s's ca_file: %w", name, err)
		}
		out.CAData = ca
	}
	return out, nil
}

// NewTester builds the Kubernetes clients and Cloud Storage reader with Dispatch's Google identity.
func NewTester(ctx context.Context, l Loaded, journal mergebot.BuildJournal, log *slog.Logger) (*mergebot.BuildTester, error) {
	scopes := []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email"}
	tokens, err := google.DefaultTokenSource(ctx, scopes...)
	if err != nil {
		return nil, fmt.Errorf("mergebotbuild: application default credentials: %w", err)
	}
	if l.GoogleServiceAccount != "" {
		if tokens, err = impersonate.CredentialsTokenSource(ctx, impersonate.CredentialsConfig{TargetPrincipal: l.GoogleServiceAccount, Scopes: scopes}); err != nil {
			return nil, fmt.Errorf("mergebotbuild: impersonating %s: %w", l.GoogleServiceAccount, err)
		}
	}
	manager, err := NewKube(l.Manager, l.Settings.Namespace, tokens)
	if err != nil {
		return nil, err
	}
	manager.WorkloadAPIVersion = l.WorkloadAPIVersion
	workers := make(map[string]mergebot.BuildWatchSource, len(l.Workers))
	for name, endpoint := range l.Workers {
		worker, err := NewKube(endpoint, l.Settings.Namespace, tokens)
		if err != nil {
			return nil, fmt.Errorf("worker %q: %w", name, err)
		}
		workers[name] = worker
	}
	client, err := storage.NewClient(ctx, option.WithTokenSource(tokens))
	if err != nil {
		return nil, fmt.Errorf("mergebotbuild: Cloud Storage client: %w", err)
	}
	return &mergebot.BuildTester{Settings: l.Settings, Manager: manager, Workers: workers,
		Bucket: Bucket{Handle: client.Bucket(l.Settings.Bucket)}, Journal: journal, Log: log}, nil
}
