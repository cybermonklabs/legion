package commentcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

const (
	sendToAgentTool  = "dispatch_send_to_agent"
	agentCommentStep = "create-agent-comment"
)

func requireAgentRoute(ctx context.Context, x dispatchcli.Exec) error {
	route, ok := agentCommentRoute()
	if !ok {
		return fmt.Errorf("%s declares no %s step", sendToAgentTool, agentCommentStep)
	}
	if route.Document == tools.Unlisted {
		return nil
	}
	body, served, err := x.OpenAPI(ctx, route.Document)
	if err != nil || !served {
		return err
	}
	document, err := dispatchclient.ParseDocument(body)
	if err != nil {
		return err
	}
	if _, found := document.Operation(route.Method, route.Path); found {
		return nil
	}
	return clikit.Failure(clikit.Problem{
		Code:    "SERVER_LACKS_OPERATION",
		Applied: clikit.AppliedNo,
		Detail:  fmt.Sprintf("the server's OpenAPI document does not declare %s %s", route.Method, route.Path),
	})
}

func agentCommentRoute() (tools.Route, bool) {
	declaration, ok := tools.Lookup(sendToAgentTool)
	if !ok {
		return tools.Route{}, false
	}
	for _, step := range declaration.Steps {
		if step.Name == agentCommentStep {
			return step.Route, true
		}
	}
	return tools.Route{}, false
}
