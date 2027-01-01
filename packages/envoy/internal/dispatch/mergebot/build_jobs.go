package mergebot

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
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
	// DefaultBuildMaxObject bounds each object of a run that Dispatch reads into memory.
	DefaultBuildMaxObject = 256 << 20
	// DefaultBuildMaxRun bounds the bytes of all of a run's objects that Dispatch holds at once.
	DefaultBuildMaxRun = 1 << 30
	// DefaultBuildArmPlatform is the platform whose compatibility the plan reads for a target that
	// the native platform cannot run, and on which the Arm part tests: the repository's arm64 Linux
	// platform, which names an arm64 Linux host and no cgo setting, so that cgo targets build with
	// cgo as on an arm64 host. rules_go's toolchain:linux_arm64 names cgo_off, and its go/platform
	// labels are config settings, which Bazel refuses as a platform.
	DefaultBuildArmPlatform = "//bazel/remote:linux_arm64"
	maxBuildManifestBytes   = 4 << 20
	// BuildServiceWork is the work that a run with no result counts as cancelled, so the existing
	// lost-runner path runs the same commit again and ends the staging at its third such end.
	BuildServiceWork   = "build-service"
	buildTestContainer = "test"
	// The architectures, and classes, a part can run on.
	BuildArchNative = "amd64"
	BuildArchArm    = "arm64"
	// BuildArchKata is the class whose Job runs a fixed reviewed entrypoint for the targets that
	// need a user namespace. Its run keys carry their own prefix, so the manager's admission can
	// hold them apart from the other parts.
	BuildArchKata = "kata"
)

// WriterPin is a released merge-bot-check archive for one architecture, by its SHA-256.
type WriterPin struct {
	URL, SHA256 string
}

// BuildSettings names everything of the build service that the tester uses. Legion names none of
// it; the deployment gives each value (plan task t-build-deploy).
type BuildSettings struct {
	Namespace                  string
	TokenLabel                 string
	Bucket, Prefix             string
	NativeJob, ArmJob, KataJob json.RawMessage
	Parts                      int
	AdmitLimit                 time.Duration
	EndGrace                   time.Duration
	Deadline                   time.Duration
	MaxObjectBytes             int64
	MaxRunBytes                int64
	NativePlatform             string
	ArmPlatform                string
	BazelOptions               []string
	// RemoteExecutor, RemoteInstanceName, RemoteAudience, RemoteCA and RemoteExecImage run the
	// Jobs' Bazel actions on the build service by remote execution, as main's full suite does: the
	// frontend as grpcs://host:port, the instance, the audience of the ID token that the Job's
	// Google identity signs, the frontend's certificate authority as PEM text, and the container
	// image of each action. All are set or none. The build service refuses a client's write to its
	// action cache, so the Jobs read that cache and upload nothing to it.
	RemoteExecutor     string
	RemoteInstanceName string
	RemoteAudience     string
	RemoteCA           string
	RemoteExecImage    string
	// MaxRunningParts bounds the tester's part Jobs that run on the manager at once, of every run
	// and staging: a run sends a part only while fewer run, and sends the next when one ends. It
	// is set with remote execution, and 0 is no bound.
	MaxRunningParts int
	WriterPin       map[string]WriterPin
	MainSuite       *BuildMainSuite
}

// BuildMainSuite is where main's full suite runs its tests on the build service.
type BuildMainSuite struct {
	Checkout, OutputRoot, Home, PlatformSuffix, GoSDKHelper string
}

// WithDefaults fills each unset limit with the spec's value. It leaves NativePlatform unset, so
// the native parts test, and the plan queries them, on Bazel's default platform, the one main's
// full suite tests on.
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
	if s.MaxObjectBytes == 0 {
		s.MaxObjectBytes = DefaultBuildMaxObject
	}
	if s.MaxRunBytes == 0 {
		s.MaxRunBytes = DefaultBuildMaxRun
	}
	if s.ArmPlatform == "" {
		s.ArmPlatform = DefaultBuildArmPlatform
	}
	return s
}

