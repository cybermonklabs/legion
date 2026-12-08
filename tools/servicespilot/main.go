// Command servicespilot writes services-pilot.md, the record of the services pilot (R4 and the
// services plan's "The pilot (R4)"). For each test action of the services
// class (each shard of each member that `bash bazel/services-inventory.sh --members` prints), in
// each configuration a test command of the runs read selected it in (an attempt of it ran there or
// not), it gives the action's executed results from the BEP of each run's bazel-bep-* artifacts,
// the parts of its services' start from its
// test.outputs/services-start.jsonl, its median with that start against half its size's limit, and
// its suite's work path from the run's jobs API, and decides whether the target moves or waits,
// with the bar that keeps it. Owned starts from at least two original CI rounds are required for every
// configuration/shard before either moves or waits can set a bar. Every distinct executed Bazel
// attempt stays in the median, failed retries included. Round identities come only from the
// original job after timestamp resolution, never the input aliases, job IDs or Bazel run numbers.
// A target that a line of bazel/go/services-r10-exceptions.txt names is
// excepted before any measurement: an image-subject test that keeps Docker in a no-sandbox target
// of its own and takes no service URL from the job, by the approved test-isolation spec version the
// line's hash names, so it owns no server and keeps none of the job's (R10's exceptions). Then it
// checks bazel/go/services-kept.txt against the targets the record names as waiting.
//
// Usage:
//
//	bash bazel/services-inventory.sh --members > members.tsv
//	go -C tools run ./servicespilot --runs <run id>... --members <file> --out <file>
//	    [--kept <file>] [--exceptions <file>] [--workflows <dir>] [--dir <dir>]
//
// --members is the inventory's member list: a label, a tab and comma-separated classes per line.
// --kept defaults to bazel/go/services-kept.txt. A missing kept file reads as empty.
// --exceptions defaults to bazel/go/services-r10-exceptions.txt: each line that does not start
// with # is <label> docker-subject sha256:<64 hex digits>. A missing exceptions file is empty.
// --workflows defaults to .github/workflows. The three defaults are relative to the checkout root.
// --dir saves downloads in <dir>/<run id>/. An existing jobs.json uses that saved snapshot without
// another download. Without --dir, the command removes its temporary downloads when it exits.
// `go -C tools` resolves relative argument paths from tools/.
//
// To retain two attempts of the same run, use <id>@<attempt> and --dir. Download each attempt
// before the next job-only re-run: bazel-test overwrites a re-run job's artifacts. Then read both
// saved snapshots together, for example --runs 123@1 123@2. GitHub cannot recover overwritten
// artifacts, so a missing historical snapshot cannot supply that earlier measurement. The reader
// counts each Bazel invocation once, by its BEP's uuid, however many snapshots hold it (123 and
// 123@2 of the same attempt, or the files a re-run carried from attempt 1 into 123@2), and only
// under the job whose run holds its start and each of its test attempts: files that a later
// attempt uploaded over an earlier one's are read under no job of the earlier attempt. The record
// names each copy it reads no result from. A suite run in which a job of the suite failed, was
// cancelled or had not ended reads no work path.
// Two invocations or jobs in one original run attempt are still one round; a carried job keeps
// its earlier run_id/run_attempt. Missing job identity supplies no qualifying owned round.
// No-service proof instead keeps its separate two-result minimum in configurations selected with
// no-test-services; untagged historical configurations remain diagnostic, not required proof.
//
// Exit codes: 0 a diagnostic record was written and the kept file agrees with it, NOT that every
// member qualified; 1 a measurement the reader refuses or a malformed exceptions line (no record
// is written), or kept disagreement (the record is written); 2 a usage error.
// Check a deciding record separately for completeness; the CLI also writes incomplete records.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = "usage: go -C tools run ./servicespilot --runs <run id>[@<attempt>]... --members <file> --out <file> [--kept <file>] [--exceptions <file>] [--workflows <dir>] [--dir <dir>]"

type options struct {
	runs       []runRef
	members    string
	out        string
	kept       string
	exceptions string
	workflows  string
	dir        string
}

