package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// The downloads follow skill://legion-worker/references/github-reads.md: each list read 100 a
// page, every page (gh api --paginate); a run's jobs from its jobs endpoint; no poll. The command
// reads a run once it has ended; it waits for nothing.

const repository = "cybermonklabs/legion"

// fetchRun downloads what the reader reads of one run into dir: jobs.json (the jobs API of the run's
// latest attempt, or of the attempt ref names), artifacts.json, artifacts/<name>/ (each bazel-bep-*
// artifact, unzipped) and joblogs/<job id>.txt (the cache lines of the log of each job whose artifact
// holds a member). It writes into <dir>.partial and renames that to dir at the end, so a download
// that stops leaves no directory that reads as a whole run. The artifacts are the run's latest
// uploads whatever attempt ref names: GitHub keeps one artifact of a name for a run, and a job-only
// re-run uploads over the earlier attempt's. So an attempt's own artifacts are only in a snapshot
// saved before the next re-run, and analyze reads each artifact only under the job whose run holds
// its Bazel command (artifact.resolve).
func fetchRun(dir string, ref runRef, wf *workflows, members map[string]member, stderr io.Writer) error {
	partial := dir + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(partial, jobLogsDir), 0o755); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "servicespilot: downloading run %s into %s\n", ref, dir)
	runPath := fmt.Sprintf("repos/%s/actions/runs/%d", repository, ref.ID)
	jobsPath := runPath + "/jobs?per_page=100"
	if ref.Attempt > 0 {
		jobsPath = fmt.Sprintf("%s/attempts/%d/jobs?per_page=100", runPath, ref.Attempt)
	}
	if err := ghTo(filepath.Join(partial, "jobs.json"), "api", "--paginate", jobsPath); err != nil {
		return err
	}
	if err := ghTo(filepath.Join(partial, "artifacts.json"), "api", "--paginate", runPath+"/artifacts?per_page=100"); err != nil {
		return err
	}
	names, err := bepArtifacts(filepath.Join(partial, "artifacts.json"))
	if err != nil {
		return err
	}
	artifacts := filepath.Join(partial, "artifacts")
	run := fmt.Sprint(ref.ID)
	switch len(names) {
	case 0:
		_, _ = fmt.Fprintf(stderr, "servicespilot: run %s has no bazel-bep-* artifact that has not expired\n", ref)
	case 1:
		// With one artifact, gh run download unzips it into -D itself, not into a directory named for it.
		err = ghTo("", "run", "download", run, "-R", repository, "-n", names[0], "-D", filepath.Join(artifacts, names[0]))
	default:
		err = ghTo("", "run", "download", run, "-R", repository, "-p", "bazel-bep-*", "-D", artifacts)
	}
	if err != nil {
		return err
	}
	r, err := loadRun(partial, ref, wf)
	if err != nil {
		return err
	}
	var jobs []int64
	for _, art := range r.Artifacts {
		bep, err := readBEP(filepath.Join(art.Dir, "bep.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		// Another attempt's files hold no result of a job this attempt lists: no log is read for them.
		if art.resolve(bep, wf) != "" || art.Job == nil || slices.Contains(jobs, art.Job.ID) {
			continue
		}
		if slices.ContainsFunc(bep.Results, func(res bepResult) bool { _, ok := members[res.Label]; return ok }) {
			jobs = append(jobs, art.Job.ID)
		}
	}
	slices.Sort(jobs)
	for _, job := range jobs {
		if err := fetchCacheLines(filepath.Join(partial, jobLogsDir, fmt.Sprintf("%d.txt", job)), job); err != nil {
			return err
		}
	}
	return os.Rename(partial, dir)
}

// bepArtifacts are the names of a run's bazel-bep-* artifacts that have not expired, from its
// artifacts API answer (one JSON object for each page).
func bepArtifacts(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(f)
	var names []string
	for {
		var page struct {
			Artifacts []struct {
				Name    string `json:"name"`
				Expired bool   `json:"expired"`
			} `json:"artifacts"`
		}
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, a := range page.Artifacts {
			if strings.HasPrefix(a.Name, "bazel-bep-") && !a.Expired && !slices.Contains(names, a.Name) {
				names = append(names, a.Name)
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

// fetchCacheLines keeps the lines of a job's log that say what its Bazel cache restores found
// (cacheLine). A log is megabytes, and those are its only lines the record reads.
func fetchCacheLines(path string, job int64) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	cmd := exec.Command("gh", "api", "--allow-escape-sequences", fmt.Sprintf("repos/%s/actions/jobs/%d/logs", repository, job))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = out.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = out.Close()
		return fmt.Errorf("gh api .../jobs/%d/logs: %w", job, err)
	}
	w := bufio.NewWriter(out)
	scanner := bufio.NewScanner(pipe)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		if cacheLine(scanner.Text()) {
			_, _ = w.WriteString(scanner.Text() + "\n")
		}
	}
	scanErr := scanner.Err()
	if scanErr != nil {
		_, _ = io.Copy(io.Discard, pipe)
	}
	waitErr := cmd.Wait()
	flushErr := w.Flush()
	closeErr := out.Close()
	switch {
	case waitErr != nil:
		return fmt.Errorf("gh api .../jobs/%d/logs: %w: %s", job, waitErr, strings.TrimSpace(stderr.String()))
	case scanErr != nil:
		return fmt.Errorf("the log of job %d: %w", job, scanErr)
	}
	return errors.Join(flushErr, closeErr)
}

// ghTo runs gh, its output into path ("" for none), and answers its error with what gh printed.
func ghTo(path string, args ...string) error {
	cmd := exec.Command("gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	var out *os.File
	if path != "" {
		var err error
		if out, err = os.Create(path); err != nil {
			return err
		}
		cmd.Stdout = out
	}
	err := cmd.Run()
	if out != nil {
		err = errors.Join(err, out.Close())
	}
	if err != nil {
		return fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
