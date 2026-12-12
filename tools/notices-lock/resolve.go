package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// lsRemoteArgs are the arguments of the git command that lists the tag of src, and the commit an
// annotated tag peels to, from the repository at base+<repo>.git.
func lsRemoteArgs(base string, src source) []string {
	ref := "refs/tags/" + src.tag
	return []string{"ls-remote", base + src.repo + ".git", ref, ref + "^{}"}
}

// resolve answers the commit the tag of src names.
func (w *writer) resolve(ctx context.Context, src source) (string, error) {
	args := lsRemoteArgs(w.gitBase, src)
	command := shellLine(append([]string{"git"}, args...))
	out, err := runGit(ctx, args...)
	if err == nil {
		var commit string
		if commit, err = peel(out, src.tag); err == nil {
			fmt.Fprintf(w.log, "notices-lock: %s: commit %s\n", command, commit)
			return commit, nil
		}
	}
	return "", fmt.Errorf("%s: %w", command, err)
}

// lsRemoteLine is a line git ls-remote prints: a 40-hex object id, a tab and a ref.
var lsRemoteLine = regexp.MustCompile(`^([0-9a-f]{40})\t(\S+)$`)

// peel answers the commit that out, what git ls-remote printed, names for tag. A lightweight tag's
// ref names the commit itself. An annotated tag's ref names the tag object, and the listing names
// the commit that object peels to as the ref with ^{} after it, which is the answer. A ref listed
// with two different objects is refused, and so is a listing that names neither ref, or the peeled
// ref alone. git ls-remote matches a pattern against the end of a ref, at a / boundary, so it can
// also list a ref that only ends with the tag's, such as refs/heads/refs/tags/<tag>: such a line
// answers for another ref and is passed over.
func peel(out []byte, tag string) (string, error) {
	ref := "refs/tags/" + tag
	var direct, peeled string
	for line := range strings.Lines(string(out)) {
		m := lsRemoteLine.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if m == nil {
			return "", fmt.Errorf("git ls-remote printed %q, which is no line of a 40-hex object id, a tab and a ref", line)
		}
		var answer *string
		switch m[2] {
		case ref:
			answer = &direct
		case ref + "^{}":
			answer = &peeled
		default:
			continue
		}
		if *answer != "" && *answer != m[1] {
			return "", fmt.Errorf("git ls-remote listed %s as two objects, %s and %s", m[2], *answer, m[1])
		}
		*answer = m[1]
	}
	switch {
	case peeled != "" && direct == "":
		return "", fmt.Errorf("git ls-remote listed %s^{} without %s", ref, ref)
	case peeled != "":
		return peeled, nil
	case direct != "":
		return direct, nil
	}
	return "", fmt.Errorf("git ls-remote listed no %s", ref)
}

// runGit runs git with args and answers what it printed on its standard output. It runs in /, so it
// finds no repository and no repository's configuration, with gitEnv, so no configuration of the
// machine or the user reaches it either: a url.<base>.insteadOf of any of them would point the read
// at another repository than the one the lock names. It runs in a process group of its own, which a
// cancelled context kills whole, the git-remote-https it starts with it.
func runGit(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = "/"
	cmd.Env = gitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.Join(strings.Fields(stderr.String()), " "))
	}
	return stdout.Bytes(), nil
}

// gitEnv is this process's environment without its GIT_ variables, with git's system and user
// configuration files off, its terminal prompt refused and its messages in English.
func gitEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
}

// plainWord is a word sh reads as itself, with no quotes.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9._/:@=+-]+$`)

// shellLine writes args as one sh command line, quoting each word that sh would not read as itself.
func shellLine(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		if plainWord.MatchString(arg) {
			words[i] = arg
		} else {
			words[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}
