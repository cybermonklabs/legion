package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// testgit.Main's guard takes the inherited Git variables out of the test process before the
// report's Git calls run: the report itself does not, since gitx.Run inherits the process's
// environment. A child report under an inherited GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE and
// injected configuration reads its own fixture and leaves the decoy untouched.
func TestMainGuardsTheReportsGitCalls(t *testing.T) {
	const marker = "QUALITY_TEST_GIT_ENV_REPO"
	if repo := os.Getenv(marker); repo != "" {
		// This exactly selected child still passes through the package's ordinary TestMain.
		// Production report Git calls inherit its guarded process, not testgit.Env.
		useTools(t, &fakeTool{name: census.ShellCheck})
		failed, _, result, err := reportIn(t, repo, reportFlags{}, noEnv, nil)
		// The fixture's one new finding fails the report; a report that read another repository
		// would not hold it.
		if err != nil || !failed {
			t.Fatalf("report under inherited overrides = failed %v, %v; want failed for the fixture's new finding", failed, err)
		}
		if result.Base != os.Getenv("QUALITY_TEST_GIT_ENV_BASE") {
			t.Fatalf("report read base %s from another repository", result.Base)
		}
		if row := rowOf(t, result, census.ShellCheck); row.Status != run.StatusRan || len(row.Delta.New) != 1 {
			t.Fatalf("fixture report row = %+v, want its one new finding", row)
		}
		config, err := gitx.Run(context.Background(), repo, nil, "config", "--list")
		if err != nil || strings.Contains(string(config), "quality.inherited") {
			t.Fatalf("report process kept injected Git configuration: %s (%v)", config, err)
		}
		return
	}
	repo, base := mergeRepo(t, map[string]string{"a.sh": "echo fixture\n"})
	decoy := testgit.Init(t, map[string]string{"decoy.txt": "untouched\n"})
	decoyHead := testgit.Git(t, decoy, "rev-parse", "HEAD")
	index := filepath.Join(decoy, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "injected.gitconfig")
	if err := os.WriteFile(config, []byte("[quality]\n inheritedFile = decoy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestMainGuardsTheReportsGitCalls$", "-test.v")
	cmd.Dir = t.TempDir()
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(),
		marker+"="+repo, "QUALITY_TEST_GIT_ENV_BASE="+base,
		"GIT_DIR="+filepath.Join(decoy, ".git"), "GIT_WORK_TREE="+decoy, "GIT_INDEX_FILE="+index,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=quality.inherited", "GIT_CONFIG_VALUE_0=decoy",
		"GIT_CONFIG_PARAMETERS='quality.inheritedParameters=decoy'", "GIT_CONFIG_GLOBAL="+config,
		"GIT_CONFIG_SYSTEM="+config,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("guarded report child: %v\n%s", err, out)
	}
	if got := testgit.Git(t, decoy, "rev-parse", "HEAD"); got != decoyHead {
		t.Fatalf("report changed the decoy HEAD from %s to %s", decoyHead, got)
	}
	after, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("report changed the owned decoy index: %v", err)
	}
	if got := testgit.Git(t, decoy, "status", "--porcelain"); got != "" {
		t.Fatalf("report changed the owned decoy worktree: %s", got)
	}
}
