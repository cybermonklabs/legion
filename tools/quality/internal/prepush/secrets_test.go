package prepush

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// fakeBroker is a broker client that hands each secret it is asked for a sentinel and execs the
// command after --, as agent-secrets does: `<broker> NAME... -- <command>`.
func fakeBroker(t *testing.T, sentinel string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nwhile [ \"$1\" != -- ]; do export \"$1=" + sentinel + "\"; shift; done\nshift\n" +
		"[ -n \"$AGENT_SECRETS_URL\" ] || { echo 'the broker client got no AGENT_SECRETS_URL' >&2; exit 9; }\nexec \"$@\"\n"
	path := filepath.Join(dir, "agent-secrets")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPrivateTermsReachOnlyPrivateStep(t *testing.T) {
	const sentinel = "sentinel-term-4e1f"
	// An accidental value in this process's own environment reaches no step.
	t.Setenv("PRIVATE_NAME_TERMS", "leaked-parent-value")
	workflow := routerWorkflow + `  lint:
    needs: changes
    uses: ./.github/workflows/lint.yaml
    secrets:
      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
`
	lint := `on:
  workflow_call:
    secrets:
      PRIVATE_NAME_TERMS:
        required: false
jobs:
  lint:
    runs-on: x
    steps:
      # prepush: prepare
      - name: Install
        run: test -z "${PRIVATE_NAME_TERMS:-}" && test -z "${AGENT_SECRETS_URL:-}"
      # prepush: check
      - name: Dependency code
        run: test -z "${PRIVATE_NAME_TERMS:-}"
  private-names:
    runs-on: x
    steps:
      # prepush: check
      - name: Private names
        env:
          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
        run: |
          test "$(printf %s "$PRIVATE_NAME_TERMS" | sha256sum | cut -d' ' -f1)" = "` + digestOf(sentinel) + `"
          test -z "${AGENT_SECRETS_URL:-}"
      # prepush: check
      - name: Sibling
        run: test -z "${PRIVATE_NAME_TERMS:-}"
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow, ".github/workflows/lint.yaml": lint})
	secrets := BrokerSecrets(fakeBroker(t, sentinel), []string{"AGENT_SECRETS_URL=https://broker.example.invalid"})
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, c *run.Contexts) {
		o.Secret = secrets
		c.Secrets = map[string]string{"PRIVATE_NAME_TERMS": ""}
	})
	for _, name := range []string{"Install", "Dependency code", "Private names", "Sibling"} {
		if r := result(t, res, name); r.Status != run.StepPassed {
			t.Errorf("%s is %+v", name, r)
		}
	}
	for _, r := range res.Steps {
		if strings.Contains(r.Command, sentinel) {
			t.Fatalf("%s's recorded command holds the secret", r.Name)
		}
	}
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
	// Without a broker the private step is incomplete, never run with an empty list.
	res = executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, nil)
	if r := result(t, res, "Private names"); r.Status != run.StepIncomplete || !strings.Contains(r.Reason, "PRIVATE_NAME_TERMS") {
		t.Fatalf("with no broker the private step is %+v", r)
	}
}

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// A broker that refuses the secret leaves the step incomplete, with the broker's own words: the
// check never ran, so its exit is no verdict.
func TestRefusedSecretIsIncompleteNotFailed(t *testing.T) {
	dir := t.TempDir()
	refusing := filepath.Join(dir, "agent-secrets")
	if err := os.WriteFile(refusing, []byte("#!/bin/sh\necho 'agent-secrets: no agent secret has this name (UNKNOWN_SECRET)' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	workflow := routerWorkflow + `  private-names:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Private names
        env:
          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
        run: test -n "$PRIVATE_NAME_TERMS"
`
	root, plan := fixture(t, map[string]string{".github/workflows/ci.yaml": workflow})
	res := executeWith(t, root, plan, map[string]string{"fast": "true", "slow": "false"}, func(o *run.ExecOptions, c *run.Contexts) {
		o.Secret = BrokerSecrets(refusing, []string{"AGENT_SECRETS_URL=https://broker.example.invalid"})
		c.Secrets = map[string]string{"PRIVATE_NAME_TERMS": ""}
	})
	if r := result(t, res, "Private names"); r.Status != run.StepIncomplete || !strings.Contains(r.Reason, "UNKNOWN_SECRET") {
		t.Fatalf("with a refusing broker the step is %+v, want incomplete with the broker's refusal", r)
	}
}

// A broker client on PATH that is a mise shim resolves through mise, which reads the person's
// HOME; a step runs under the run's own HOME, where the shim names no tool. The command hands the
// steps the real client mise names instead.
func TestBrokerClientResolvesAMiseShim(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "installs", "agent-secrets")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mise := filepath.Join(dir, "bin", "mise")
	if err := os.MkdirAll(filepath.Dir(mise), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mise, []byte("#!/bin/sh\n[ \"$1 $2\" = \"which agent-secrets\" ] && { echo "+real+"; exit 0; }\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "shims", "agent-secrets")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mise, shim); err != nil {
		t.Fatal(err)
	}
	if got, err := brokerClient(context.Background(), shim); err != nil || got != real {
		t.Fatalf("brokerClient(the shim) = %q, %v; want %q", got, err, real)
	}
	// A client that is no shim is itself.
	if got, err := brokerClient(context.Background(), real); err != nil || got != real {
		t.Fatalf("brokerClient(the binary) = %q, %v", got, err)
	}
}
