package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedRunRunnerInstallsThePinnedStandaloneSampler(t *testing.T) {
	t.Parallel()
	const render = `set -e
source cluster/cluster.sh
STATE=$1/state.json
printf '%s\n' "$2" >"$STATE"
render_manifest "$MANIFESTS/runner.yaml" NAMESPACE=loadtest RUN_ID=lt-20261229t000000-abcd \
  RUNNER_DEADLINE=1800 RUNNER_IMAGE=example/rig@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
  RUNNER_CPU=8 RUNNER_MEMORY=16Gi OMP_SESSION= \
  DSN_HOST=postgres DSN_PORT=5432 DSN_LOGIN_SECRET=loadtest-login DSN_SSLMODE=disable DSN_INSTANCE=postgres \
  OUTBOX_SAMPLER_IMAGE=example/sampler@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb \
  OUTBOX_SAMPLER_COMMIT=cccccccccccccccccccccccccccccccccccccccc
`
	for _, enabled := range []bool{false, true} {
		state := `{}`
		if enabled {
			state = `{"outbox_sampler":{"image":"example/sampler@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","commit":"cccccccccccccccccccccccccccccccccccccccc"}}`
		}
		body, err := exec.Command("bash", "-c", render, "render", t.TempDir(), state).CombinedOutput()
		if err != nil {
			t.Fatalf("render pinned sampler: %v: %s", err, body)
		}
		text := string(body)
		if strings.Contains(text, "outbox-sampler-install") != enabled || strings.Contains(text, "fsGroup: 10001") != enabled {
			t.Errorf("sampler install/access differs from explicit input (enabled %t): %s", enabled, text)
		}
		if enabled {
			for _, want := range []string{"image: example/sampler@sha256:" + strings.Repeat("b", 64), `args: [-expect-commit, "` + strings.Repeat("c", 40) + `", -install, /work/outbox-oldest-sampler]`, "mountPath: /work"} {
				if !strings.Contains(text, want) {
					t.Errorf("runner omits %q: %s", want, text)
				}
			}
		}
	}
}

