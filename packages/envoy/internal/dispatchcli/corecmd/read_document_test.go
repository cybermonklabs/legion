package corecmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const readTestArtifact = "78cd6000-0a85-4eed-aa76-f51ffba7fbd8"

func documentReadFixture(listStep, metadata string) *cmdtest.Exec {
	owner := `"issue_key":"DSP-1"`
	if listStep == "list-agent-artifact" {
		owner = `"session_id":"S"`
	}
	return &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		listStep:        {{Body: []byte(`{"items":[{"id":"` + readTestArtifact + `",` + owner + `,"slug":"notes"}],"total":1,"limit":2,"offset":0}`)}},
		"read-artifact": {{Body: []byte(metadata)}},
		"list-artifact-reference": {
			{Body: []byte(`{"items":[],"total":0,"limit":1,"offset":0}`)},
			{Body: []byte(`{"items":[],"total":0,"limit":1,"offset":0}`)},
		},
		"list-issue-ask":     {{Body: []byte(`{"items":[],"total":0}`)}},
		"list-issue-comment": {{Body: []byte(`{"items":[],"total":0,"limit":50,"offset":0}`)}},
	}}
}

func TestReadHistoricalDocumentBlocksAndCount(t *testing.T) {
	x := documentReadFixture("list-issue-artifact", `{"id":"`+readTestArtifact+`","issue_key":"DSP-1","slug":"notes","kind":"doc","markdown":"Selected version\n","version":2,"version_count":5,"selected_version":{"number":2},"blocks":[{"id":"b-fix","type":"check"}]}`)
	const asOf = "2026-10-01T08:00:00Z"
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1/artifact/notes@v2", "--as-of", asOf, "--blocks"); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, call := range x.Calls {
		if call.Name != "read-artifact" {
			continue
		}
		found = true
		q := call.In.Query
		if q.Get("as_of") != asOf || q.Get("version") != "2" || !strings.Contains(q.Get("include"), "blocks") {
			t.Errorf("read-artifact query = %v, want the version, as-of time and blocks", q)
		}
	}
	if !found || len(x.Printed) != 1 {
		t.Fatalf("calls = %+v, output = %+v", x.Calls, x.Printed)
	}
	for _, want := range []string{"Selected version", "b-fix", "Document version: 2", "Versions: 5"} {
		if !strings.Contains(x.Printed[0].Text, want) {
			t.Errorf("missing %q in %q", want, x.Printed[0].Text)
		}
	}
}

func TestReadDocumentTrailerOrderWithBlocks(t *testing.T) {
	const metadata = `{"id":"` + readTestArtifact + `","issue_key":"DSP-1","slug":"notes","kind":"doc","markdown":"Selected text\n\nNode: from the text\n","version_count":5,"token":"sha256:draft","delete_count":0,"selected_version":{"number":2,"sha256":"chosen"},"approval":{"state":"approved","version":2,"by":{"kind":"user","id":"alice"}},"asks":[{"block_id":"b-ask","state":"resolved"}],"blocks":[{"id":"b-fix","type":"check"}]}`
	x := documentReadFixture("list-issue-artifact", metadata)
	x.Replies["list-issue-ask"][0].Body = []byte(`{"items":[{"id":"ask-5","state":"open","anchor":{"artifact_id":"` + readTestArtifact + `","quote":"Selected text"},"question":"Still open?"}],"total":1}`)
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1/artifact/notes@v2", "--blocks"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 6 || x.Calls[1].In.Query.Encode() != "include=text%2Cblocks&version=2" || x.Calls[4].In.Query.Get("state") != "open" {
		t.Fatalf("requests = %+v, want selected text and blocks, reference counts and open threads", x.Calls)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one", len(x.Printed))
	}
	text := x.Printed[0].Text
	const footer = "Versions: 5\nLinks: 0\nReferenced by: 0\nNode: artifact dispatch://DSP-1/artifact/notes · made by nobody recorded · changed by nobody recorded · part of dispatch://DSP-1\n"
	if !strings.HasSuffix(text, footer) {
		t.Errorf("footer of %q should be %q", text, footer)
	}
	for _, line := range []string{"Selected text\n\nNode: from the text\n", "Document token: sha256:draft\n", "Delete count: 0\n", "Content: sha256:chosen\n", "Approval: approved v2 by alice\n", "Ask \"b-ask\" resolved.\n", "Open anchored threads:\n", "Question: Still open?\n", "Document version: 2\n", footer} {
		i := strings.Index(text, line)
		if i < 0 {
			t.Fatalf("missing or out of order: %q, remaining output %q", line, text)
		}
		text = text[i+len(line):]
	}
}

