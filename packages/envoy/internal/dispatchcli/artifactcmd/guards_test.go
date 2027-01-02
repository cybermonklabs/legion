package artifactcmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestArtifactGroupBuildsOnTheFrame(t *testing.T) {
	stdio := dispatchcli.Stdio{Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	program := dispatchcli.NewProgram(func(string) string { return "" }, stdio, tools.All(), Add)
	if err := program.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestUploadNameGuardReadsTheNameOnceForItsTwoDeclaredChecks(t *testing.T) {
	held := `{"items":[{"id":"a1","slug":"notes-md","name":"notes.md","kind":"doc","issue_key":"DSP-1","project":"DSP","latest_version":null,"created_by":{"kind":"session","id":"s1"}}],"total":1}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown": {roundTripReply("# Notes\n")},
		"list-issue-artifact": {reply(held), reply(held)},
	}}
	err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# Notes\n")
	requireExit(t, err, 2, "DSP-1 already holds notes.md (slug notes-md, kind doc), which has no version yet and which session s1 created.")
	requireSteps(t, x, "round-trip-markdown", "list-issue-artifact")
}

func TestUploadWithTheCallersKeySkipsTheNameGuard(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"round-trip-markdown":   {roundTripReply("# Notes\n")},
		"upload-issue-artifact": {uploadAnswer("doc", "notes-md", 2)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content", "# Notes\n", "--idempotency-key", "k1"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "round-trip-markdown", "upload-issue-artifact")
}

func TestUploadOfAFileOverTheServersLimitIsRefusedBeforeItIsSent(t *testing.T) {
	big := bytes.Repeat([]byte{0}, 25*1024*1024+1)
	x := &cmdtest.Exec{Files: map[string][]byte{"big.bin": big}, Replies: map[string][]cmdtest.Reply{
		"read-limit-set": {reply(`{"file_bytes":26214400,"file_too_large":"a file or picture is at most 25 MiB"}`), reply(`{"file_bytes":26214400,"file_too_large":"a file or picture is at most 25 MiB"}`)},
	}}
	err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "big.bin", "--path", "big.bin")
	requireExit(t, err, 1, "CAP_EXCEEDED", "a file or picture is at most 25 MiB")
	requireSteps(t, x, "read-limit-set")
	if len(x.Printed)+len(x.WrittenLines) != 0 {
		t.Fatal("a refused upload printed a result")
	}
}

func TestUploadOfAFileUnderTheServersLimitReachesTheNameCheck(t *testing.T) {
	big := bytes.Repeat([]byte{0}, 25*1024*1024+1)
	x := &cmdtest.Exec{Files: map[string][]byte{"big.bin": big}, Replies: map[string][]cmdtest.Reply{
		"read-limit-set":        {reply(`{"file_bytes":67108864,"file_too_large":"a file or picture is at most 64 MiB"}`)},
		"list-issue-artifact":   {reply(emptyPage)},
		"upload-issue-artifact": {reply(`{"artifact":{"id":"f1","slug":"big-bin","name":"big.bin","kind":"file","issue_key":"DSP-1","project":"DSP","latest_version":1},"version":{"number":1}}`)},
	}}
	if err := runLeaf(t, x, "artifact", "upload", "--issue", "DSP-1", "--name", "big.bin", "--path", "big.bin"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "read-limit-set", "list-issue-artifact", "upload-issue-artifact")
}

func TestEditWithTheCallersKeySkipsTheOpenAskGuard(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-artifact": {reply(specRow)},
		"create-edit":         {reply(`{"applied":1,"version":{"number":4},"token":"sha256:t1"}`)},
	}}
	if err := runLeaf(t, x, "artifact", "edit", "DSP-1/artifact/spec-md", "--ops-json", `[{"op":"delete","block":"q1"}]`, "--delete-count", "0", "--idempotency-key", "k1"); err != nil {
		t.Fatal(err)
	}
	requireSteps(t, x, "list-issue-artifact", "create-edit")
}
