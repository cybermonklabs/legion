package gitx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/tools/quality/internal/process"
)

func Run(ctx context.Context, repo string, stdin io.Reader, args ...string) ([]byte, error) {
	var err error
	if repo, err = filepath.Abs(repo); err != nil {
		return nil, err
	}
	cmd := process.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	cmd.Dir = repo
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

type Change struct {
	Status  byte
	Path    string
	OldPath string
}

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
		width := 2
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

func AddWorktree(ctx context.Context, repo, rev, dir string) error {
	_, err := Run(ctx, repo, nil, "worktree", "add", "--detach", dir, rev)
	return err
}

func RemoveWorktree(ctx context.Context, repo, dir string) error {
	_, err := Run(ctx, repo, nil, "worktree", "remove", "--force", dir)
	return err
}

func Commit(ctx context.Context, repo, rev string) (string, error) {
	out, err := Run(ctx, repo, nil, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s names no commit in %s: %w", rev, repo, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func HoldsCommit(ctx context.Context, repo, rev string) bool {
	abs, err := filepath.Abs(repo)
	if err != nil {
		return false
	}
	cmd := process.CommandContext(ctx, "git", "-C", abs, "cat-file", "-e", rev+"^{commit}")
	cmd.Dir = abs
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	return cmd.Run() == nil
}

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