func TestReadFileContentComesLast(t *testing.T) {
	for _, tc := range []struct{ name, ref, listStep string }{
		{"issue", "DSP-1/artifact/notes", "list-issue-artifact"},
		{"agent", "dispatch://agent/S/artifact/notes@v1", "list-agent-artifact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const body = "file body without a trailing newline"
			fixture := func() *cmdtest.Exec {
				owner := `"issue_key":"DSP-1"`
				if tc.listStep == "list-agent-artifact" {
					owner = `"session_id":"S"`
				}
				x := documentReadFixture(tc.listStep, `{"id":"`+readTestArtifact+`",`+owner+`,"name":"notes.txt","slug":"notes","kind":"file","latest_version":1,"version_count":1,"selected_version":{"number":1}}`)
				x.Replies["read-version"] = []cmdtest.Reply{{Body: []byte(body), Header: http.Header{"Content-Type": {"text/plain"}}}}
				return x
			}
			x := fixture()
			if err := runReadLeaf(t, x, addRead, "read", tc.ref); err != nil {
				t.Fatal(err)
			}
			if len(x.Printed) != 1 || !strings.Contains(x.Printed[0].Text, "File") || !strings.HasSuffix(x.Printed[0].Text, body) {
				t.Fatalf("file output = %+v, want all metadata before the content", x.Printed)
			}
			path := filepath.Join(t.TempDir(), "copy.txt")
			if err := runReadLeaf(t, fixture(), addRead, "read", tc.ref, "-o", path); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, []byte(body)) {
				t.Fatalf("download = %q (%v), want exact file content", got, err)
			}
		})
	}
}

func TestReadOutputDashWritesOnlyContent(t *testing.T) {
	const path = "/api/v2/artifacts/" + readTestArtifact
	for _, tc := range []struct {
		name, row, body string
	}{
		{"document", `{"id":"` + readTestArtifact + `","kind":"doc","markdown":"# A title\r\nLast line","version_count":4,"retired":true}`, "# A title\r\nLast line"},
		{"uploaded file", `{"id":"` + readTestArtifact + `","kind":"file","latest_version":2,"name":"raw.bin","version_count":2}`, "\x00\xffraw\r\n\x80"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			t.Chdir(work)
			server, err := clitest.NewFakeServer("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = server.Close() })
			server.Route(http.MethodGet, "/api/v2/openapi", clitest.FakeAnswer{Status: http.StatusNotFound})
			server.Route(http.MethodGet, path, clitest.FakeAnswer{Body: []byte(tc.row)})
			server.Route(http.MethodGet, path+"/references", clitest.FakeAnswer{Body: []byte(`{"items":[],"total":0}`)})
			server.Route(http.MethodGet, path+"/versions/2", clitest.FakeAnswer{Body: []byte(tc.body), Headers: http.Header{"Content-Type": {"application/octet-stream"}}})
			env := map[string]string{"DISPATCH_URL": server.Endpoint, "DISPATCH_STATE_DIR": filepath.Join(work, "state"), "DISPATCH_TOKEN": "read-test"}
			var stdout, stderr bytes.Buffer
			stdio := dispatchcli.Stdio{Stdout: &stdout, Stderr: &stderr}
			code := dispatchcli.Main([]string{"read", readTestArtifact, "--output", "-"}, func(name string) string { return env[name] }, stdio, tools.All(), Add)
			if code != 0 || stderr.Len() != 0 || stdout.String() != tc.body {
				t.Errorf("read exited %d, stdout = %q, stderr = %q, want only %q", code, stdout.String(), stderr.String(), tc.body)
			}
			if _, err := os.Stat(filepath.Join(work, "-")); !os.IsNotExist(err) {
				t.Errorf("read --output - created a file named - or its absence could not be checked: %v", err)
			}
		})
	}
}

