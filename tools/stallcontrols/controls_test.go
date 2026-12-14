package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const engineReplay = "TestStallNoticeAgreesWithTheModel"

func event(t *testing.T, fields map[string]string) string {
	t.Helper()
	if _, named := fields["Test"]; !named {
		fields["Test"] = engineReplay
	}
	line, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + "\n"
}

func TestANamedModelStateIsCaught(t *testing.T) {
	t.Parallel()
	output := event(t, map[string]string{"Action": "output", "Output": "trace_0.itf.json state 8: model notice differs from code\n"}) +
		event(t, map[string]string{"Action": "fail"})
	states, err := caught(engineReplay, 1, output)
	if want := []string{engineReplay + ": trace_0.itf.json state 8: model notice differs from code"}; err != nil || !slices.Equal(states, want) {
		t.Fatalf("caught %v, %v; want %v", states, err, want)
	}
}

func TestASubtestPathNamesTheEngineTrace(t *testing.T) {
	t.Parallel()
	trace := engineReplay + "/stall_notice_conformance/traces/0x6565/trace_0.itf.json"
	output := event(t, map[string]string{"Action": "output", "Test": trace, "Output": "state 8 (applyRead): notice differs\n"}) +
		event(t, map[string]string{"Action": "fail", "Test": trace})
	states, err := caught(engineReplay, 1, output)
	if want := []string{trace + ": state 8 (applyRead): notice differs"}; err != nil || !slices.Equal(states, want) {
		t.Fatalf("caught %v, %v; want %v", states, err, want)
	}
}

func TestAMissingPrerequisiteIsNoCaughtFault(t *testing.T) {
	t.Parallel()
	output := event(t, map[string]string{"Action": "output", "Output": "model replay unavailable: pinned quint not on PATH\n"}) +
		event(t, map[string]string{"Action": "fail"})
	if _, err := caught(engineReplay, 1, output); err == nil || !strings.Contains(err.Error(), "numbered model state") {
		t.Fatalf("a missing prerequisite gave %v, want NORESULT with no numbered model state", err)
	}
}

func TestACompileFailureIsNoCaughtFault(t *testing.T) {
	t.Parallel()
	output := `{"Action":"fail","Package":"workflow","Output":"build failed"}` + "\n"
	if _, err := caught(engineReplay, 1, output); err == nil || !strings.Contains(err.Error(), "named test did not fail") {
		t.Fatalf("a compile failure gave %v, want NORESULT naming a test that did not fail", err)
	}
}

func TestATraceLoadingLogIsNoCounterexample(t *testing.T) {
	t.Parallel()
	output := event(t, map[string]string{"Action": "output", "Output": "read trace_0.itf.json: 101 states\n"}) +
		event(t, map[string]string{"Action": "fail"})
	if _, err := caught(engineReplay, 1, output); err == nil || !strings.Contains(err.Error(), "numbered model state") {
		t.Fatalf("a trace's state count gave %v, want NORESULT with no numbered model state", err)
	}
}

func TestAPassingMutantIsMissed(t *testing.T) {
	t.Parallel()
	if _, err := caught(engineReplay, 0, event(t, map[string]string{"Action": "pass"})); err == nil || !strings.Contains(err.Error(), "MISSED") {
		t.Fatalf("a passing mutant gave %v, want MISSED", err)
	}
}

func TestATimeoutIsNoCaughtFault(t *testing.T) {
	t.Parallel()
	output := event(t, map[string]string{"Action": "output", "Output": "trace_0.itf.json state 8: model notice differs from code\n"})
	status, detail := verdict(engineReplay, -1, output, true)
	if status != "FAIL" || !slices.Equal(detail, []string{"NORESULT: Go test timed out"}) {
		t.Fatalf("a timed-out replay gave %s %v, want FAIL NORESULT: Go test timed out", status, detail)
	}
}

