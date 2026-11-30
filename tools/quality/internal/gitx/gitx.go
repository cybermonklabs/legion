// Package gitx runs git for the quality command: the one runner every package calls, the change
// between two commits, the content of paths at a commit, the base side's worktree and the fixed
// execution tree a prepush check builds the merge of a branch into its target in.
package gitx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// Run runs git with args in repo, stdin as its standard input (nil for none), until ctx ends, and
// returns its standard output. A failure names the command, its error and its standard error.
// git runs with this process's environment but for repositoryVariables, so a call from a git
// hook, where git exports GIT_DIR, reads and writes repo and no other.
func Run(ctx context.Context, repo string, stdin io.Reader, args ...string) ([]byte, error) {
	return output(ctx, repo, repoEnv(), stdin, args...)
}

// output is Run with env as git's whole environment (nil for this process's own): its standard
// output, or an error for any exit status but 0.
func output(ctx context.Context, repo string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	r, err := run(ctx, repo, env, stdin, args...)
	if err != nil {
		return nil, err
	}
	if r.ExitCode != 0 {
		return nil, fmt.Errorf("git %s: exit status %d: %s", strings.Join(args, " "), r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	return []byte(r.Stdout), nil
}

// run runs git with args in repo through proc.RunCommand, the quality command's one process
// runner, and returns what it did. An error is for a git that did not run to its end (it could
// not start, ctx ended it, or its output could not be read), naming the command and the reason;
// any exit status of a git that ran is the result's.
//
// proc.Command has no standard input, so stdin goes to a file of its own, and sh runs git with
// its input read from that file: `sh -c <script> <file> git -C <repo> <args>...` hands the file
// to the script as $0 and git's argv as "$@", so no argument is ever quoted into a script.
func run(ctx context.Context, repo string, env []string, stdin io.Reader, args ...string) (proc.CommandResult, error) {
	name := "git " + strings.Join(args, " ")
	argv := append([]string{"git", "-C", repo}, args...)
	if stdin != nil {
		file, err := os.CreateTemp("", "quality-git-stdin-*")
		if err != nil {
			return proc.CommandResult{}, fmt.Errorf("%s: write its standard input: %w", name, err)
		}
		defer func() {
			if err := os.Remove(file.Name()); err != nil {
				log.Printf("quality: remove %s: %v", file.Name(), err)
			}
		}()
		_, err = io.Copy(file, stdin)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return proc.CommandResult{}, fmt.Errorf("%s: write its standard input to %s: %w", name, file.Name(), err)
		}
		argv = append([]string{"sh", "-c", `exec "$@" <"$0"`, file.Name()}, argv...)
	}
	r, err := proc.RunCommand(ctx, proc.Command{ID: name, Args: argv, Env: env})
	if err != nil {
		return r, fmt.Errorf("%s: %w", name, err)
	}
	if r.Incomplete != "" {
		return r, fmt.Errorf("%s: %s: %s", name, r.Incomplete, strings.TrimSpace(r.Stderr))
	}
	return r, nil
}

// Change is one path a change adds, modifies, deletes or renames.
type Change struct {
	Status  byte   // 'A', 'M', 'D' or 'R'
	Path    string // the head path; for 'D', the base path
	OldPath string // for 'R' only
}

// Changes lists the paths head changes against base, as git diff -z --name-status -M
// --no-ext-diff lists them. A type change (T, such as a file that becomes a symbolic link) is a
// modification: the path is on both sides.
func Changes(ctx context.Context, repo, base, head string) ([]Change, error) {
	out, err := Run(ctx, repo, nil, "diff", "-z", "--name-status", "-M", "--no-ext-diff", base, head, "--")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(string(out), "\x00")
	if fields[len(fields)-1] != "" {
		return nil, fmt.Errorf("git diff -z: its output does not end in a NUL")
	}
	fields = fields[:len(fields)-1]
	var changes []Change
	for i := 0; i < len(fields); {
		status := fields[i]
		width := 2 // the status and its path; a rename has two paths
		if strings.HasPrefix(status, "R") {
			width = 3
		}
		if status == "" || i+width > len(fields) {
			return nil, fmt.Errorf("git diff -z: record %q at field %d is cut short", status, i)
		}
		switch status[0] {
		case 'A', 'M', 'D':
			changes = append(changes, Change{Status: status[0], Path: fields[i+1]})
		case 'T':
			changes = append(changes, Change{Status: 'M', Path: fields[i+1]})
		case 'R':
			changes = append(changes, Change{Status: 'R', Path: fields[i+2], OldPath: fields[i+1]})
		default:
			return nil, fmt.Errorf("git diff: status %q of %q is none of A, M, D, R and T", status, fields[i+1])
		}
		i += width
	}
	return changes, nil
}

// AddWorktree checks rev out, detached, into a new worktree at dir. The checkout of a partial
// clone fetches every blob it needs, so it can be slow: the context bounds it.
func AddWorktree(ctx context.Context, repo, rev, dir string) error {
	_, err := Run(ctx, repo, nil, "worktree", "add", "--detach", dir, rev)
	return err
}

// RemoveWorktree removes the worktree at dir and its registration, whatever it holds. It runs
// in a cleanup, after the report's deadline may have ended, so no context bounds it.
func RemoveWorktree(repo, dir string) error {
	_, err := Run(context.Background(), repo, nil, "worktree", "remove", "--force", dir)
	return err
}

// Commit is the SHA of the commit rev names.
func Commit(ctx context.Context, repo, rev string) (string, error) {
	out, err := Run(ctx, repo, nil, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s names no commit in %s: %w", rev, repo, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Blobs reads the content of each path at rev, in one git cat-file --batch. A path that rev does
// not hold as a file (absent, a directory or a submodule) is absent from the map. --batch reads
// one name a line, so a path that holds a newline is read by a git cat-file blob of its own.
func Blobs(ctx context.Context, repo, rev string, paths []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(paths))
	var batch []string
	var stdin bytes.Buffer
	for _, p := range paths {
		if strings.Contains(p, "\n") {
			content, err := Run(ctx, repo, nil, "cat-file", "blob", rev+":"+p)
			if err != nil {
				return nil, err
			}
			out[p] = content
			continue
		}
		batch = append(batch, p)
		stdin.WriteString(rev + ":" + p + "\n")
	}
	if len(batch) == 0 {
		return out, nil
	}
	answers, err := Run(ctx, repo, &stdin, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	// Each answer is "<object> missing" or "<oid> <type> <size>", the content and a newline.
	for _, p := range batch {
		end := bytes.IndexByte(answers, '\n')
		if end < 0 {
			return nil, fmt.Errorf("git cat-file --batch gave no answer for %s", p)
		}
		header := string(answers[:end])
		answers = answers[end+1:]
		if header == rev+":"+p+" missing" {
			continue
		}
		fields := strings.Fields(header)
		if len(fields) != 3 {
			return nil, fmt.Errorf("git cat-file --batch answered %q for %s", header, p)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || len(answers) < size+1 {
			return nil, fmt.Errorf("git cat-file --batch: the answer %q for %s is cut short", header, p)
		}
		if fields[1] == "blob" {
			out[p] = answers[:size:size]
		}
		answers = answers[size+1:]
	}
	return out, nil
}