func TestReadDocumentReferencesShowEveryAddress(t *testing.T) {
	for _, tc := range []struct {
		direction string
		count     int
	}{{"in", 14}, {"out", 29}} {
		t.Run(tc.direction, func(t *testing.T) {
			const metadata = `{"id":"` + readTestArtifact + `","issue_key":"DSP-1","slug":"notes","kind":"doc","markdown":"Reference test","version_count":3}`
			x := documentReadFixture("list-issue-artifact", metadata)
			var rows []json.RawMessage
			for n := 1; n <= tc.count; n++ {
				key := "DSP-" + strconv.Itoa(100+n)
				if tc.direction == "in" {
					rows = append(rows, json.RawMessage(fmt.Sprintf(`{"kind":"issue","id":%q,"issue_key":%q,"ref_key":%q}`, key, key, "dispatch://"+key)))
				} else {
					rows = append(rows, json.RawMessage(fmt.Sprintf(`{"kind":"issue","to_id":%q}`, "dispatch://"+key)))
				}
			}
			page, err := json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			reply := cmdtest.Reply{Body: []byte(fmt.Sprintf(`{"items":%s,"total":%d,"offset":0,"limit":200}`, page, tc.count))}
			index := 0
			if tc.direction == "out" {
				index = 1
			}
			x.Replies["list-artifact-reference"][index] = reply
			if err := runReadLeaf(t, x, addRead, "read", "DSP-1/artifact/notes", "--references", tc.direction); err != nil {
				t.Fatal(err)
			}
			if len(x.Printed) != 1 {
				t.Fatalf("printed %d results, want one", len(x.Printed))
			}
			for n := 1; n <= tc.count; n++ {
				address := "dispatch://DSP-" + strconv.Itoa(100+n)
				if !strings.Contains(x.Printed[0].Text, address) {
					t.Errorf("output missed %s", address)
				}
			}
		})
	}
}

func TestReadHandoffSelectedVersion(t *testing.T) {
	for _, tc := range []struct {
		ref             string
		version, offset int
	}{{"DSP-1/handoff/build", 3, 0}, {"DSP-1/handoff/build@v2", 2, 1}} {
		t.Run(tc.ref, func(t *testing.T) {
			const step = "list-issue-handoff"
			body := fmt.Sprintf(`{"items":[{"id":"78cd6000-0a85-4eed-aa76-f51ffba7fbd8","issue_key":"DSP-1","phase":"build","version":%d,"body":"Handoff body %d"}],"total":3,"limit":1,"offset":%d}`, tc.version, tc.version, tc.offset)
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{step: {{Body: []byte(body)}}}}
			if err := runReadLeaf(t, x, addRead, "read", tc.ref); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls) != 1 || x.Calls[0].In.Query.Get("phase") != "build" || x.Calls[0].In.Query.Get("include") != "body" {
				t.Fatalf("calls = %+v, want the requested phase with body", x.Calls)
			}
			if len(x.Printed) != 1 || !strings.Contains(x.Printed[0].Text, fmt.Sprintf("Handoff body %d", tc.version)) || !strings.Contains(x.Printed[0].Text, "Versions: 3") || !strings.Contains(x.Printed[0].Text, "Node:") {
				t.Fatalf("output = %+v, want selected handoff then its metadata", x.Printed)
			}
		})
	}
}

func TestReadHandoffOutputDashPrintsOnlyTheBody(t *testing.T) {
	const body = "Handoff body\r\nwithout a final newline"
	t.Chdir(t.TempDir())
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-issue-handoff": {{Body: []byte(`{"items":[{"id":"78cd6000-0a85-4eed-aa76-f51ffba7fbd8","issue_key":"DSP-1","phase":"build","version":3,"body":"Handoff body\r\nwithout a final newline"}],"total":3,"limit":1,"offset":0}`)}}}}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1/handoff/build", "-o", "-"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 || x.Printed[0].Kind != clikit.Bytes || x.Printed[0].Text != body || string(x.Printed[0].Body) != body {
		t.Fatalf("output = %+v, want the handoff body alone as bytes", x.Printed)
	}
}