// Validate refuses settings that leave a name of the build service unset, or that give a platform
// among the Bazel options, where the plan would not record it.
func (s BuildSettings) Validate() error {
	var missing []string
	for name, v := range map[string]string{"namespace": s.Namespace, "token label": s.TokenLabel, "bucket": s.Bucket, "prefix": s.Prefix} {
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
	for _, option := range s.BazelOptions {
		if option == "--platforms" || strings.HasPrefix(option, "--platforms=") {
			return fmt.Errorf("build-service tester: bazel_options sets --platforms (%q); give native_platform or arm_platform, which the plan records and its parts test on", option)
		}
	}
	return s.validateRemoteExecution()
}

var (
	buildRemoteExecutor = regexp.MustCompile(`^grpcs://[A-Za-z0-9.-]+:([0-9]{1,5})$`)
	buildRemoteInstance = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	buildRemoteImage    = regexp.MustCompile(`^docker://[A-Za-z0-9][A-Za-z0-9._/:-]*@sha256:[0-9a-f]{64}$`)
	buildPlatformSuffix = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func (s BuildSettings) validateRemoteExecution() error {
	var unset []string
	for _, v := range s.remoteVars() {
		if v.value == "" {
			unset = append(unset, v.setting)
		}
	}
	if len(unset) == len(s.remoteVars()) {
		if s.MaxRunningParts != 0 {
			return errors.New("build-service tester: max_running_parts needs remote execution")
		}
		if s.MainSuite != nil {
			return errors.New("build-service tester: main_suite needs remote execution")
		}
		return nil
	}
	if len(unset) > 0 {
		return fmt.Errorf("build-service tester: remote execution needs %s", strings.Join(unset, ", "))
	}
	if m := buildRemoteExecutor.FindStringSubmatch(s.RemoteExecutor); m == nil {
		return fmt.Errorf("build-service tester: remote_executor %q is not grpcs://<host>:<port>", s.RemoteExecutor)
	} else if port, _ := strconv.Atoi(m[1]); port < 1 || port > 65535 {
		return fmt.Errorf("build-service tester: remote_executor %q has no port from 1 to 65535", s.RemoteExecutor)
	}
	if !buildRemoteInstance.MatchString(s.RemoteInstanceName) {
		return fmt.Errorf("build-service tester: remote_instance_name %q is not an instance name", s.RemoteInstanceName)
	}
	audience, err := url.Parse(s.RemoteAudience)
	if err != nil || audience.Scheme != "https" || audience.Hostname() == "" || audience.User != nil || audience.Fragment != "" ||
		strings.ContainsAny(s.RemoteAudience, " \t\r\n") {
		return fmt.Errorf("build-service tester: remote_audience %q is not an https URL", s.RemoteAudience)
	}
	if err := pemCertificates(s.RemoteCA); err != nil {
		return fmt.Errorf("build-service tester: the remote_ca_file certificate authority: %w", err)
	}
	if !buildRemoteImage.MatchString(s.RemoteExecImage) {
		return fmt.Errorf("build-service tester: remote_exec_image %q is not a docker:// image pinned by @sha256:<digest>", s.RemoteExecImage)
	}
	if s.MaxRunningParts < 1 || s.MaxRunningParts > s.Parts+1 {
		return fmt.Errorf("build-service tester: max_running_parts %d, want 1 to %d with remote execution", s.MaxRunningParts, s.Parts+1)
	}
	if m := s.MainSuite; m != nil {
		for _, dir := range []struct{ name, path string }{{"checkout", m.Checkout}, {"output_root", m.OutputRoot}, {"home", m.Home}} {
			if !path.IsAbs(dir.path) || path.Clean(dir.path) != dir.path {
				return fmt.Errorf("build-service tester: main_suite %s %q is not an absolute clean path", dir.name, dir.path)
			}
		}
		if !buildPlatformSuffix.MatchString(m.PlatformSuffix) {
			return fmt.Errorf("build-service tester: main_suite platform_suffix %q is not a platform name", m.PlatformSuffix)
		}
		if !filepath.IsLocal(m.GoSDKHelper) || path.Clean(m.GoSDKHelper) != m.GoSDKHelper {
			return fmt.Errorf("build-service tester: main_suite go_sdk_helper %q is not a clean path in the checkout", m.GoSDKHelper)
		}
	}
	return nil
}

// pemCertificates refuses text that is not one or more PEM certificates, each of which parses.
func pemCertificates(text string) error {
	rest := []byte(text)
	n := 0
	for {
		rest = bytes.TrimLeft(rest, " \t\r\n")
		if len(rest) == 0 {
			break
		}
		if !bytes.HasPrefix(rest, []byte("-----BEGIN ")) {
			return errors.New("it holds text that is not a PEM block")
		}
		block, after := pem.Decode(rest)
		if block == nil {
			return errors.New("a PEM block does not decode")
		}
		if block.Type != "CERTIFICATE" {
			return fmt.Errorf("it holds a PEM block of type %q, not CERTIFICATE", block.Type)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Errorf("certificate %d does not parse: %w", n+1, err)
		}
		n++
		rest = after
	}
	if n == 0 {
		return errors.New("it holds no PEM certificate")
	}
	return nil
}

type buildRemoteVar struct{ name, setting, value string }

// remoteVars is each remote execution setting as the Jobs' commands and a Kata Job's entrypoint
// receive it, with the settings file's name for it.
func (s BuildSettings) remoteVars() []buildRemoteVar {
	return []buildRemoteVar{
		{"MB_REMOTE_EXECUTOR", "remote_executor", s.RemoteExecutor},
		{"MB_REMOTE_INSTANCE_NAME", "remote_instance_name", s.RemoteInstanceName},
		{"MB_REMOTE_AUDIENCE", "remote_audience", s.RemoteAudience},
		{"MB_REMOTE_CA", "remote_ca_file", s.RemoteCA},
		{"MB_REMOTE_EXEC_IMAGE", "remote_exec_image", s.RemoteExecImage},
	}
}

func (s BuildSettings) object(job, name string) string { return s.Prefix + job + "/" + name }

//go:embed build_command/common.sh
var buildCommonScript string

//go:embed build_command/select.sh
var buildSelectScript string

//go:embed build_command/plan.sh
var buildPlanScript string

//go:embed build_command/inventory.sh
var buildInventoryScript string

//go:embed build_command/part.sh
var buildPartScript string

//go:embed build_command/share.sh
var buildShareScript string

//go:embed build_command/failed_targets.sh
var buildFailedTargetsScript string

type buildJobRequest struct {
	Name, Token, Role, Arch string
	Part, Parts             int
	Commit, Base            string
	PlanJob                 string
	Ref                     string
	TargetsSHA256           string
	Labels                  []string
	Platforms               BuildPlatforms
}

type preparedBuildJob struct {
	req     buildJobRequest
	body    json.RawMessage
	oneShot bool
	// planParts, for a part Job, is the number of parts of its plan, which its intent records.
	planParts int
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

func buildRunKeyPrefix(arch string) string {
	if arch == BuildArchKata {
		return "mbb-kata-"
	}
	return "mbb-"
}

func buildJobStem(prefix string, s Staging, push int) (string, error) {
	r, err := randomLower(6)
	if err != nil {
		return "", err
	}
	id := strings.ReplaceAll(s.ID.String(), "-", "")
	return fmt.Sprintf("%s%s-%d-%s", prefix, id[:8], push, r), nil
}

func (s BuildSettings) bindJobRequest(staging Staging, push int, req *buildJobRequest) error {
	var stem string
	var err error
	switch {
	case req.Role == BuildRolePlan:
		if stem, err = buildJobStem(buildRunKeyPrefix(BuildArchNative), staging, push); err != nil {
			return err
		}
		req.Name = stem + "-plan"
	case req.Arch == BuildArchKata:
		if stem, err = buildJobStem(buildRunKeyPrefix(req.Arch), staging, push); err != nil {
			return err
		}
		req.Name = stem + fmt.Sprintf("-p%d", req.Part)
	case req.Role == BuildRoleInventory:
		req.Name = strings.TrimSuffix(req.PlanJob, "-plan") + "-inventory"
	default:
		req.Name = strings.TrimSuffix(req.PlanJob, "-plan") + fmt.Sprintf("-p%d", req.Part)
	}
	if req.Token, err = newBuildToken(); err != nil {
		return err
	}
	req.Commit, req.Base = staging.SHA, staging.BaseSHA
	if req.Parts == 0 {
		req.Parts = s.Parts
	}
	return nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (s BuildSettings) platforms() BuildPlatforms {
	return BuildPlatforms{Native: s.NativePlatform, Arm: s.ArmPlatform}
}

func (s BuildSettings) command(req buildJobRequest) string {
	if req.Role == BuildRolePart {
		req.Platforms = s.platforms()
	}
	vars := [][2]string{
		{"MB_ROLE", req.Role}, {"MB_JOB", req.Name}, {"MB_COMMIT", req.Commit}, {"MB_BASE", req.Base},
		{"MB_PART", fmt.Sprint(req.Part)}, {"MB_PARTS", fmt.Sprint(req.Parts)}, {"MB_ARCH", req.Arch},
		{"MB_PLAN_JOB", req.PlanJob}, {"MB_BUCKET", s.Bucket}, {"MB_PREFIX", s.Prefix},
		{"MB_BAZEL_OPTIONS", strings.Join(s.BazelOptions, " ")},
		{"MB_NATIVE_PLATFORM", req.Platforms.Native}, {"MB_ARM_PLATFORM", req.Platforms.Arm},
		{"MB_MAX_OBJECT_BYTES", fmt.Sprint(s.MaxObjectBytes)}, {"MB_MAX_RUN_BYTES", fmt.Sprint(s.MaxRunBytes)},
	}
	armPart := req.Role == BuildRolePart && req.Arch == BuildArchArm
	if armPart {
		vars = append(vars, [2]string{"MB_SHARE", strings.Join(req.Labels, "\n")}, [2]string{"MB_TARGETS_SHA256", req.TargetsSHA256})
	}
	if s.RemoteExecutor != "" {
		for _, v := range s.remoteVars() {
			vars = append(vars, [2]string{v.name, v.value})
		}
		if m := s.MainSuite; m != nil && req.Role == BuildRolePart && !armPart {
			vars = append(vars, [2]string{"MB_SUITE_CHECKOUT", m.Checkout}, [2]string{"MB_SUITE_OUTPUT_ROOT", m.OutputRoot},
				[2]string{"MB_SUITE_HOME", m.Home}, [2]string{"MB_SUITE_PLATFORM_SUFFIX", m.PlatformSuffix},
				[2]string{"MB_SUITE_GO_SDK_HELPER", m.GoSDKHelper})
		}
	}
	if pin, ok := s.WriterPin[req.Arch]; ok {
		vars = append(vars, [2]string{"MB_WRITER_URL", pin.URL}, [2]string{"MB_WRITER_SHA256", pin.SHA256})
	}
	var b strings.Builder
	for _, v := range vars {
		fmt.Fprintf(&b, "%s=%s\n", v[0], shellQuote(v[1]))
	}
	b.WriteString(buildCommonScript)
	switch req.Role {
	case BuildRolePlan:
		b.WriteString(buildSelectScript)
		b.WriteString(buildPlanScript)
	case BuildRoleInventory:
		b.WriteString(buildInventoryScript)
	case BuildRolePart:
		if armPart {
			b.WriteString(buildShareScript)
		} else {
			b.WriteString(buildSelectScript)
		}
		b.WriteString(buildFailedTargetsScript)
		b.WriteString(buildPartScript)
	}
	return b.String()
}

// PartCommand is the command of the part Job named job: it tests part of parts on arch at commit,
// for a staging on base, on the platforms that a plan these settings render reads, and hands the
// pinned writer the failed targets' outputs.
func (s BuildSettings) PartCommand(job, arch string, part, parts int, commit, base string) string {
	return s.command(buildJobRequest{Name: job, Role: BuildRolePart, Arch: arch, Part: part, Parts: parts, Commit: commit, Base: base,
		Platforms: s.platforms()})
}

func (s BuildSettings) renderJob(req buildJobRequest) (json.RawMessage, bool, error) {
	template, runner := s.jobTemplate(req.Arch)
	if len(template) == 0 {
		return nil, false, fmt.Errorf("build-service tester: the deployment gives no %s Job template", runner)
	}
	var job map[string]any
	if err := json.Unmarshal(template, &job); err != nil {
		return nil, false, errors.New("build-service tester: the Job template does not decode as a JSON object")
	}
	test, err := testContainer(job)
	if err != nil {
		return nil, false, err
	}
	env, _ := test["env"].([]any)
	old := map[string]string{}
	for _, e := range env {
		entry, _ := e.(map[string]any)
		name, _ := entry["name"].(string)
		value, _ := entry["value"].(string)
		old[name] = value
	}
	if old["RT_RUN"] == "" || old["RT_REF"] == "" {
		return nil, false, errors.New("build-service tester: the Job template's test container has no RT_RUN or RT_REF")
	}
	replacer := strings.NewReplacer(old["RT_RUN"], req.Name, old["RT_REF"], req.Commit)
	job = replaceStrings(job, replacer).(map[string]any)
	meta, _ := job["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		job["metadata"] = meta
	}
	delete(meta, "name")
	delete(meta, "uid")
	delete(meta, "resourceVersion")
	meta["generateName"] = req.Name + "-"
	meta["namespace"] = s.Namespace
	setBuildLabel(job, s.TokenLabel, req.Token)
	spec, _ := job["spec"].(map[string]any)
	if spec == nil {
		return nil, false, errors.New("build-service tester: the Job template has no spec")
	}
	deadline := int64(s.Deadline / time.Second)
	spec["activeDeadlineSeconds"] = deadline
	podTemplate, _ := spec["template"].(map[string]any)
	podSpec, _ := podTemplate["spec"].(map[string]any)
	if podSpec == nil {
		return nil, false, errors.New("build-service tester: the Job template has no pod spec")
	}
	setBuildLabel(podTemplate, s.TokenLabel, req.Token)
	if current, ok := podSpec["activeDeadlineSeconds"].(float64); !ok || int64(current) > deadline {
		podSpec["activeDeadlineSeconds"] = deadline
	}
	test, err = testContainer(job)
	if err != nil {
		return nil, false, err
	}
	set := map[string]string{"RT_REF": req.Commit, "RT_RUN": req.Name}
	if _, ok := old["RT_STORE_KEY"]; ok {
		set["RT_STORE_KEY"] = req.Name
	}
	remote := map[string]bool{}
	for _, v := range s.remoteVars() {
		remote[v.name] = true
	}
	if req.Arch == BuildArchKata {
		args := []any{req.Ref, req.Commit, req.Base, req.Name, req.TargetsSHA256, fmt.Sprint(req.Part)}
		for _, label := range req.Labels {
			args = append(args, label)
		}
		test["args"] = args
		for _, v := range s.remoteVars() {
			set[v.name] = v.value
		}
	} else {
		set["RT_CMD"] = s.command(req)
	}
	env, _ = test["env"].([]any)
	kept := env[:0]
	for _, e := range env {
		entry, _ := e.(map[string]any)
		name, _ := entry["name"].(string)
		if req.Arch == BuildArchKata && name == "RT_CMD" {
			continue
		}
		// A native or Arm Job's command carries the remote execution settings, so its template
		// gives none of them.
		if req.Arch != BuildArchKata && remote[name] {
			continue
		}
		if v, ok := set[name]; ok {
			entry["value"] = strings.ReplaceAll(v, "$", "$$")
			delete(entry, "valueFrom")
			delete(set, name)
		}
		kept = append(kept, e)
	}
	for _, name := range []string{"RT_REF", "RT_RUN", "RT_CMD"} {
		if v, ok := set[name]; ok {
			kept = append(kept, map[string]any{"name": name, "value": strings.ReplaceAll(v, "$", "$$")})
		}
	}
	for _, v := range s.remoteVars() {
		if value, ok := set[v.name]; ok {
			kept = append(kept, map[string]any{"name": v.name, "value": strings.ReplaceAll(value, "$", "$$")})
		}
	}
	test["env"] = kept
	body, err := json.Marshal(job)
	return body, buildUsesOneShot(kept), err
}

func (s BuildSettings) jobTemplate(arch string) (json.RawMessage, string) {
	switch arch {
	case BuildArchArm:
		return s.ArmJob, "Arm"
	case BuildArchKata:
		return s.KataJob, "Kata"
	default:
		return s.NativeJob, "native"
	}
}

func setBuildLabel(object map[string]any, key, value string) {
	meta, _ := object["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		object["metadata"] = meta
	}
	labels, _ := meta["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
		meta["labels"] = labels
	}
	labels[key] = value
}

func testContainer(job map[string]any) (map[string]any, error) {
	spec, _ := job["spec"].(map[string]any)
	podTemplate, _ := spec["template"].(map[string]any)
	podSpec, _ := podTemplate["spec"].(map[string]any)
	containers, _ := podSpec["containers"].([]any)
	for _, c := range containers {
		if container, _ := c.(map[string]any); container["name"] == buildTestContainer {
			return container, nil
		}
	}
	return nil, fmt.Errorf("build-service tester: the Job template has no container %q", buildTestContainer)
}

func buildUsesOneShot(env []any) bool {
	for _, item := range env {
		entry, _ := item.(map[string]any)
		if entry["name"] == "RT_ONE_SHOT" && entry["value"] == "1" {
			return true
		}
	}
	return false
}

func replaceStrings(v any, r *strings.Replacer) any {
	switch v := v.(type) {
	case string:
		return r.Replace(v)
	case []any:
		for i := range v {
			v[i] = replaceStrings(v[i], r)
		}
		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[r.Replace(k)] = replaceStrings(e, r)
		}
		return out
	}
	return v
}
