package launchercmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchlauncher"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchdaemon"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/spf13/cobra"
)

const (
	fileLimit                   = 1_048_576
	launcherSocket              = "ENVOY_LAUNCHER_SOCKET"
	unmanaged                   = "not in a managed session (ENVOY_LAUNCHER_SOCKET is not set)"
	workerRight    clikit.Right = "worker"
	daemonRight    clikit.Right = "legion-architect"
	unknown                     = 75
)

func asProblem(err error) clikit.Problem {
	var command *clikit.CommandError
	if errors.As(err, &command) {
		return command.Problem
	}
	return clikit.Problem{Code: "COMMAND_FAILED", Detail: err.Error()}
}

func launcherError(err error) error {
	var command *clikit.CommandError
	if errors.As(err, &command) {
		return err
	}
	var launcher *dispatchlauncher.Error
	if errors.As(err, &launcher) {
		if launcher.ExitCode() == clikit.BadUsage {
			return clikit.Usage(launcher.Detail)
		}
		return clikit.Failure(clikit.Problem{Code: launcher.Code, Detail: launcher.Detail})
	}
	return clikit.Failure(asProblem(err))
}

func daemonError(err error) error {
	var refusal *dispatchdaemon.Error
	if !errors.As(err, &refusal) {
		return clikit.Failure(asProblem(err))
	}
	p := clikit.Problem{Code: refusal.Code, Detail: refusal.Detail}
	switch refusal.ExitCode {
	case clikit.BadUsage:
		return clikit.Usage(refusal.Detail)
	case unknown:
		return clikit.UnknownOutcome(unknown, p)
	default:
		return clikit.Failure(p)
	}
}

func managedSocket(cmd *cobra.Command, frame dispatchcli.Frame) (dispatchlauncher.Socket, error) {
	path := frame.Getenv(launcherSocket)
	if path == "" {
		code := "LAUNCHER_REQUIRED"
		if cmd.CommandPath() == "dispatch report" {
			machine, _ := cmd.Flags().GetBool("json")
			if !machine {
				code = cmd.CommandPath()
			}
		}
		return dispatchlauncher.Socket{}, clikit.Failure(clikit.Problem{Code: code, Detail: unmanaged})
	}
	return dispatchlauncher.Socket{Path: path}, nil
}

func agentIdentity(cmd *cobra.Command, frame dispatchcli.Frame) (launcherwire.AgentIdentity, dispatchlauncher.Socket, error) {
	socket, err := managedSocket(cmd, frame)
	if err != nil {
		return launcherwire.AgentIdentity{}, socket, err
	}
	session, err := frame.DetectedSession(cmd.Context())
	if err != nil {
		return launcherwire.AgentIdentity{}, socket, launcherError(err)
	}
	ctx, cancel := context.WithCancelCause(cmd.Context())
	defer cancel(nil)
	timer := frame.Clock().After(35 * time.Second)
	go func() {
		select {
		case <-timer:
			cancel(context.DeadlineExceeded)
		case <-ctx.Done():
		}
	}()
	identity, err := dispatchlauncher.AgentView(ctx, socket, session)
	if err != nil {
		return identity, socket, launcherError(err)
	}
	return identity, socket, nil
}

type doFunc func(*http.Request) (*http.Response, error)

func (f doFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func dispatchTransport(frame dispatchcli.Frame, cmd *cobra.Command, session string) dispatchlauncher.Doer {
	return doFunc(func(req *http.Request) (*http.Response, error) {
		req.Header.Set("User-Agent", userAgent(cmd, frame))
		return frame.DispatchDoer(session).Do(req)
	})
}

func userAgent(cmd *cobra.Command, frame dispatchcli.Frame) string {
	if value := frame.UserAgent(cmd.CommandPath()); value != "" {
		return value
	}
	return clikit.UserAgent(cmd, cmd.Root().Version)
}

func newDaemonClient(cmd *cobra.Command, frame dispatchcli.Frame) dispatchdaemon.Client {
	return dispatchdaemon.Client{Getenv: frame.Getenv, Clock: frame.Clock(), UserAgent: userAgent(cmd, frame), Files: frame}
}

func inputFlags(cmd *cobra.Command, name, text string) {
	cmd.Flags().String(name, "", text)
	cmd.Flags().String(name+"-file", "", "Read --"+name+" from a file, or use - for stdin")
	cmd.MarkFlagsMutuallyExclusive(name, name+"-file")
}

func given(cmd *cobra.Command, name string) *string {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	value, _ := cmd.Flags().GetString(name)
	return &value
}

func daemonInput(cmd *cobra.Command, flag string) dispatchdaemon.Input {
	return dispatchdaemon.Input{Inline: given(cmd, flag), File: given(cmd, flag+"-file")}
}

func readBody(cmd *cobra.Command, frame dispatchcli.Frame) ([]byte, error) {
	if value := given(cmd, "body"); value != nil {
		return []byte(*value), nil
	}
	if file := given(cmd, "body-file"); file != nil {
		data, err := frame.ReadFile(*file, fileLimit)
		if err != nil {
			return nil, clikit.Usage(fmt.Sprintf("Cannot read --body-file: %v", err))
		}
		if len(data) > fileLimit {
			return nil, clikit.Usage(fmt.Sprintf("--body-file exceeds the %d byte limit.", fileLimit))
		}
		return data, nil
	}
	return nil, clikit.Usage("Give --body JSON or --body-file PATH.")
}

func emitValue(cmd *cobra.Command, out *clikit.Output, kind clikit.Kind, value any, text string) error {
	body, err := json.Marshal(value)
	if err != nil {
		return clikit.Failure(clikit.Problem{Code: "INVALID_ANSWER", Detail: "Cannot encode the result."})
	}
	return out.Write(cmd.OutOrStdout(), kind, append(body, '\n'), text)
}

func emitDaemon(cmd *cobra.Command, out *clikit.Output, body []byte, err error) error {
	if err != nil {
		return daemonError(err)
	}
	return out.Write(cmd.OutOrStdout(), clikit.Resource, body, string(body)+"\n")
}
