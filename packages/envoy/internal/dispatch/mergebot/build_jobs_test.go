package mergebot

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/json/jsontext"
	"encoding/pem"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testRemoteHost     = "build.example.invalid"
	testRemoteExecutor = "grpcs://" + testRemoteHost + ":443"
	testRemoteInstance = "rocq/legion-ci"
	testRemoteAudience = "https://" + testRemoteHost
)

var testRemoteImage = "docker://registry.example.invalid/ci-images/ci-runner-tests@sha256:" + strings.Repeat("a", 64)

func testBuildCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "build service fixture"},
		NotBefore: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func withRemoteExecution(t *testing.T, s BuildSettings, running int) BuildSettings {
	t.Helper()
	s.RemoteExecutor, s.RemoteInstanceName, s.RemoteAudience = testRemoteExecutor, testRemoteInstance, testRemoteAudience
	s.RemoteCA, s.RemoteExecImage, s.MaxRunningParts = testBuildCA(t), testRemoteImage, running
	return s
}

// TestBuildJobRenderMakesEveryRunNameTheJobs: the route writes its run's name and ref into labels,
// annotations and the test container's env, and each becomes the dispatched Job's. The Job keeps
// the template's one-shot settings as they are: RT_ONE_SHOT, and RT_CLAIM_BUCKET and
// RT_CLAIM_PREFIX, which name where the test container claims its run.
func TestBuildJobRenderMakesEveryRunNameTheJobs(t *testing.T) {
	t.Parallel()
	template := strings.Replace(string(rigNativeJob), `"spec":{"initContainers"`, `"spec":{"activeDeadlineSeconds":10800,"initContainers"`, 1)
	template = strings.Replace(template, `{"name":"RT_CMD","value":"x"}`, `{"name":"RT_CMD","value":"x"},{"name":"RT_STORE_KEY","value":"store-key-of-the-template"},{"name":"RT_ONE_SHOT","value":"1"},{"name":"RT_CLAIM_BUCKET","value":"claim-bucket"},{"name":"RT_CLAIM_PREFIX","value":"claims/"}`, 1)
	template = strings.Replace(template, `{"name":"RT_CMD","value":"x"}`, `{"name":"RT_CMD","value":"x"},{"name":"MB_REMOTE_EXECUTOR","value":"grpcs://template.example.invalid:443"}`, 1)
	s := withRemoteExecution(t, BuildSettings{Namespace: "builds", TokenLabel: "example.invalid/run-token", Bucket: "bucket", Prefix: "out/legion/",
		NativeJob: json.RawMessage(template), Deadline: time.Hour}, 2)
	commit := strings.Repeat("c", 40)
	raw, err := s.renderJob(buildJobRequest{Name: "mbb-1-plan", Token: "token", Role: BuildRolePlan, Arch: "amd64", Parts: 2, Commit: commit, Base: strings.Repeat("b", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if err := buildJobsAdmission(raw); err != nil {
		t.Fatalf("the manager's admission refuses the Job: %v", err)
	}
	text := string(raw)
	if strings.Contains(text, "legion-rt-template-run") || strings.Contains(text, strings.Repeat("f", 40)) {
		t.Fatalf("the Job keeps the template's run or ref: %s", text)
	}
	var job struct {
		Metadata struct {
			Name         string            `json:"name"`
			GenerateName string            `json:"generateName"`
			Namespace    string            `json:"namespace"`
			Labels       map[string]string `json:"labels"`
			Annotations  map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			ActiveDeadlineSeconds int64 `json:"activeDeadlineSeconds"`
			Template              struct {
				Metadata struct {
					Labels map[string]string `json:"labels"`
				} `json:"metadata"`
				Spec struct {
					ActiveDeadlineSeconds int64 `json:"activeDeadlineSeconds"`
					Containers            []struct {
						Name string
						Env  []struct{ Name, Value string } `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	m := job.Metadata
	if m.Name != "" || m.GenerateName != "mbb-1-plan-" || job.Spec.Template.Spec.ActiveDeadlineSeconds != 3600 || m.Namespace != "builds" || m.Labels["legion-remote-test/run"] != "mbb-1-plan" || m.Labels["example.invalid/run-token"] != "token" ||
		m.Annotations["theorem.dev/run"] != "mbb-1-plan" || job.Spec.ActiveDeadlineSeconds != 3600 || job.Spec.Template.Metadata.Labels["legion-remote-test/run"] != "mbb-1-plan" {
		t.Fatalf("metadata %+v, deadline %d", m, job.Spec.ActiveDeadlineSeconds)
	}
	if token := job.Spec.Template.Metadata.Labels["example.invalid/run-token"]; token != "token" {
		t.Fatalf("pod template token = %q, want token", token)
	}
	env := map[string]string{}
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["RT_REF"] != commit || env["RT_RUN"] != "mbb-1-plan" || env["RT_STORE_KEY"] != "mbb-1-plan" || env["RT_ONE_SHOT"] != "1" ||
		env["RT_CLAIM_BUCKET"] != "claim-bucket" || env["RT_CLAIM_PREFIX"] != "claims/" ||
		!strings.Contains(env["RT_CMD"], "MB_ROLE='plan'") || !strings.Contains(env["RT_CMD"], "MB_PREFIX='out/legion/'") ||
		!strings.Contains(env["RT_CMD"], "MB_JOB='mbb-1-plan'") {
		t.Fatalf("the test container's env %v", env)
	}
	for _, want := range []string{"MB_REMOTE_EXECUTOR='" + testRemoteExecutor + "'\n", "MB_REMOTE_INSTANCE_NAME='" + testRemoteInstance + "'\n",
		"MB_REMOTE_AUDIENCE='" + testRemoteAudience + "'\n", "MB_REMOTE_CA='" + s.RemoteCA + "'\n", "MB_REMOTE_EXEC_IMAGE='" + testRemoteImage + "'\n"} {
		if !strings.Contains(env["RT_CMD"], want) {
			t.Errorf("the command does not set %q", strings.TrimSpace(want))
		}
	}
	for name := range env {
		if strings.HasPrefix(name, "MB_REMOTE_") {
			t.Errorf("the native Job's test container sets %s=%q, want the command alone to carry the remote execution settings", name, env[name])
		}
	}
	if strings.Contains(text, "remote_upload") {
		t.Fatal("the plan Job names a remote_upload flag; the build service refuses a client's action-cache write")
	}
	kata := strings.Replace(string(rigNativeJob), `{"name":"RT_CMD","value":"x"}`, `{"name":"RT_CMD","value":"from-template"},{"name":"RT_STORE_KEY","value":"store-key"}`, 1)
	s.KataJob = json.RawMessage(kata)
	kataRaw, err := s.renderJob(buildJobRequest{Name: "mbb-kata-1a2b3c4d-2-k9x0qa-p5", Token: "token", Role: BuildRolePart, Part: 5, Arch: BuildArchKata,
		Commit: commit, Base: strings.Repeat("b", 40), Ref: "automation/merge-bot-build/x/2", TargetsSHA256: strings.Repeat("e", 64),
		Labels: []string{"//p:userns_test", "//q:userns_test"}})
	if err != nil {
		t.Fatal(err)
	}
	var kataJob struct {
		Metadata struct {
			GenerateName string `json:"generateName"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name string
						Args []string                       `json:"args"`
						Env  []struct{ Name, Value string } `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(kataRaw, &kataJob); err != nil {
		t.Fatal(err)
	}
	container := kataJob.Spec.Template.Spec.Containers[0]
	wantArgs := []string{"automation/merge-bot-build/x/2", commit, strings.Repeat("b", 40), "mbb-kata-1a2b3c4d-2-k9x0qa-p5",
		strings.Repeat("e", 64), "5", "//p:userns_test", "//q:userns_test"}
	if !slices.Equal(container.Args, wantArgs) {
		t.Fatalf("the Kata container's args are %q, want %q", container.Args, wantArgs)
	}
	kataEnv := map[string]string{}
	for _, e := range container.Env {
		kataEnv[e.Name] = e.Value
	}
	if _, ok := kataEnv["RT_CMD"]; ok {
		t.Fatalf("the Kata Job carries a command of Dispatch's: %v", kataEnv)
	}
	if kataEnv["RT_RUN"] != "mbb-kata-1a2b3c4d-2-k9x0qa-p5" || kataEnv["RT_REF"] != commit || kataEnv["RT_STORE_KEY"] != "mbb-kata-1a2b3c4d-2-k9x0qa-p5" {
		t.Fatalf("the Kata container's env is %v", kataEnv)
	}
	if kataEnv["MB_REMOTE_EXECUTOR"] != testRemoteExecutor || kataEnv["MB_REMOTE_INSTANCE_NAME"] != testRemoteInstance ||
		kataEnv["MB_REMOTE_AUDIENCE"] != testRemoteAudience || kataEnv["MB_REMOTE_CA"] != s.RemoteCA || kataEnv["MB_REMOTE_EXEC_IMAGE"] != testRemoteImage {
		t.Fatalf("the Kata entrypoint did not receive the remote execution settings: %v", kataEnv)
	}
	if strings.Contains(string(kataRaw), "remote_upload") {
		t.Fatal("the Kata Job names a remote_upload flag")
	}
	if kataJob.Metadata.GenerateName != "mbb-kata-1a2b3c4d-2-k9x0qa-p5-" {
		t.Fatalf("the Kata Job's generateName is %q", kataJob.Metadata.GenerateName)
	}
	s.Deadline = 4 * time.Hour
	raw, err = s.renderJob(buildJobRequest{Name: "mbb-1-plan", Token: "token", Role: BuildRolePlan, Arch: "amd64", Parts: 2, Commit: commit, Base: strings.Repeat("b", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if err := buildJobsAdmission(raw); err != nil || !strings.Contains(string(raw), `"activeDeadlineSeconds":10800`) || !strings.Contains(string(raw), `"activeDeadlineSeconds":14400`) {
		t.Fatalf("a 4-hour deadline: admission %v, Job %s", err, raw)
	}
}

// TestBuildJobCarriesEveryOtherMemberOfTheTemplate: a Job differs from the deployment's template in
// the members that Dispatch sets, the template's run and ref, and the three members of metadata that
// belong to the API server. Every other member, known to Dispatch or not, is as the deployment wrote it.
func TestBuildJobCarriesEveryOtherMemberOfTheTemplate(t *testing.T) {
	t.Parallel()
	s := BuildSettings{Namespace: "builds", TokenLabel: "example.invalid/run-token", Bucket: "bucket", Prefix: "out/legion/", Deadline: time.Hour,
		NativeJob: json.RawMessage(`{"apiVersion":"batch/v1","kind":"Job","x-job":{"a":[1,null,true,"template-run"]},
"metadata":{"name":"template-run","uid":"u","resourceVersion":"7","generateName":"g-","namespace":"other","finalizers":["example.invalid/keep"],
"labels":{"team":"builds","run":"template-run"},"annotations":{"example.invalid/template-run":"template-ref"}},
"spec":{"activeDeadlineSeconds":9,"backoffLimit":0,"suspend":true,"template":{"x-template":{"b":"kept"},
"metadata":{"name":"pod","annotations":{"run":"template-run"}},
"spec":{"activeDeadlineSeconds":20,"serviceAccountName":"builder","initContainers":[{"name":"test","env":[{"name":"RT_CMD","value":"x"}]}],
"volumes":[{"name":"scratch","emptyDir":{"sizeLimit":"8Gi"}}],"containers":[
{"name":"side","image":"side:1","args":["template-run"],"env":[{"name":"RT_CMD","value":"x"}]},
{"name":"test","image":"test:1","command":["/run"],"args":["given"],"resources":{"limits":{"cpu":"4"}},"securityContext":{"runAsUser":10001},"env":[
{"name":"RT_RUN","value":"template-run"},{"name":"RT_REF","value":"template-ref","x-env":7},
{"name":"RT_CMD","valueFrom":{"fieldRef":{"fieldPath":"metadata.name"}}},
{"name":"EMPTY","value":""},{"name":"NODE","valueFrom":{"fieldRef":{"fieldPath":"spec.nodeName"}}}]}]}}}}`)}
	req := buildJobRequest{Name: "mbb-1-plan", Token: "token", Role: BuildRolePlan, Arch: BuildArchNative, Parts: 2, Commit: "commit", Base: "base"}
	command, err := jsontext.AppendQuote(nil, strings.ReplaceAll(s.command(req), "$", "$$"))
	if err != nil {
		t.Fatal(err)
	}
	want := jsontext.Value(`{"apiVersion":"batch/v1","kind":"Job","x-job":{"a":[1,null,true,"mbb-1-plan"]},
"metadata":{"generateName":"mbb-1-plan-","namespace":"builds","finalizers":["example.invalid/keep"],
"labels":{"team":"builds","run":"mbb-1-plan","example.invalid/run-token":"token"},"annotations":{"example.invalid/mbb-1-plan":"commit"}},
"spec":{"activeDeadlineSeconds":3600,"backoffLimit":0,"suspend":true,"template":{"x-template":{"b":"kept"},
"metadata":{"name":"pod","annotations":{"run":"mbb-1-plan"},"labels":{"example.invalid/run-token":"token"}},
"spec":{"activeDeadlineSeconds":20,"serviceAccountName":"builder","initContainers":[{"name":"test","env":[{"name":"RT_CMD","value":"x"}]}],
"volumes":[{"name":"scratch","emptyDir":{"sizeLimit":"8Gi"}}],"containers":[
{"name":"side","image":"side:1","args":["mbb-1-plan"],"env":[{"name":"RT_CMD","value":"x"}]},
{"name":"test","image":"test:1","command":["/run"],"args":["given"],"resources":{"limits":{"cpu":"4"}},"securityContext":{"runAsUser":10001},"env":[
{"name":"RT_RUN","value":"mbb-1-plan"},{"name":"RT_REF","value":"commit","x-env":7},
{"name":"RT_CMD","value":` + string(command) + `},
{"name":"EMPTY","value":""},{"name":"NODE","valueFrom":{"fieldRef":{"fieldPath":"spec.nodeName"}}}]}]}}}}`)
	raw, err := s.renderJob(req)
	if err != nil {
		t.Fatal(err)
	}
	got := jsontext.Value(raw)
	if err := errors.Join(got.Canonicalize(), want.Canonicalize()); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("the Job is\n%s\nwant\n%s", got, want)
	}
}

// TestARefusedJobTemplateSaysWhereItsFaultIs: the refusal names the place of the fault in the
// deployment's template and never the value there.
func TestARefusedJobTemplateSaysWhereItsFaultIs(t *testing.T) {
	t.Parallel()
	for template, want := range map[string]string{
		`{"metadata":{"labels":{"team":70707}}}`: `has a value of a wrong type or form at "/metadata/labels/team"`,
		`{"spec":{"template":{"spec":{"containers":[{"name":"side"},{"name":"test","env":[{"name":"RT_RUN"},{"name":"A","value":70707}]}]}}}}`: `has a value of a wrong type or form at "/spec/template/spec/containers/1/env/1/value"`,
		`{"spec":{"backoffLimit":0,"backoffLimit":70707}}`: `gives the member "/spec/backoffLimit" twice`,
		`[70707]`:             `is not a JSON object`,
		`{"spec":{"x":70707,`: `is not valid JSON at byte 19`,
	} {
		_, err := BuildSettings{NativeJob: json.RawMessage(template)}.renderJob(buildJobRequest{Name: "mbb-1-plan", Arch: BuildArchNative})
		if err == nil || !strings.HasSuffix(err.Error(), "the Job template "+want) {
			t.Errorf("the template %s: %v, want the refusal to end with %q", template, err, want)
		}
	}
}

// TestBuildJobWithoutRemoteExecutionCarriesNone: settings with no remote execution are valid. A
// native Job built from them carries no MB_REMOTE_* value, in its command or in its test
// container, also where the template sets one, and a Kata Job's fixed entrypoint gets each empty.
// With remote execution, a native Job's command carries the settings' values and its test
// container none, and a Kata Job's gets the settings' values, not the template's.
// max_running_parts with no remote execution stays refused.
func TestBuildJobWithoutRemoteExecutionCarriesNone(t *testing.T) {
	t.Parallel()
	names := []string{"MB_REMOTE_EXECUTOR", "MB_REMOTE_INSTANCE_NAME", "MB_REMOTE_AUDIENCE", "MB_REMOTE_CA", "MB_REMOTE_EXEC_IMAGE"}
	env := `{"name":"RT_CMD","value":"x"}`
	for _, name := range names {
		env += `,{"name":"` + name + `","value":"from-template"}`
	}
	template := json.RawMessage(strings.Replace(string(rigNativeJob), `{"name":"RT_CMD","value":"x"}`, env, 1))
	s := BuildSettings{Namespace: "builds", TokenLabel: "example.invalid/run-token", Bucket: "bucket", Prefix: "out/legion/",
		NativeJob: template, KataJob: template, Deadline: time.Hour}.WithDefaults()
	if err := s.Validate(); err != nil {
		t.Fatalf("settings with no remote execution: %v, want valid", err)
	}
	remote := withRemoteExecution(t, s, 2)
	if err := remote.Validate(); err != nil {
		t.Fatalf("settings with remote execution: %v, want valid", err)
	}
	want := map[string]string{"MB_REMOTE_EXECUTOR": testRemoteExecutor, "MB_REMOTE_INSTANCE_NAME": testRemoteInstance,
		"MB_REMOTE_AUDIENCE": testRemoteAudience, "MB_REMOTE_CA": remote.RemoteCA, "MB_REMOTE_EXEC_IMAGE": testRemoteImage}
	commit := strings.Repeat("c", 40)
	for _, settings := range []BuildSettings{s, remote} {
		withRemote := settings.RemoteExecutor != ""
		for _, req := range []buildJobRequest{
			{Name: "mbb-1-plan", Token: "token", Role: BuildRolePlan, Arch: "amd64", Parts: 2, Commit: commit, Base: strings.Repeat("b", 40)},
			{Name: "mbb-kata-1a2b3c4d-2-k9x0qa-p5", Token: "token", Role: BuildRolePart, Part: 5, Arch: BuildArchKata, Commit: commit,
				Base: strings.Repeat("b", 40), Ref: "automation/merge-bot-build/x/2", TargetsSHA256: strings.Repeat("e", 64), Labels: []string{"//p:userns_test"}},
		} {
			raw, err := settings.renderJob(req)
			if err != nil {
				t.Fatal(err)
			}
			var job struct {
				Spec struct {
					Template struct {
						Spec struct {
							Containers []struct {
								Env []struct{ Name, Value string } `json:"env"`
							} `json:"containers"`
						} `json:"spec"`
					} `json:"template"`
				} `json:"spec"`
			}
			if err := json.Unmarshal(raw, &job); err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			var command string
			for _, e := range job.Spec.Template.Spec.Containers[0].Env {
				if slices.Contains(names, e.Name) {
					if _, twice := got[e.Name]; twice {
						t.Fatalf("the %s Job's test container sets %s twice", req.Arch, e.Name)
					}
					got[e.Name] = e.Value
				}
				if e.Name == "RT_CMD" {
					command = e.Value
				}
			}
			switch {
			case req.Arch != BuildArchKata && len(got) != 0:
				t.Fatalf("the %s Job's test container sets %v, want none of %v", req.Arch, got, names)
			case req.Arch == BuildArchKata && len(got) != len(names):
				t.Fatalf("the Kata Job's test container sets %v, want each of %v", got, names)
			}
			for _, name := range names {
				value, line := "", name+"="+shellQuote(want[name])+"\n"
				if withRemote {
					value = want[name]
				}
				if req.Arch == BuildArchKata && got[name] != value {
					t.Errorf("the Kata Job's test container sets %s=%q, want %q", name, got[name], value)
				}
				if req.Arch != BuildArchKata && strings.Contains(command, line) != withRemote {
					t.Errorf("with remote execution %t, the %s Job's command has %q: %t", withRemote, req.Arch, strings.TrimSpace(line), !withRemote)
				}
			}
			for line := range strings.Lines(command) {
				if !withRemote && strings.HasPrefix(line, "MB_REMOTE_") {
					t.Fatalf("the %s Job's command sets %q, want no remote execution setting", req.Arch, strings.TrimSpace(line))
				}
			}
		}
	}
	s.MaxRunningParts = 2
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "max_running_parts needs remote execution") {
		t.Fatalf("max_running_parts with no remote execution: %v, want a refusal", err)
	}
}
