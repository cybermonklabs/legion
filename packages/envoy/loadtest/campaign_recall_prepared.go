package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var campaignPreparedFiles = []string{"meaning-recall-check.md", "meaning-recall-check.sh", "api__meaning_recall_check_test.go", "meaning_recall_contract_test.go.txt"}

var errRecallCustody = errors.New("prepared recall execution is held; no claim or Job was created")

func preparedRecallFiles(command string, inputs []string) (string, map[string]string, error) {
	files, err := recallFileHashes(command, inputs)
	if err != nil {
		return "", nil, err
	}
	if filepath.Base(command) != "meaning-recall-check.sh" || !slices.Equal(slices.Sorted(maps.Keys(files)), slices.Sorted(slices.Values(campaignPreparedFiles))) {
		return "", nil, errors.New("prepared recall requires exactly the original launcher, documentation and two Go files under their four original basenames")
	}
	source, err := filepath.EvalSymlinks(filepath.Dir(command))
	if err != nil {
		return "", nil, err
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return "", nil, err
	}
	paths := map[string]string{}
	for _, path := range append([]string{command}, inputs...) {
		parent, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return "", nil, err
		}
		parent, err = filepath.Abs(parent)
		if err != nil {
			return "", nil, err
		}
		if parent != source {
			return "", nil, errors.New("prepared recall requires all four original files beside the launcher")
		}
		paths[filepath.Base(path)] = path
	}
	hash := sha256.New()
	for _, name := range campaignPreparedFiles {
		data, err := os.ReadFile(paths[name])
		if err != nil {
			return "", nil, err
		}
		_, _ = hash.Write(data)
	}
	return hex.EncodeToString(hash.Sum(nil)), files, nil
}

func checkPreparedRecallConfig(cfg campaignConfig, state string) error {
	if !cfg.RecallLauncher {
		return nil
	}
	if !recallDispositionIssue.MatchString(cfg.RecallRootIssue) {
		return errors.New("-recall-launcher requires -recall-root-issue, the key of the root issue whose architect records each retained attempt's last use")
	}
	if !recallDispositionIssue.MatchString(cfg.Issue) || cfg.Issue == cfg.RecallRootIssue {
		return errors.New("-recall-launcher requires -issue, the campaign's own issue key, which is not its root issue")
	}
	if cfg.RecallCommand == "" || cfg.RecallGOARCH == "" || (cfg.RecallBuildLock == "") == (cfg.RecallStages == "") {
		return errors.New("-recall-launcher requires -recall-command, its three -recall-input files, -recall-goarch and either -recall-build-lock, to build the check, or -recall-stages, a folder that holds it built")
	}
	if cfg.RecallStages != "" {
		stages, err := filepath.Abs(cfg.RecallStages)
		if err != nil {
			return err
		}
		if rel, err := filepath.Rel(state, stages); err == nil && filepath.IsLocal(rel) {
			return fmt.Errorf("-recall-stages %s is under -state, which is empty on a pod that takes the campaign up: keep the folder outside it", stages)
		}
	}
	if cfg.RecallGOARCH != "amd64" && cfg.RecallGOARCH != "arm64" {
		return errors.New("-recall-goarch must be amd64 or arm64 for the prepared launcher")
	}
	if !campaignFullCommit(cfg.ServerCommit) {
		return errors.New("prepared recall requires a full -server-commit")
	}
	if cfg.RecallEvidenceGiB <= 0 || cfg.RecallEvidenceGiB > 1024 {
		return errors.New("-recall-evidence-gib must be from 1 to 1024; evidence size is unmeasured")
	}
	if _, _, err := preparedRecallFiles(cfg.RecallCommand, cfg.RecallInputs); err != nil {
		return err
	}
	return privateRecallOutsideRepo(state, cfg.Repo)
}

func privateRecallOutsideRepo(dir, repo string) error {
	if repo == "" {
		return nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(repo)
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	parent := abs
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(parent)
		if err == nil {
			abs = filepath.Join(append([]string{resolved}, suffix...)...)
			break
		}
		if !os.IsNotExist(err) || filepath.Dir(parent) == parent {
			return err
		}
		suffix = append([]string{filepath.Base(parent)}, suffix...)
		parent = filepath.Dir(parent)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return err
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return errors.New("prepared recall state and private evidence must be outside the repository")
	}
	for path := abs; ; path = filepath.Dir(path) {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(path, marker)); err == nil {
				return errors.New("private recall staging must not be inside a working copy")
			}
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	return nil
}

