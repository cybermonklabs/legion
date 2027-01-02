package mergebot

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestBuildJobRenderMakesEveryRunNameTheJobs: the route writes its run's name and ref into labels,
// annotations and the test container's env, and each becomes the dispatched Job's. The Job keeps
// the template's one-shot settings as they are: RT_ONE_SHOT, and RT_CLAIM_BUCKET and
// RT_CLAIM_PREFIX, which name where the test container claims its run.
func TestBuildJobRenderMakesEveryRunNameTheJobs(t *testing.T) {
	t.Parallel()
	template := strings.Replace(string(rigNativeJob), `"spec":{"initContainers"`, `"spec":{"activeDeadlineSeconds":10800,"initContainers"`, 1)
	template = strings.Replace(template, `{"name":"RT_CMD","value":"x"}`, `{"name":"RT_CMD","value":"x"},{"name":"RT_STORE_KEY","value":"store-key-of-the-template"},{"name":"RT_ONE_SHOT","value":"1"},{"name":"RT_CLAIM_BUCKET","value":"claim-bucket"},{"name":"RT_CLAIM_PREFIX","value":"claims/"}`, 1)
	s := BuildSettings{Namespace: "builds", TokenLabel: "example.invalid/run-token", Bucket: "bucket", Prefix: "out/legion/", NativeJob: json.RawMessage(template), Deadline: time.Hour,
		RemoteCache: "grpcs://cache.example.invalid", CacheCredentialHelper: "cache.example.invalid=/bin/cache-auth"}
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
		!strings.Contains(env["RT_CMD"], "MB_JOB='mbb-1-plan'") ||
		!strings.Contains(env["RT_CMD"], "MB_REMOTE_CACHE='grpcs://cache.example.invalid'") ||
		!strings.Contains(env["RT_CMD"], "MB_CACHE_CREDENTIAL_HELPER='cache.example.invalid=/bin/cache-auth'") {
		t.Fatalf("the test container's env %v", env)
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
	if kataEnv["MB_REMOTE_CACHE"] != "grpcs://cache.example.invalid" || kataEnv["MB_CACHE_CREDENTIAL_HELPER"] != "cache.example.invalid=/bin/cache-auth" {
		t.Fatalf("the Kata entrypoint did not receive the cache settings: %v", kataEnv)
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

// TestBuildJobWithoutRemoteCacheCarriesNoCache: settings that name no remote_cache are valid. A
// native Job built from them carries no MB_REMOTE_CACHE or MB_CACHE_CREDENTIAL_HELPER, and a Kata
// Job's fixed entrypoint gets both empty, also where the template's test container sets them. A
// credential helper with no remote_cache stays refused.
func TestBuildJobWithoutRemoteCacheCarriesNoCache(t *testing.T) {
	t.Parallel()
	template := json.RawMessage(strings.Replace(string(rigNativeJob), `{"name":"RT_CMD","value":"x"}`,
		`{"name":"RT_CMD","value":"x"},{"name":"MB_REMOTE_CACHE","value":"grpcs://template-cache.example.invalid"},{"name":"MB_CACHE_CREDENTIAL_HELPER","value":"template-cache.example.invalid=/bin/cache-auth"}`, 1))
	s := BuildSettings{Namespace: "builds", TokenLabel: "example.invalid/run-token", Bucket: "bucket", Prefix: "out/legion/",
		NativeJob: template, KataJob: template, Deadline: time.Hour}.WithDefaults()
	if err := s.Validate(); err != nil {
		t.Fatalf("settings with no remote_cache: %v, want valid", err)
	}
	commit := strings.Repeat("c", 40)
	for _, req := range []buildJobRequest{
		{Name: "mbb-1-plan", Token: "token", Role: BuildRolePlan, Arch: "amd64", Parts: 2, Commit: commit, Base: strings.Repeat("b", 40)},
		{Name: "mbb-kata-1a2b3c4d-2-k9x0qa-p5", Token: "token", Role: BuildRolePart, Part: 5, Arch: BuildArchKata, Commit: commit,
			Base: strings.Repeat("b", 40), Ref: "automation/merge-bot-build/x/2", TargetsSHA256: strings.Repeat("e", 64), Labels: []string{"//p:userns_test"}},
	} {
		raw, err := s.renderJob(req)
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
		empty := 0
		for _, e := range job.Spec.Template.Spec.Containers[0].Env {
			if e.Name == "MB_REMOTE_CACHE" || e.Name == "MB_CACHE_CREDENTIAL_HELPER" {
				if req.Arch != BuildArchKata || e.Value != "" {
					t.Fatalf("the %s Job's test container sets %s=%q, want none on a native Job and an empty value on a Kata Job", req.Arch, e.Name, e.Value)
				}
				empty++
			}
			for line := range strings.Lines(e.Value) {
				if strings.HasPrefix(line, "MB_REMOTE_CACHE=") || strings.HasPrefix(line, "MB_CACHE_CREDENTIAL_HELPER=") {
					t.Fatalf("the %s Job's %s sets %q, want no cache setting", req.Arch, e.Name, strings.TrimSpace(line))
				}
			}
		}
		if req.Arch == BuildArchKata && empty != 2 {
			t.Fatalf("the Kata Job's test container sets %d of MB_REMOTE_CACHE and MB_CACHE_CREDENTIAL_HELPER, want both, empty", empty)
		}
	}
	s.CacheCredentialHelper = "cache.example.invalid=/bin/cache-auth"
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "cache_credential_helper needs remote_cache") {
		t.Fatalf("a credential helper with no remote_cache: %v, want a refusal", err)
	}
}
