package resultcmd_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/resultcmd"
)

func resultDeclarations() []tools.Declaration {
	var out []tools.Declaration
	for _, decl := range tools.All() {
		if decl.Tool == "dispatch_result" {
			out = append(out, decl)
		}
	}
	return out
}

func TestResultLeavesPassTheProgramCheck(t *testing.T) {
	t.Parallel()
	program := dispatchcli.NewProgram(func(string) string { return "" }, dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}, resultDeclarations(), resultcmd.Add)
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestTheFrameRefusesAResultOfTheWrongShapeWithExit2(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args []string
		said string
	}{
		{[]string{"result", "record", "--issue", "DSP-42", "--check", "k1", "--commit", commitA}, "recording a result needs verdict."},
		{[]string{"result", "record", "--project", "DSP", "--check", "ci/one", "--verdict", "pass", "--commit", commitA, "--run", "make"}, "This call also carries run."},
		{[]string{"result", "retract", "res-1"}, "retract needs reason, the words that say why the result is wrong."},
	} {
		var stdout, stderr bytes.Buffer
		code := dispatchcli.Main(row.args, func(string) string { return "" }, dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr}, resultDeclarations(), resultcmd.Add)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), row.said) {
			t.Fatalf("%q: exit %d, stdout %q, stderr %q; want exit 2 and a refusal that holds %q", row.args, code, stdout.String(), stderr.String(), row.said)
		}
	}
}
