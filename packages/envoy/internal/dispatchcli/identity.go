package dispatchcli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/launcherwire"
)

func (f *runtimeFrame) DetectedSession(context.Context) (string, error) {
	return terminalIdentity(f.getenv, agentsession.ProcessAncestry)
}

func (x *commandExec) Session(ctx context.Context) (Identity, error) {
	if x.sessionless {
		return Identity{Source: NoSession}, nil
	}
	if x.identity == nil {
		x.identity = sync.OnceValues(func() (Identity, error) { return x.readIdentity(ctx) })
	}
	return x.identity()
}

func (x *commandExec) readIdentity(ctx context.Context) (Identity, error) {
	source := Terminal
	terminal, err := x.DetectedSession(ctx)
	if err != nil {
		return Identity{}, err
	}
	session := terminal
	if socket := x.Getenv(launcherwire.SocketVariable); socket != "" && !x.DryRun() {
		managed, err := x.launcherIdentity(ctx, socket)
		if err != nil {
			return Identity{}, clikit.Failure(clikit.Problem{Code: "LAUNCHER_IDENTITY", Detail: err.Error()})
		}
		if terminal != "" && !strings.EqualFold(managed, terminal) {
			return Identity{}, clikit.Failure(clikit.Problem{Code: "SESSION_CONFLICT", Detail: fmt.Sprintf("The launcher session %q differs from the terminal session %q.", managed, terminal)})
		}
		session, source = managed, Launcher
	}
	if session == "" {
		return Identity{Source: NoSession}, nil
	}
	title := x.Getenv("DISPATCH_SESSION_TITLE")
	if title == "" {
		if dir, err := sessionDirectory(stateRoot(x.getenv), session); err == nil {
			value, _ := os.ReadFile(filepath.Join(dir, "title"))
			title = string(value)
		}
	}
	return Identity{Session: session, Source: source, Title: title}, nil
}

func (x *commandExec) launcherIdentity(parent context.Context, socket string) (string, error) {
	ctx, cancel := withClockTimeout(parent, x.clock, 5*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return "", fmt.Errorf("could not open the launcher socket: %w", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	requestID, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	if err := json.NewEncoder(conn).Encode(launcherwire.AgentRequest{ID: requestID.String()}); err != nil {
		return "", fmt.Errorf("could not ask the launcher for its session: %w", err)
	}
	const answerLimit = 65_536
	line, err := bufio.NewReader(io.LimitReader(conn, answerLimit+1)).ReadBytes('\n')
	if len(line) > answerLimit {
		return "", fmt.Errorf("launcher identity reply exceeds %d bytes", answerLimit)
	}
	if err != nil {
		return "", fmt.Errorf("could not read the launcher session: %w", err)
	}
	answer, err := launcherwire.DecodeAgentAnswer(line)
	if err != nil {
		return "", err
	}
	identity, ok := answer.(launcherwire.AgentIdentity)
	if !ok || identity.ID != requestID.String() || identity.Session == "" {
		return "", fmt.Errorf("the launcher did not identify the session for this request")
	}
	return identity.Session, nil
}

func terminalIdentity(getenv func(string) string, ancestry agentsession.Ancestry) (string, error) {
	host := terminalHost(getenv, ancestry)
	switch host {
	case "omp":
		return strings.TrimSpace(getenv("DISPATCH_SESSION_ID")), nil
	case "claude":
		return cmp.Or(strings.TrimSpace(getenv("ENVOY_SESSION_ID")), strings.TrimSpace(getenv("CLAUDE_CODE_SESSION_ID"))), nil
	case "codex":
		return cmp.Or(strings.TrimSpace(getenv("AGENT_SESSION_OMP_ID")), strings.TrimSpace(getenv("CODEX_THREAD_ID"))), nil
	case "":
		return strings.TrimSpace(getenv("DISPATCH_SESSION_ID")), nil
	default:
		return "", clikit.Failure(clikit.Problem{Code: "UNKNOWN_DISPATCH_HOST", Detail: fmt.Sprintf("DISPATCH_HOST is %q. Choose omp, claude, or codex.", host)})
	}
}

func terminalHost(getenv func(string) string, ancestry agentsession.Ancestry) string {
	if getenv("LEGION_CODEX_THREAD_FILE") != "" || getenv("LEGION_CODEX_PANE_RECEIPT") != "" {
		return "codex"
	}
	host := strings.TrimSpace(getenv("DISPATCH_HOST"))
	child := getenv("CLAUDE_CODE_CHILD_SESSION") == "1"
	if getenv("CODEX_THREAD_ID") != "" {
		if host == "" && !child || host == "codex" && !child {
			return "codex"
		}
		detected := agentsession.Detect(nil, ancestry)
		if detected.Harness != "" {
			return string(detected.Harness)
		}
	}
	if host == "" && child {
		return "claude"
	}
	return host
}

func tradeIdentity(session string) string {
	id, _ := agentsession.SessionID(session)
	return id
}
