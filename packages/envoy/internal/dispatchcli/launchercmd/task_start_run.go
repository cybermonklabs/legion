package launchercmd

import (
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchlauncher"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/spf13/cobra"
)

func runTaskStart(cmd *cobra.Command, frame dispatchcli.Frame, out *clikit.Output) error {
	socket, err := managedSocket(cmd, frame)
	if err != nil {
		return err
	}
	detected, err := frame.DetectedSession(cmd.Context())
	if err != nil {
		return launcherError(err)
	}
	var transport dispatchlauncher.Doer
	do := doFunc(func(req *http.Request) (*http.Response, error) {
		if transport == nil {
			session, err := url.PathUnescape(path.Base(path.Dir(req.URL.EscapedPath())))
			if err != nil {
				return nil, &dispatchlauncher.Error{Code: "TASK_START_INVALID_URL", Detail: "Cannot read the session from the task URL."}
			}
			if err := frame.CheckOperation(req.Context(), session, http.MethodGet, taskRoute, "reported"); err != nil {
				problem := asProblem(err)
				return nil, &dispatchlauncher.Error{Code: problem.Code, Detail: problem.Detail}
			}
			transport = dispatchTransport(frame, cmd, session)
		}
		return transport.Do(req)
	})
	result, err := dispatchlauncher.TaskStart(cmd.Context(), socket, detected, frame.DispatchURL(), do, frame.Clock())
	if err != nil {
		return launcherError(err)
	}
	text := result.Text
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	value := struct {
		Task launcherwire.TaskStarted `json:"task"`
		Text string                   `json:"text"`
	}{result.Task, result.Text}
	return emitValue(cmd, out, clikit.Composite, value, text)
}
