package main

import (
	"os/exec"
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