// parseArgs reads the command line. --runs takes every argument after it up to the next flag, so
// the run ids are as many words as there are runs.
func parseArgs(args []string) (options, error) {
	var o options
	seen := map[runRef]bool{}
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		switch name {
		case "--runs":
			var ids []string
			if inline {
				ids = strings.Split(value, ",")
			}
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				ids = append(ids, args[i])
			}
			for _, id := range ids {
				ref, err := parseRunRef(id)
				if err != nil {
					return o, fmt.Errorf("--runs: %w", err)
				}
				if seen[ref] {
					return o, fmt.Errorf("--runs repeats %s: each attempt counts once", ref)
				}
				seen[ref] = true
				o.runs = append(o.runs, ref)
			}
		case "--members", "--out", "--kept", "--exceptions", "--workflows", "--dir":
			if !inline {
				if i+1 >= len(args) {
					return o, fmt.Errorf("%s needs a value", name)
				}
				i++
				value = args[i]
			}
			switch name {
			case "--members":
				o.members = value
			case "--out":
				o.out = value
			case "--kept":
				o.kept = value
			case "--exceptions":
				o.exceptions = value
			case "--workflows":
				o.workflows = value
			case "--dir":
				o.dir = value
			}
		default:
			return o, fmt.Errorf("%s is no flag of this command", args[i])
		}
	}
	switch {
	case len(o.runs) == 0:
		return o, errors.New("--runs names no run")
	case o.members == "":
		return o, errors.New("--members names no member list (bash bazel/services-inventory.sh --members prints it)")
	case o.out == "":
		return o, errors.New("--out names no file for the record")
	}
	return o, nil
}

func run(args []string, stdout, stderr io.Writer) int {
	o, err := parseArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "servicespilot: %v\n%s\n", err, usage)
		return 2
	}
	failures, err := pilot(o, args, stdout, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "servicespilot: %v\n", err)
		return 1
	}
	for _, failure := range failures {
		_, _ = fmt.Fprintf(stderr, "servicespilot: %s\n", failure)
	}
	if len(failures) > 0 {
		return 1
	}
	return 0
}

// refused is a measurement the reader does not take: each line names the run, the artifact and the
// target. No record is written over one.
type refused []string

func (r refused) Error() string {
	return fmt.Sprintf("the runs hold %d measurement(s) the pilot does not take, so no record is written:\n  %s", len(r), strings.Join(r, "\n  "))
}

// pilot reads the runs, writes the record and answers the kept file's disagreements with it.
func pilot(o options, args []string, stdout, stderr io.Writer) ([]string, error) {
	// The root holds the defaults and names the reader's commit; a run with each path given needs
	// no root, and its commit reads as unknown outside a checkout.
	root, rootErr := repositoryRoot()
	if rootErr != nil && (o.kept == "" || o.exceptions == "" || o.workflows == "") {
		return nil, rootErr
	}
	if o.kept == "" {
		o.kept = filepath.Join(root, "bazel", "go", "services-kept.txt")
	}
	if o.exceptions == "" {
		o.exceptions = filepath.Join(root, "bazel", "go", "services-r10-exceptions.txt")
	}
	if o.workflows == "" {
		o.workflows = filepath.Join(root, ".github", "workflows")
	}
	members, err := readMembers(o.members)
	if err != nil {
		return nil, err
	}
	kept, err := readKept(o.kept)
	if err != nil {
		return nil, err
	}
	excepted, err := readExceptions(o.exceptions)
	if err != nil {
		return nil, err
	}
	wf, err := loadWorkflows(o.workflows)
	if err != nil {
		return nil, err
	}
	dir := o.dir
	if dir == "" {
		if dir, err = os.MkdirTemp("", "servicespilot-"); err != nil {
			return nil, err
		}
		defer func() { _ = os.RemoveAll(dir) }()
	}
	index := memberIndex(members)
	var runs []*runData
	for _, ref := range o.runs {
		runDir := filepath.Join(dir, ref.String())
		if _, err := os.Stat(filepath.Join(runDir, "jobs.json")); errors.Is(err, os.ErrNotExist) {
			if err := fetchRun(runDir, ref, wf, index, stderr); err != nil {
				return nil, err
			}
		}
		r, err := loadRun(runDir, ref, wf)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	rec, err := analyze(runs, members, wf, excepted)
	if err != nil {
		return nil, err
	}
	rec.Command = "go -C tools run ./servicespilot " + strings.Join(args, " ")
	rec.Commit = readerCommit(root)
	if err := os.WriteFile(o.out, []byte(render(rec)), 0o644); err != nil {
		return nil, err
	}
	_, _ = fmt.Fprintf(stdout, "servicespilot: wrote %s: %d targets, %d waiting\n", o.out, len(rec.Decisions), len(rec.waiting()))
	return checkKept(filepath.Base(o.kept), kept, rec.waiting()), nil
}

// repositoryRoot is the nearest directory at or above the working directory that holds
// .github/workflows/ci.yaml.
func repositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".github", "workflows", "ci.yaml")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no directory at or above the working directory holds .github/workflows/ci.yaml; give --kept, --exceptions and --workflows")
		}
		dir = parent
	}
}

// readerCommit names the commit the reader was built from, for the record: the checkout's HEAD,
// and whether tools/servicespilot differs from it there.
func readerCommit(root string) string {
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil {
		return fmt.Sprintf("unknown (git rev-parse HEAD: %v)", err)
	}
	if root != "" {
		if changes, err := git("status", "--porcelain", "--", "tools/servicespilot"); err == nil && changes != "" {
			return head + ", with uncommitted changes to tools/servicespilot"
		}
	}
	return head
}