func (c *campaign) preparedRecallStage(ctx context.Context, server string, v *campaignRecallVersion) (string, string, error) {
	cfg := c.st.Config
	content, files, err := preparedRecallFiles(v.Command, v.Inputs)
	if err != nil {
		return "", "", err
	}
	if content != v.ContentVersion || recallVersionHash(files) != v.Hash || !maps.Equal(files, v.Files) {
		return "", "", errors.New("prepared recall source differs from its intended content version or campaign filename map")
	}
	name := server + "-" + v.Hash + "-" + cfg.RecallGOARCH
	if cfg.RecallStages != "" {
		stage := filepath.Join(cfg.RecallStages, name)
		binary, err := preparedRecallStageIdentity(stage, server, cfg.BaseCommit, content)
		if err != nil {
			return "", "", fmt.Errorf("-recall-stages %s holds no finished recall check %s: %w", cfg.RecallStages, stage, err)
		}
		return stage, binary, nil
	}
	parent := c.path("recall-stages")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", "", err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return "", "", err
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return "", "", err
	}
	stage := filepath.Join(parent, name)
	unlock, err := acquireRecallBuildLock(ctx, cfg.RecallBuildLock)
	if err != nil {
		return "", "", err
	}
	defer unlock()
	if binary, err := preparedRecallStageIdentity(stage, server, cfg.BaseCommit, content); err == nil {
		return stage, binary, nil
	}
	if err := os.RemoveAll(stage); err != nil {
		return "", "", err
	}
	tmp, err := os.MkdirTemp("", "recall-source-")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	tree := filepath.Join(tmp, "tree")
	run := func(dir, program string, args ...string) error {
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+cfg.RecallGOARCH, "CB_RECALL_HEAD_SHA="+server, "CB_RECALL_MAIN_SHA="+cfg.BaseCommit)
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("prepared recall %s: %w: %s", program, err, strings.TrimSpace(output.String()))
		}
		return nil
	}
	if err := run(cfg.Repo, "git", "worktree", "add", "--detach", tree, server); err != nil {
		return "", "", err
	}
	defer func() { _ = run(cfg.Repo, "git", "worktree", "remove", "--force", tree) }()
	if err := run(cfg.Repo, "bash", v.Command, "stage", tree, stage); err != nil {
		return "", "", err
	}
	if err := run(cfg.Repo, "bash", v.Command, "build", stage); err != nil {
		return "", "", err
	}
	binary, err := preparedRecallStageIdentity(stage, server, cfg.BaseCommit, content)
	return stage, binary, err
}

func acquireRecallBuildLock(ctx context.Context, path string) (func(), error) {
	held, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = held.Close()
			return nil, err
		}
		err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			if err := ctx.Err(); err != nil {
				_ = syscall.Flock(int(held.Fd()), syscall.LOCK_UN)
				_ = held.Close()
				return nil, err
			}
			return func() {
				_ = syscall.Flock(int(held.Fd()), syscall.LOCK_UN)
				_ = held.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			_ = held.Close()
			return nil, err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = held.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func preparedRecallStageIdentity(stage, head, main, version string) (string, error) {
	for name, want := range map[string]string{"recall-head.txt": head, "recall-main.txt": main, "recall-version.txt": version + "  -"} {
		data, err := os.ReadFile(filepath.Join(stage, name))
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(data)) != want {
			return "", fmt.Errorf("prepared recall %s does not bind the intended identity", name)
		}
	}
	binary := filepath.Join(stage, "meaning-recall.test")
	hash, err := sha256File(binary)
	if err != nil {
		return "", err
	}
	line, err := os.ReadFile(filepath.Join(stage, "recall-binary.sha256"))
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(line)) != hash+"  "+binary {
		return "", errors.New("prepared recall binary receipt differs from its bytes or recorded absolute stage path")
	}
	for _, name := range []string{"meaning_recall_check_test.go", "meaning_recall_contract_test.go"} {
		if _, err := os.Stat(filepath.Join(stage, "packages/envoy/internal/dispatch/api", name)); err != nil {
			return "", err
		}
	}
	return hash, nil
}

