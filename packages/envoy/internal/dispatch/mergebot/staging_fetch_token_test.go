package mergebot_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/testexec"
)

func TestMergeBotStagingInitialBuildAuthenticatesItsFetch(t *testing.T) {
	r := newStagingRig(t)
	o := mergewindowtest.NewOrigin(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	fetchLog := filepath.Join(bin, "fetches")
	const token = "test-token"
	header := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	// The file origin has no authentication option. Reject unauthenticated fetches at the
	// transport boundary, then delegate authenticated fetches and every other command to git.
	script := fmt.Sprintf(`#!/bin/sh
for arg do
 if [ "$arg" = fetch ]; then
  if [ "$GIT_CONFIG_VALUE_0" != %s ]; then
   printf 'refused\n' >> %s
   printf 'authenticated origin requires the request token\n' >&2
   exit 1
  fi
  printf 'authorized\n' >> %s
 fi
done
exec %s "$@"
`, shellword.Word("Authorization: Basic "+header), shellword.Word(fetchLog), shellword.Word(fetchLog), shellword.Word(realGit))
	if err := testexec.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	worker := func() *conflicts.Client {
		t.Helper()
		server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
		t.Cleanup(server.Close)
		return conflicts.NewClient(server.URL, server.Client())
	}
	req := conflicts.StageRequest{Repo: "o/r", Base: o.SHA("main"), Members: []conflicts.StageMember{{Number: 1, Head: o.SHA("m_new")}}}
	if _, err := worker().Stage(t.Context(), req); err == nil || !strings.Contains(err.Error(), "authenticated origin requires the request token") {
		t.Fatalf("unauthenticated origin control = %v", err)
	}
	req.Token = token
	control, err := worker().Stage(t.Context(), req)
	if err != nil || control.SHA == "" || control.Pushed {
		t.Fatalf("authenticated build control = %+v, %v", control, err)
	}
	if log, err := os.ReadFile(fetchLog); err != nil || string(log) != "refused\nauthorized\n" {
		t.Fatalf("fetch controls = %q, %v", log, err)
	}

	r.group.Repo, r.group.BaseSHA = req.Repo, req.Base
	r.group.Members = []mergebot.Member{{Number: 1, Head: req.Members[0].Head}}
	r.recordGroup(t)
	r.b.Modes = mergebot.Modes{req.Repo: mergebot.ModeStage}
	r.b.Builder = worker() // A cold clone must fetch; neither control warms this worker.
	r.g.noRuns = true
	mergebot.StagingStepForTest(t.Context(), r.b, req.Repo)
	staging, _, found, err := r.s.InFlightStaging(t.Context(), req.Repo)
	if err != nil || !found || staging.SHA != control.SHA {
		t.Fatalf("initial authenticated build: found=%t, SHA=%q, want %q, err=%v; %s", found, staging.SHA, control.SHA, err, r.logs.String())
	}
	if len(staging.Pushes) != 1 || staging.Pushes[0].SentAt.IsZero() {
		t.Fatalf("authenticated staging did not reach its first push: %+v; %s", staging.Pushes, r.logs.String())
	}
	if strings.Contains(r.logs.String(), token) || strings.Contains(r.logs.String(), header) {
		t.Fatal("staging logs contain the fetch credential")
	}
}

func TestMergeBotStagingARefusedInitialBuildTokenFetchesNothing(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	pending := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: r.group.Members}
	if started, err := r.s.StartStaging(t.Context(), pending, nil); err != nil || !started {
		t.Fatalf("start pending build = %t, %v", started, err)
	}
	r.tokens.err = errors.New("the broker refused GITHUB_MERGE_BOT_STAGE")
	r.step(t)
	staging := r.first(t)
	if r.builder.calls != 0 || staging.SHA != "" || len(staging.Pushes) != 0 {
		t.Fatalf("refused build token reached the worker: calls=%d, staging=%+v", r.builder.calls, staging)
	}
	if !strings.Contains(r.logs.String(), "Contents: write") {
		t.Fatalf("missing build-token refusal diagnostic: %s", r.logs.String())
	}
}
