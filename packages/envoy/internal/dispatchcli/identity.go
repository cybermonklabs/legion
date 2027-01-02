package dispatchcli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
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

type sessionRule int

const (
	hostedSession sessionRule = iota
	anySession
	namedSession
)

var hostlessTools = map[string]sessionRule{
	"dispatch_api":      anySession,
	"dispatch_read":     anySession,
	"dispatch_search":   anySession,
	"dispatch_whoami":   anySession,
	"dispatch_artifact": namedSession,
	"dispatch_doc_edit": namedSession,
}

func sessionRuleOf(tool string) sessionRule {
	if tool == "" {
		return anySession
	}
	return hostlessTools[tool]
}

const (
	noHost         = "DISPATCH_HOST is not set. The host plugin sets it in an agent's shell. From an agent's session, send the command as a bash call. To run dispatch by hand, set DISPATCH_HOST, and set DISPATCH_SESSION_ID to the id of your own session."
	noNamedSession = "DISPATCH_SESSION_ID names no session. With no host, a write acts as the session DISPATCH_SESSION_ID names."
)

func jsonString(value string) string {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	return strings.TrimSuffix(text.String(), "\n")
}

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

func (x *commandExec) identityLast(ctx context.Context, tool string, err error) error {
	var exit ExitCode
	if tool == "" || x.sessionless || err != nil && !errors.As(err, &exit) {
		return err
	}
	if _, refusal := x.Session(ctx); refusal != nil {
		x.notices = nil
		return refusal
	}
	return err
}

func (x *commandExec) readIdentity(ctx context.Context) (Identity, error) {
	socket := x.Getenv(launcherwire.SocketVariable)
	managed := ""
	if socket != "" && !x.DryRun() {
		session, err := x.launcherIdentity(ctx, socket)
		if err != nil {
			return Identity{}, clikit.Failure(clikit.Problem{Code: "LAUNCHER_IDENTITY", Detail: err.Error()})
		}
		managed = session
	}
	host := terminalHost(x.getenv, agentsession.ProcessAncestry)
	terminal, variable, known := sessionOfHost(host, x.getenv)
	hostless := x.rule != hostedSession && host == ""
	if socket != "" {
		hostless = !known
	}
	switch {
	case hostless:
		host, terminal = "", strings.TrimSpace(x.Getenv("DISPATCH_SESSION_ID"))
	case host == "":
		return Identity{}, clikit.Usage(noHost)
	case !known:
		return Identity{}, clikit.Usage(fmt.Sprintf("DISPATCH_HOST is %s, not omp, claude or codex.", jsonString(host)))
	case terminal == "" && socket == "":
		return Identity{}, clikit.Usage(fmt.Sprintf("%s is not set, so this call has no session to act as. The host plugin sets it in an agent's shell.", variable))
	}
	if managed != "" && terminal != "" && !strings.EqualFold(managed, terminal) {
		return Identity{}, clikit.Failure(clikit.Problem{Code: "SESSION_CONFLICT", Detail: fmt.Sprintf("The launcher session %q differs from the terminal session %q.", managed, terminal)})
	}
	session, source := terminal, Terminal
	if managed != "" {
		session, source = managed, Launcher
	}
	if session == "" {
		if hostless && x.rule == namedSession && socket == "" {
			return Identity{}, clikit.Usage(noNamedSession)
		}
		return Identity{Source: NoSession, Host: host}, nil
	}
	title := x.Getenv("DISPATCH_SESSION_TITLE")
	if title == "" {
		if dir, err := sessionDirectory(stateRoot(x.getenv), session); err == nil {
			value, _ := os.ReadFile(filepath.Join(dir, "title"))
			title = string(value)
		}
	}
	return Identity{Session: session, Source: source, Title: title, Host: host}, nil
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
	if host == "" {
		return strings.TrimSpace(getenv("DISPATCH_SESSION_ID")), nil
	}
	session, _, known := sessionOfHost(host, getenv)
	if !known {
		return "", clikit.Failure(clikit.Problem{Code: "UNKNOWN_DISPATCH_HOST", Detail: fmt.Sprintf("DISPATCH_HOST is %q. Choose omp, claude, or codex.", host)})
	}
	return session, nil
}

func sessionOfHost(host string, getenv func(string) string) (session, variable string, known bool) {
	switch host {
	case "omp":
		return strings.TrimSpace(getenv("DISPATCH_SESSION_ID")), "DISPATCH_SESSION_ID", true
	case "claude":
		return cmp.Or(strings.TrimSpace(getenv("ENVOY_SESSION_ID")), strings.TrimSpace(getenv("CLAUDE_CODE_SESSION_ID"))), "ENVOY_SESSION_ID or CLAUDE_CODE_SESSION_ID", true
	case "codex":
		return cmp.Or(strings.TrimSpace(getenv("AGENT_SESSION_OMP_ID")), strings.TrimSpace(getenv("CODEX_THREAD_ID"))), "CODEX_THREAD_ID", true
	}
	return "", "", false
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