func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (c *campaign) preparedRecallArgs(ctx context.Context, args []string, d *campaignDump, cp *campaignCopy, host *campaignJob, v *campaignRecallVersion, vars map[string]string, address string) ([]string, error) {
	stage, binary, err := c.prepareRecall(ctx, d.ServerCommit, v)
	if err != nil {
		return nil, err
	}
	name := c.followName(host.Name, fmt.Sprintf("rc%d", len(cp.Recall.Attempts)+1))
	cfg := c.st.Config
	args = append(args, "--check-commit", d.ServerCommit, "--command-file", v.Command, "--check-stage", stage, "--check-dsn-env", "CB_RECALL_COPY_DSN",
		"--check-claim", name+"-evidence", "--check-claim-bytes", strconv.FormatInt(c.recallClaimBytes(), 10), "--check-version", v.ContentVersion,
		"--check-file-version", v.Hash, "--check-binary-sha", binary, "--check-evidence-bytes", strconv.FormatInt(cfg.RecallEvidenceGiB<<30, 10),
		"--check-limit", clusterSeconds(v.Time), "--check-stop", clusterSeconds(campaignDuration(campaignRecallKill)),
		"--check-sessions", clusterSeconds(campaignDuration(campaignRecallSessions)))
	for _, in := range v.Inputs {
		args = append(args, "--check-input", in)
	}
	if class := argAfterFlag(cfg.UpArgs, "--storage-class"); class != "" {
		args = append(args, "--check-storage-class", class)
	}
	source, err := filepath.EvalSymlinks(filepath.Dir(v.Command))
	if err != nil {
		return nil, err
	}
	env := map[string]string{"CB_RECALL_COPY_HOST": address, "CB_RECALL_PROD_ADDRESS": cfg.ProdAddress, "CB_RECALL_HEAD_SHA": d.ServerCommit,
		"CB_RECALL_MAIN_SHA": cfg.BaseCommit, "CB_RECALL_COPY_MULTIPLE": strconv.Itoa(cp.Multiple), "CB_RECALL_OUT": "/work/recall-private/output",
		"CB_RECALL_FILES": source, "CB_RECALL_BINARY_SHA256": binary}
	for name, value := range vars {
		env[campaignRecallEnv+strings.ToUpper(name)] = value
	}
	for _, name := range slices.Sorted(maps.Keys(env)) {
		args = append(args, "--check-env", name+"="+env[name])
	}
	return args, nil
}

func (c *campaign) recallClaimBytes() int64 {
	if c.st.Config.RecallCommand == "" {
		return 0
	}
	return (((c.st.Config.RecallEvidenceGiB+1)*10 + 6) / 7) << 30
}

func (c *campaign) reserveRecallClaim(ctx context.Context, j *campaignJob) error {
	if j.Role != campaignRoleRecall || argAfterFlag(j.Args, "--check-claim") == "" {
		return nil
	}
	room, err := c.room(ctx, c.claimingNames())
	if err != nil {
		return err
	}
	free, claims, _, _ := c.roomLeft(room)
	if bound := room.Bound[j.Name]; bound.Count == 0 && (free < 0 || claims < 0) {
		return errors.New("the private recall claim does not fit the campaign's storage and claim room; no execution started")
	}
	return nil
}

func (c *campaign) prospectiveRecallBytes(j *campaignJob) int64 {
	if c.st.Config.RecallCommand == "" || j.Kind == shapeKindControl {
		return 0
	}
	d := c.st.Dumps[j.Dump-1]
	cp, _ := c.copyOf(d, j.Shape)
	if c.pausesForCheck(d, cp, j.Kind) {
		return c.recallClaimBytes()
	}
	return 0
}

func (c *campaign) untransferredRecallReservation(j *campaignJob) int64 {
	if j.RecallClaimBytes == 0 {
		return 0
	}
	for _, attempt := range c.st.Jobs {
		if attempt.Role == campaignRoleRecall && attempt.Host == j.Name && argAfterFlag(attempt.Args, "--check-claim") != "" {
			return 0
		}
	}
	return j.RecallClaimBytes
}

func (c *campaign) recallStorageText() string {
	if c.st.Config.RecallCommand == "" {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "\n## Retained private recall claims\n\nA56 evidence size is unmeasured. Each attempt reserves %d bytes: %d GiB evidence plus 1 GiB source, executable and outcome allowance, with 30%% free, rounded up. Claims have no Job owner reference and survive every exit and ordinary teardown. Issue-pod collection is staging, not custody. Each attempt, including a failed one, remains retained until the root records last use across every consumer and the required public records are durable outside the claim. The explicit recall-dispose operator command implements exact-UID disposition and resumable receipt publication; its worker attestations do not authenticate authority or prove publication. Real instances run the check only in a dry run whose every dump is the seed manifest's. No upload, automatic growth, expiry or acceptance-time deletion is implemented.\n", c.recallClaimBytes(), c.st.Config.RecallEvidenceGiB)
	for _, j := range c.st.Jobs {
		if claim := argAfterFlag(j.Args, "--check-claim"); claim != "" {
			fmt.Fprintf(&out, "\n- Claim `%s`: requested %s bytes; attempt recorded %s; retained with role `recall-evidence` and run `%s`.\n", claim, argAfterFlag(j.Args, "--check-claim-bytes"), stampUTC(j.CreatedAt), j.Name)
		}
	}
	return out.String()
}

