package launchercmd

import (
	"context"

	"github.com/sjawhar/envoy/dispatchlauncher"
)

// Frame supplies the dependencies of a Dispatch invocation.
// DispatchDoer returns a lazy one-exchange transport with the worker's login for a named session and the caller's login without a launcher lookup for an empty session.
// DispatchURL returns the Dispatch base URL.
// DetectedSession returns the session found by Dispatch's session detection or an empty string.
// ReadFile reads a path or stdin for - and returns up to limit+1 bytes, including one byte to detect overflow.
// CheckOperation checks the public or internal OpenAPI index for the route and query keys and returns the frame's problem on refusal.
// Clock supplies each launcher and daemon timeout.
// Getenv returns the launcher socket, daemon URL or process key settings.
// UserAgent returns the value for the full command path or an empty string to use the program default.
type Frame interface {
	DispatchDoer(session string) dispatchlauncher.Doer
	DispatchURL() string
	DetectedSession(context.Context) (string, error)
	ReadFile(path string, limit int64) ([]byte, error)
	CheckOperation(ctx context.Context, session, method, pathTemplate string, queryKeys ...string) error
	Clock() dispatchlauncher.Clock
	Getenv(name string) string
	UserAgent(commandPath string) string
}