func TestPolicyBodyReplacementKeepsTheAPIAndTheNextFunction(t *testing.T) {
	t.Parallel()
	source := "func (e *Engine) rule(newArgument int) bool {\n\tif true {\n\t\treturn true\n\t}\n\treturn false\n}\nfunc other() bool { return true }\n"
	changed, err := withBody(source, "rule", "\n\treturn false\n")
	if want := "func (e *Engine) rule(newArgument int) bool {\n\treturn false\n}\nfunc other() bool { return true }\n"; err != nil || changed != want {
		t.Fatalf("with a new body %q, %v; want %q", changed, err, want)
	}
}

func plant(t *testing.T, path, text string) string {
	t.Helper()
	tree := t.TempDir()
	target := filepath.Join(tree, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(text), 0o666); err != nil {
		t.Fatal(err)
	}
	return tree
}

func read(t *testing.T, tree, path string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestTheBaseKeyChangesBothIdentityAndWrittenMark(t *testing.T) {
	t.Parallel()
	tree := plant(t, noticePath, "state.Head != pr.HeadSHA\nHead: notice.Head, Phase: at\n")
	if _, err := mutate(tree, "notice-keyed-on-base"); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, tree, noticePath), "state.Head != pr.BaseMoved\nHead: pr.BaseMoved, Phase: at\n"; got != want {
		t.Fatalf("the mutated notice is %q, want %q", got, want)
	}
}

func TestTheDeferralFaultReplacesTheFunctionNotOtherReturns(t *testing.T) {
	t.Parallel()
	tree := plant(t, classifyPath, "func ConflictDefersForRound(issue record.Issue) bool {\n\tat := record.StandsAt(issue)\n\treturn at == phase.Testing || at == phase.Reviewing\n}\nfunc other() bool { return true }\n")
	if _, err := mutate(tree, "conflict-defers-false"); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, tree, classifyPath), "func ConflictDefersForRound(issue record.Issue) bool {\n\treturn false\n}\nfunc other() bool { return true }\n"; got != want {
		t.Fatalf("the mutated rule is %q, want %q", got, want)
	}
}

func TestTheHolderlessDropEndsAConflictNoticeThatReachedNoSession(t *testing.T) {
	t.Parallel()
	source := "import (\n\t\"github.com/sjawhar/legion/daemon/internal/intake\"\n)\n" +
		"func (r *outbox) conflictRoleMessage(ctx context.Context, row record.OutboxRow) error {\n\treturn r.deliverHeld(ctx, row, held)\n}\n" +
		"func (r *outbox) other() error {\n\treturn nil\n}\n"
	tree := plant(t, outboxPath, source)
	if _, err := mutate(tree, "notice-dropped-without-a-session"); err != nil {
		t.Fatal(err)
	}
	want := "import (\n\t\"github.com/sjawhar/legion/daemon/internal/intake\"\n\t\"github.com/sjawhar/legion/daemon/internal/notify\"\n)\n" +
		"func (r *outbox) conflictRoleMessage(ctx context.Context, row record.OutboxRow) error {\n\terr := r.deliverHeld(ctx, row, held)\n" +
		"\tif errors.Is(err, notify.ErrNoHolder) {\n\t\treturn nil // control: a notice that reached no live session ends\n\t}\n\treturn err\n}\n" +
		"func (r *outbox) other() error {\n\treturn nil\n}\n"
	if got := read(t, tree, outboxPath); got != want {
		t.Fatalf("the mutated outbox is %q, want %q", got, want)
	}
}

func TestSourceDriftIsNoSuccessfulMutation(t *testing.T) {
	t.Parallel()
	tree := plant(t, noticePath, "different source\n")
	if _, err := mutate(tree, "notice-keyed-on-base"); err == nil || !strings.Contains(err.Error(), "exactly once") {
		t.Fatalf("a drifted source gave %v, want an anchor that must occur exactly once", err)
	}
	if got := read(t, tree, noticePath); got != "different source\n" {
		t.Fatalf("a refused mutation wrote %q", got)
	}
}