func TestSharedRunProductProcessCaptureReadsActualServingProcess(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	digest := "sha256:" + strings.Repeat("d", 64)
	image := "example/product@" + digest
	type podFixture struct {
		name         string
		exe          string
		environ      *string
		healthCommit string
		containerID  string
		uid          string
	}
	mkPod := func(name, env string, hasEnv bool) podFixture {
		p := podFixture{name: name, exe: "/usr/local/bin/envoy-dispatch", healthCommit: commit, containerID: "containerd://" + name, uid: "uid-" + name}
		if hasEnv {
			p.environ = new(env)
		}
		return p
	}
	const harness = `set -e
source cluster/cluster.sh
CASE_DIR=$1
EXPECTED_IMAGE=$2
EXPECTED_COMMIT=$3
state() {
  case "$1" in
    .images.dispatch) printf '%s\n' "$EXPECTED_IMAGE" ;;
    .dispatch_commit) printf '%s\n' "$EXPECTED_COMMIT" ;;
    *) return 1 ;;
  esac
}
replay_dispatch_pods() {
  cat "$CASE_DIR/pods.txt"
}
kube_read() {
  if [ "$1" = get ] && [ "$2" = pod ]; then
    cat "$CASE_DIR/$3/pod.json"
  elif [ "$1" = exec ] && [ "$6" = curl ]; then
    cat "$CASE_DIR/$2/healthz.json"
  elif [ "$1" = exec ] && [ "$6" = sh ]; then
    local script=$8
    script=${script//\/proc\/1\/exe/"$CASE_DIR/$2/exe"}
    script=${script//\/proc\/1\/environ/"$CASE_DIR/$2/environ"}
    script=${script//\/proc\/\$1\/stat/"$CASE_DIR/$2/stat"}
    script=${script//\/proc\/sys\/kernel\/random\/boot_id/"$CASE_DIR/$2/boot"}
    sh -ec "$script" sh "${@:10}"
  else
    return 1
  fi
}
replay_outbox_product_processes
`
	for _, c := range []struct {
		name    string
		pods    []podFixture
		wantOK  bool
		wantEnv map[string]*string
	}{
		{name: "unset", pods: []podFixture{mkPod("dispatch-1", "PATH=/usr/bin\x00", true)}, wantOK: true, wantEnv: map[string]*string{"ENVOY_SESSION_LIVE_WINDOW": nil, "ENVOY_SESSION_GONE_HORIZON": nil}},
		{name: "empty", pods: []podFixture{mkPod("dispatch-1", "ENVOY_SESSION_LIVE_WINDOW=\x00", true)}, wantOK: true, wantEnv: map[string]*string{"ENVOY_SESSION_LIVE_WINDOW": new(""), "ENVOY_SESSION_GONE_HORIZON": nil}},
		{name: "set", pods: []podFixture{mkPod("dispatch-1", "ENVOY_SESSION_LIVE_WINDOW=30m\x00ENVOY_SESSION_GONE_HORIZON=3h\x00", true)}, wantOK: true, wantEnv: map[string]*string{"ENVOY_SESSION_LIVE_WINDOW": new("30m"), "ENVOY_SESSION_GONE_HORIZON": new("3h")}},
		{name: "two-agreeing-pods", pods: []podFixture{mkPod("dispatch-1", "ENVOY_SESSION_LIVE_WINDOW=30m\x00ENVOY_SESSION_GONE_HORIZON=3h\x00", true), mkPod("dispatch-2", "ENVOY_SESSION_LIVE_WINDOW=30m\x00ENVOY_SESSION_GONE_HORIZON=3h\x00", true)}, wantOK: true, wantEnv: map[string]*string{"ENVOY_SESSION_LIVE_WINDOW": new("30m"), "ENVOY_SESSION_GONE_HORIZON": new("3h")}},
		{name: "divergent-pods", pods: []podFixture{mkPod("dispatch-1", "ENVOY_SESSION_LIVE_WINDOW=30m\x00ENVOY_SESSION_GONE_HORIZON=3h\x00", true), mkPod("dispatch-2", "ENVOY_SESSION_LIVE_WINDOW=1h\x00", true)}},
		{name: "missing-environ", pods: []podFixture{mkPod("dispatch-1", "", false)}},
		{name: "wrong-healthz-commit", pods: []podFixture{{name: "dispatch-1", exe: "/usr/local/bin/envoy-dispatch", environ: new("PATH=/usr/bin\x00"), healthCommit: strings.Repeat("b", 40), containerID: "containerd://dispatch-1", uid: "uid-dispatch-1"}}},
		{name: "wrong-exe", pods: []podFixture{{name: "dispatch-1", exe: "/usr/local/bin/other", environ: new("PATH=/usr/bin\x00"), healthCommit: commit, containerID: "containerd://dispatch-1", uid: "uid-dispatch-1"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			var names []string
			for _, p := range c.pods {
				names = append(names, p.name)
				pdir := filepath.Join(dir, p.name)
				if err := os.MkdirAll(pdir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(p.exe, filepath.Join(pdir, "exe")); err != nil {
					t.Fatal(err)
				}
				if p.environ != nil {
					if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte(*p.environ), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte("1 (product) S "+strings.Repeat("0 ", 18)+"100 0\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pdir, "boot"), []byte("boot-id\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				podJSON := `{"metadata":{"uid":"` + p.uid + `"},"spec":{"nodeName":"node-1","containers":[{"name":"envoy-dispatch","image":"` + image + `"}]},"status":{"conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"name":"envoy-dispatch","ready":true,"containerID":"` + p.containerID + `","imageID":"docker-pullable://` + image + `","state":{"running":{"startedAt":"2026-12-01T11:58:00Z"}}}],"initContainerStatuses":[{"name":"nats-shaper","ready":true,"containerID":"containerd://shaper"}]}}`
				if err := os.WriteFile(filepath.Join(pdir, "pod.json"), []byte(podJSON), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pdir, "healthz.json"), []byte(`{"commit":"`+p.healthCommit+`"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "pods.txt"), []byte(strings.Join(names, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			body, err := exec.Command("bash", "-c", harness, "capture", dir, image, commit).CombinedOutput()
			if (err == nil) != c.wantOK {
				t.Fatalf("case %s: err=%v, wantOK=%t, output=%s", c.name, err, c.wantOK, body)
			}
			if !c.wantOK && !strings.Contains(string(body), "outbox process capture: pod ") {
				t.Fatalf("capture refusal has no pod/check: %s", body)
			}
			if !c.wantOK {
				return
			}
			var got []outboxProductProcess
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("case %s: unmarshal %q: %v", c.name, body, err)
			}
			if len(got) != len(c.pods) {
				t.Fatalf("case %s: got %d processes, want %d", c.name, len(got), len(c.pods))
			}
			for _, proc := range got {
				if !outboxEnvironmentEqual(proc.Environment, c.wantEnv) {
					t.Fatalf("case %s: pod %s env = %+v, want %+v", c.name, proc.Pod, proc.Environment, c.wantEnv)
				}
				if proc.ProcessStart != "100" || proc.BootID != "boot-id" || proc.Node != "node-1" || proc.StartedAt.IsZero() || proc.ShaperContainerID == "" || proc.ShaperProcessStart != "100" || proc.Clock == nil {
					t.Fatalf("process clock/identity evidence is incomplete: %+v", proc)
				}
			}
		})
	}
}
