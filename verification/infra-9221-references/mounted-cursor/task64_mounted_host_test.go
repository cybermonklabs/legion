package api

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type backlinkAcceptanceFixture struct{ url string }

type backlinkHostReply struct {
	Code   int
	Stdout string
	Stderr string
}

type runBacklinkHost func(label string, args []string) backlinkHostReply

func (f backlinkAcceptanceFixture) openHost(t *testing.T, name, token, directory string) runBacklinkHost {
	t.Helper()
	assets := os.Getenv("BACKLINK_ACCEPTANCE_ASSETS")
	artifacts := os.Getenv("RT_ARTIFACTS")
	if !filepath.IsAbs(assets) || !filepath.IsAbs(artifacts) {
		t.Fatal("need absolute synthetic host assets and artifact paths")
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	probe := exec.Command("python3", filepath.Join(assets, "acl-host-bridge.py"), name,
		filepath.Join(assets, directory), filepath.Join(t.TempDir(), "host"), bun)
	probe.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	probe.Stderr = os.Stderr
	in, err := probe.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := probe.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := probe.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		if err := probe.Wait(); err != nil {
			t.Errorf("host bridge stopped with %v", err)
		}
	})
	send, receive := json.NewEncoder(in), json.NewDecoder(out)
	var boot struct{ Ready bool }
	if err := send.Encode(map[string]string{"url": f.url, "token": token}); err != nil {
		t.Fatal(err)
	}
	if err := receive.Decode(&boot); err != nil || !boot.Ready {
		t.Fatalf("host bridge did not initialize: %v", err)
	}
	stem := strings.ReplaceAll(t.Name(), "/", "-")
	if directory != name {
		stem += "-" + directory
	}
	receipts, err := os.OpenFile(filepath.Join(artifacts, stem+".jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { receipts.Close() })
	written := json.NewEncoder(receipts)
	return func(label string, args []string) backlinkHostReply {
		t.Helper()
		if err := send.Encode(args); err != nil {
			t.Fatal(err)
		}
		var raw json.RawMessage
		if err := receive.Decode(&raw); err != nil {
			t.Fatalf("host bridge returned no command receipt: %v", err)
		}
		if err := written.Encode(map[string]any{"label": label, "argv": args, "run": raw}); err != nil {
			t.Fatal(err)
		}
		var reply backlinkHostReply
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
}
