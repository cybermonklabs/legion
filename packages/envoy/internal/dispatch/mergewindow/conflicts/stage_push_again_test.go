package conflicts_test

import (
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func TestAStagingRefMovesOnlyAtItsFirstPush(t *testing.T) {
	// Not parallel: t.Setenv puts the git wrapper first on PATH.
	o := mergewindowtest.NewOrigin(t)
	tmp := t.TempDir()
	moves, lose, lost := filepath.Join(tmp, "moves"), filepath.Join(tmp, "lose"), filepath.Join(tmp, "lost")
	repository := o.Repository()
	if err := os.MkdirAll(filepath.Join(repository, "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	hook := fmt.Sprintf("#!/bin/sh\nprintf '%%s %%s\\n' \"$1\" \"$3\" >> %s\n", shellword.Word(moves))
	if err := testexec.WriteFile(filepath.Join(repository, "hooks", "update"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\n%s \"$@\" || exit\nfor arg do\n if [ \"$arg\" = push ] && [ -e %s ]; then\n  echo lost >> %s\n  exit 1\n fi\ndone\n", shellword.Word(realGit), shellword.Word(lose), shellword.Word(lost))
	if err := testexec.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	req := conflicts.StageRequest{Repo: "o/r", Base: o.SHA("main"), Members: []conflicts.StageMember{{Number: 1, Head: o.SHA("m_new")}}}
	built, err := client.Stage(t.Context(), req)
	if err != nil || built.SHA == "" || built.Conflict != nil {
		t.Fatalf("staging build = %+v, %v", built, err)
	}
	requireRef := func(step string) {
		t.Helper()
		if got, want := o.Git(t, tmp, "ls-remote", "--refs", o.URL()+"/o/r.git", "refs/heads/"+stagingRef), built.SHA+"\trefs/heads/"+stagingRef; got != want {
			t.Fatalf("%s: origin ref = %q, want %q", step, got, want)
		}
	}
	requireOneMove := func(step string) {
		t.Helper()
		got, err := os.ReadFile(moves)
		if want := "refs/heads/" + stagingRef + " " + built.SHA + "\n"; err != nil || string(got) != want {
			t.Fatalf("%s: the origin's ref moves = %q (%v), want one, %q", step, got, err, want)
		}
	}
	push := req
	push.Push, push.Ref, push.ExpectSHA = true, stagingRef, built.SHA

	if err := os.WriteFile(lose, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	answer, err := client.Stage(t.Context(), push)
	if err := os.Remove(lose); err != nil {
		t.Fatal(err)
	}
	if err != nil || !answer.Pushed || answer.SHA != built.SHA {
		t.Fatalf("answer lost: push = %+v, %v; want it pushed", answer, err)
	}
	if got, err := os.ReadFile(lost); err != nil || string(got) != "lost\n" {
		t.Fatalf("answer lost: the git wrapper lost %q (%v), want one push's answer, or the case proves nothing", got, err)
	}
	requireRef("answer lost")
	requireOneMove("answer lost")

	answer, err = client.Stage(t.Context(), push)
	if err != nil || !answer.Pushed || answer.SHA != built.SHA {
		t.Fatalf("the same push again = %+v, %v; want it pushed", answer, err)
	}
	requireRef("the same push again")
	requireOneMove("the same push again")

	other := req
	other.Members = []conflicts.StageMember{req.Members[0], {Number: 2, Head: o.SHA("m_far")}}
	otherBuilt, err := client.Stage(t.Context(), other)
	if err != nil || otherBuilt.Conflict != nil || len(otherBuilt.Commits) != 2 || otherBuilt.Commits[0] != built.SHA {
		t.Fatalf("a staging built on the pushed one = %+v, %v; want two commits, the first %s", otherBuilt, err, built.SHA)
	}
	other.Push, other.Ref, other.ExpectSHA = true, stagingRef, otherBuilt.SHA
	answer, err = client.Stage(t.Context(), other)
	requireRef("a staging built on the pushed one")
	requireOneMove("a staging built on the pushed one")
	if err == nil || !strings.Contains(err.Error(), "push staging ref") {
		t.Fatalf("a staging built on the pushed one = %+v, %v; want the lease's refusal of the push", answer, err)
	}
}
