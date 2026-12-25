package mergebotbuild

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/impersonate"
	"google.golang.org/api/option"
)

// Config is the build-service tester's settings file, which the deployment writes and
// DISPATCH_MERGE_BOT_BUILD_TESTER_FILE names. Every name of the build service comes from it.
type Config struct {
	Namespace            string                        `json:"namespace"`
	Worker               string                        `json:"worker"`
	TokenLabel           string                        `json:"token_label"`
	Bucket               string                        `json:"bucket"`
	Prefix               string                        `json:"prefix"`
	Parts                int                           `json:"parts"`
	AdmitLimit           string                        `json:"admit_limit"`
	EndGrace             string                        `json:"end_grace"`
	Deadline             string                        `json:"deadline"`
	Interval             string                        `json:"interval"`
	MaxObjectBytes       int64                         `json:"max_object_bytes"`
	MaxRunBytes          int64                         `json:"max_run_bytes"`
	ArmPlatform          string                        `json:"arm_platform"`
	BazelOptions         []string                      `json:"bazel_options"`
	CacheKeyRef          string                        `json:"cache_key_ref"`
	WriterPin            map[string]mergebot.WriterPin `json:"writer_pin"`
	NativeJobFile        string                        `json:"native_job_file"`
	ArmJobFile           string                        `json:"arm_job_file"`
	KataJobFile          string                        `json:"kata_job_file"`
	KataWorker           string                        `json:"kata_worker"`
	Manager              EndpointFile                  `json:"manager"`
	Workers              map[string]EndpointFile       `json:"workers"`
	GoogleServiceAccount string                        `json:"google_service_account"`
	WorkloadAPIVersion   string                        `json:"workload_api_version"`
}

// EndpointFile is one cluster's API server and the file of its certificate authority.
type EndpointFile struct {
	Server string `json:"server"`
	CAFile string `json:"ca_file"`
}

// Loaded is a settings file read whole: the tester's settings and the endpoints of its clusters.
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
		Namespace: c.Namespace, Worker: c.Worker, TokenLabel: c.TokenLabel, Bucket: c.Bucket, Prefix: c.Prefix,
		KataWorker: c.KataWorker,
		Parts:      c.Parts, MaxObjectBytes: c.MaxObjectBytes, MaxRunBytes: c.MaxRunBytes, ArmPlatform: c.ArmPlatform,
		BazelOptions: c.BazelOptions, CacheKeyRef: c.CacheKeyRef, WriterPin: c.WriterPin,
	}
	for name, d := range map[string]struct {
		text string
		to   *time.Duration
	}{"admit_limit": {c.AdmitLimit, &s.AdmitLimit}, "end_grace": {c.EndGrace, &s.EndGrace}, "deadline": {c.Deadline, &s.Deadline}, "interval": {c.Interval, &s.Interval}} {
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
	out := Loaded{Settings: s, Workers: map[string]Endpoint{}, GoogleServiceAccount: c.GoogleServiceAccount, WorkloadAPIVersion: c.WorkloadAPIVersion}
	if out.Manager, err = c.Manager.load("manager"); err != nil {
		return Loaded{}, fmt.Errorf("%s: %w", path, err)
	}
	for _, worker := range []string{s.Worker, s.KataWorker} {
		if worker == "" {
			continue
		}
		if _, ok := c.Workers[worker]; !ok {
			return Loaded{}, fmt.Errorf("%s: workers names no endpoint for the worker %q", path, worker)
		}
	}
	if s.KataWorker != "" && len(s.KataJob) == 0 {
		return Loaded{}, fmt.Errorf("%s: kata_worker is set and kata_job_file is not", path)
	}
	for name, w := range c.Workers {
		if out.Workers[name], err = w.load("worker " + name); err != nil {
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

// NewTester builds the build-service tester from loaded settings: Kubernetes clients of the
// manager and of each worker, and a Cloud Storage reader, each as Dispatch's own Google identity
// through application default credentials.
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
	workers := Workers{}
	for name, e := range l.Workers {
		if workers[name], err = NewKube(e, l.Settings.Namespace, tokens); err != nil {
			return nil, err
		}
	}
	client, err := storage.NewClient(ctx, option.WithTokenSource(tokens))
	if err != nil {
		return nil, fmt.Errorf("mergebotbuild: Cloud Storage client: %w", err)
	}
	return &mergebot.BuildTester{Settings: l.Settings, Manager: manager, Worker: workers,
		Bucket: Bucket{Handle: client.Bucket(l.Settings.Bucket)}, Journal: journal, Log: log}, nil
}