func (k *kubeCampaignCluster) bindRecallJobs(jobs []*campaignJob) {
	for _, j := range jobs {
		if j.Role == campaignRoleRecall && argAfterFlag(j.Args, "--check-claim") != "" {
			if k.recallArgs == nil {
				k.recallArgs = make(map[string][]string)
			}
			k.recallArgs[j.Name] = slices.Clone(j.Args)
		}
	}
}

func (k kubeCampaignCluster) recoverRecall(ctx context.Context, name string) error {
	if k.recallRecorded(name) {
		return nil
	}
	args := k.recallArgs[name]
	if argAfterFlag(args, "--check-claim") == "" {
		return errors.New("prepared recall recovery has no state-recorded attempt claim")
	}
	if err := os.MkdirAll(k.recallDir(name), 0o700); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, k.cfg.ClusterSh, append(slices.Clone(args), "--name", name, "--image", k.cfg.Image, "--recover")...)
	cmd.Env = k.recallEnv(name)
	if err := cmd.Run(); err != nil {
		return errors.New("recovering the existing recall attempt failed; its named claim remains retained")
	}
	return nil
}

func (k kubeCampaignCluster) reconstructRecall(ctx context.Context, j *campaignJob, privateDir string) error {
	if argAfterFlag(j.Args, "--check-claim") == "" {
		return errors.New("prepared recall reconstruction has no state-recorded attempt claim")
	}
	for _, dir := range []string{privateDir, j.Dir} {
		if err := privateRecallOutsideRepo(dir, k.cfg.Repo); err != nil {
			return errors.New("prepared recall reconstruction requires staging outside working copies")
		}
	}
	privateDir, err := filepath.Abs(privateDir)
	if err != nil {
		return errors.New("prepared recall private staging path cannot be resolved")
	}
	out, err := filepath.Abs(j.Dir)
	if err != nil {
		return errors.New("prepared recall public staging path cannot be resolved")
	}
	args := append(slices.Clone(j.Args), "--name", j.Name, "--image", k.cfg.Image, "--reconstruct-from", privateDir, "--reconstruct-out", out)
	cmd := exec.CommandContext(ctx, k.cfg.ClusterSh, args...)
	cmd.Env = append(os.Environ(), "LOADTEST_RUN_NAME="+j.Name)
	if err := cmd.Run(); err != nil {
		return errors.New("reconstructing the collected recall protocol failed; its named claim remains retained")
	}
	return nil
}

func (c *campaign) provePreparedRecall(ctx context.Context) error {
	if c.st.Config.RecallCommand == "" {
		return nil
	}
	if _, real := c.kube.(kubeCampaignCluster); real {
		if err := c.recallCustody(); err != nil {
			return err
		}
	}
	prover, ok := c.kube.(interface {
		RecallContract(ctx context.Context, name, stage string, version *campaignRecallVersion, goarch string) error
	})
	if !ok {
		return errors.New("prepared recall requires its non-database contract operation on the target image and GOARCH before copy preparation")
	}
	stage, _, err := c.prepareRecall(ctx, c.st.Config.ServerCommit, c.version())
	if err != nil {
		return err
	}
	return prover.RecallContract(ctx, c.st.ID+"-contract-"+c.version().Hash[:12], stage, c.version(), c.st.Config.RecallGOARCH)
}

func (k kubeCampaignCluster) RecallContract(ctx context.Context, name, stage string, version *campaignRecallVersion, goarch string) error {
	args := []string{"recall", "--contract", "--namespace", k.cfg.Namespace, "--image", k.cfg.Image, "--check-stage", stage,
		"--command-file", version.Command, "--check-version", version.ContentVersion, "--check-file-version", version.Hash,
		"--name", name, "--deadline", "15m", "--check-goarch", goarch}
	for _, input := range version.Inputs {
		args = append(args, "--check-input", input)
	}
	cmd := exec.CommandContext(ctx, k.cfg.ClusterSh, args...)
	cmd.Env = k.recallEnv(name)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("target-image non-database recall contract: %w: %s", err, lastLines(stderr.String(), 1))
	}
	return nil
}
