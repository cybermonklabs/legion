package dispatchcli

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentsession"
)

func (x *commandExec) Origin(ctx context.Context) (Origin, error) {
	identity, err := x.Session(ctx)
	if err != nil {
		return Origin{}, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return Origin{}, err
	}
	machine := x.Getenv("ENVOY_MACHINE_ID")
	if machine == "" {
		machine, _ = os.Hostname()
	}
	origin := Origin{Cwd: cwd, Machine: machine, SessionID: identity.Session, SessionTitle: identity.Title}
	if x.sessionless {
		return origin, nil
	}
	origin.Host = terminalHost(x.getenv, agentsession.ProcessAncestry)
	if pane := x.Getenv("TMUX_PANE"); pane != "" && !x.DryRun() {
		socket, _, _ := strings.Cut(x.Getenv("TMUX"), ",")
		if socket != "" {
			var result string
			result, _ = x.tmuxDisplay(ctx, cwd, socket, pane)
			parts := strings.Fields(result)
			if len(parts) == 2 {
				origin.Tmux, origin.Pane = parts[0], parts[1]
			}
		}
	}
	return origin, nil
}

func (f *runtimeFrame) tmuxDisplay(ctx context.Context, cwd, socket, pane string) (string, error) {
	return f.runLocal(ctx, time.Second, cwd, "tmux", "-u", "-S", socket, "display-message", "-p", "-t", pane, "#S:#I.#P #{pane_id}")
}

func (f *runtimeFrame) runLocal(ctx context.Context, limit time.Duration, cwd, program string, args ...string) (string, error) {
	ctx, cancel := withClockTimeout(ctx, f.clock, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = cwd
	out, err := cmd.Output()
	return string(out), err
}

var githubRemote = regexp.MustCompile(`(?i)^(?:https://(?:[^@/\s]+@)?github\.com/|ssh://git@github\.com/|git@github\.com:)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+?)(?:\.git)?/?$`)

func (x *commandExec) CwdRepo(ctx context.Context) (string, bool) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", false
	}
	out, err := x.runLocal(ctx, 5*time.Second, cwd, "jj", "git", "remote", "list")
	if err == nil {
		out = selectRemote(out)
	} else {
		out, err = x.runLocal(ctx, 5*time.Second, cwd, "git", "remote", "get-url", "origin")
		if err != nil {
			return "", false
		}
	}
	matched := githubRemote.FindStringSubmatch(strings.TrimSpace(out))
	if matched == nil {
		return "", false
	}
	return strings.ToLower(matched[1]), true
}

func selectRemote(out string) string {
	var other string
	count := 0
	for line := range strings.SplitSeq(out, "\n") {
		parts := strings.Fields(line)
		if len(parts) < 2 || parts[0] == "upstream" {
			continue
		}
		if parts[0] == "origin" {
			return parts[1]
		}
		other = parts[1]
		count++
	}
	if count == 1 {
		return other
	}
	return ""
}
