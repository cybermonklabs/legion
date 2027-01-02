package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

const (
	recallLauncherLock = "launcher.lock"
	recallLauncherLog  = "cluster-sh.log"
	recallClaimPoll    = time.Second
	recallClaimWait    = 10 * time.Minute
)

func (c *campaign) recallCustody() error {
	held := func(why string) error {
		return fmt.Errorf("%w: real instances run the recall check only in a dry run whose every dump is the seed manifest's, and %s", errRecallCustody, why)
	}
	switch i := slices.IndexFunc(c.st.Dumps, func(d *campaignDump) bool { return d.SeedManifest == "" }); {
	case !c.st.Config.DryRun:
		return held("this campaign is no dry run")
	case len(c.st.Dumps) == 0:
		return held("this campaign records no dump")
	case i >= 0:
		return held(fmt.Sprintf("dump %d is not the seed manifest's", c.st.Dumps[i].Index))
	}
	return nil
}

func (c *campaign) bindRecall(jobs []*campaignJob) {
	k, ok := c.kube.(kubeCampaignCluster)
	if !ok {
		return
	}
	k.bindRecallJobs(jobs)
	k.recallOpen = c.recallCustody() == nil
	c.kube = k
}

func (c *campaign) recallHeld(j *campaignJob) error {
	if _, real := c.kube.(kubeCampaignCluster); !real || j.Role != campaignRoleRecall {
		return nil
	}
	return c.recallCustody()
}

func (c *campaign) recallOutlived(j *campaignJob) error {
	if j.Role != campaignRoleRecall {
		return nil
	}
	host := c.job(j.Host)
	if host == nil {
		return fmt.Errorf("the recall attempt %s names no host the campaign holds: %q", j.Name, j.Host)
	}
	deleted, err := time.Parse(time.RFC3339, argAfterFlag(host.Args, "--delete-after"))
	if err != nil {
		return fmt.Errorf("the recall attempt %s's host %s names no time its instance is deleted: %w", j.Name, j.Host, err)
	}
	bound, err := time.ParseDuration(argAfterFlag(j.Args, "--deadline"))
	if err != nil {
		return fmt.Errorf("the recall attempt %s records no deadline: %w", j.Name, err)
	}
	if ends := c.now().Add(bound + c.readyMax()); deleted.Before(ends) {
		return fmt.Errorf("the recall attempt %s was not started: it can run until %s and its host's instance is deleted at %s", j.Name, stampUTC(ends), stampUTC(deleted))
	}
	return nil
}

func (c *campaign) takeRecallStage(ctx context.Context, j *campaignJob) error {
	if _, real := c.kube.(kubeCampaignCluster); !real || j.Role != campaignRoleRecall {
		return nil
	}
	v := c.versionOf(argAfterFlag(j.Args, "--check-file-version"))
	if v == nil {
		return fmt.Errorf("the recall attempt %s records a check version that the campaign does not hold", j.Name)
	}
	stage, binary, err := c.prepareRecall(ctx, argAfterFlag(j.Args, "--check-commit"), v)
	if err != nil {
		return err
	}
	if recorded := argAfterFlag(j.Args, "--check-stage"); stage != recorded {
		return fmt.Errorf("the recall attempt %s's stage %s differs from the stage %s that it records", j.Name, stage, recorded)
	}
	if recorded := argAfterFlag(j.Args, "--check-binary-sha"); binary != recorded {
		return fmt.Errorf("the recall attempt %s's executable %s differs from the executable %s that it records", j.Name, binary, recorded)
	}
	return nil
}

func (k kubeCampaignCluster) recallEnv(name string) []string {
	return append(os.Environ(), "LOADTEST_RUN_NAME="+name, "LOADTEST_CLUSTER_ROOT="+filepath.Join(k.recallDir(name), "root"),
		"LOADTEST_CLUSTER_LOADGEN="+k.cfg.HarnessLoadgen)
}

func (k kubeCampaignCluster) startRecall(ctx context.Context, name string, args []string) error {
	if !k.recallOpen {
		return errRecallCustody
	}
	return k.launchRecall(ctx, name, args, recallClaimWait)
}

func (k kubeCampaignCluster) launchRecall(ctx context.Context, name string, args []string, wait time.Duration) error {
	dir := k.recallDir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, recallLauncherLock), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("the recall launcher of %s already runs: %w", name, err)
	}
	logPath := filepath.Join(dir, recallLauncherLog)
	out, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	cmd := exec.Command(k.cfg.ClusterSh, append(slices.Clone(args), "--name", name, "--image", k.cfg.Image)...)
	cmd.Env = k.recallEnv(name)
	cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = out, out, []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cluster.sh recall: %w", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	bound := time.After(wait)
	var end error
	for over := false; ; {
		claim, err := k.recallClaim(ctx, args)
		switch {
		case err != nil:
			return err
		case claim != "":
			return nil
		case over:
			log, _ := os.ReadFile(logPath)
			return fmt.Errorf("cluster.sh recall ended before it made the attempt's claim (%v): %s", end, lastLines(string(log), 1))
		}
		select {
		case end = <-ended:
			over = true
		case <-ctx.Done():
			return ctx.Err()
		case <-bound:
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			return fmt.Errorf("cluster.sh recall made no claim for %s within %s and was stopped", name, wait)
		case <-time.After(recallClaimPoll):
		}
	}
}

func (k kubeCampaignCluster) recallClaim(ctx context.Context, args []string) (string, error) {
	return k.kubectl(ctx, "get", "pvc", argAfterFlag(args, "--check-claim"), "--ignore-not-found", "-o", "name")
}

func (k kubeCampaignCluster) recallStatus(ctx context.Context, name string, args []string) (campaignJobStatus, error) {
	if runs, err := k.recallLauncherRuns(name); err != nil || runs {
		return campaignJobStatus{State: jobRunning}, err
	}
	status, err := k.jobStatus(ctx, name+"-recall")
	if err != nil || status.State != jobAbsent {
		return status, err
	}
	if k.recallRecorded(name) {
		return campaignJobStatus{State: jobSucceeded}, nil
	}
	claim, err := k.recallClaim(ctx, args)
	if err != nil || claim == "" {
		return campaignJobStatus{State: jobAbsent}, err
	}
	return campaignJobStatus{State: jobFailed, Reason: "the prepared writer is absent; recover the same attempt from its retained claim"}, nil
}

func (k kubeCampaignCluster) recallLauncherRuns(name string) (bool, error) {
	lock, err := os.Open(filepath.Join(k.recallDir(name), recallLauncherLock))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Close() }()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

func (k kubeCampaignCluster) recallRecorded(name string) bool {
	record := filepath.Join(k.recallDir(name), "root", "recall", name)
	for _, file := range []string{campaignRecallFile, "recall.log"} {
		if _, err := os.Stat(filepath.Join(record, file)); err != nil {
			return false
		}
	}
	return true
}
