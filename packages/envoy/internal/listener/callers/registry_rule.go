package callers

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
)

// RegistryWriteRule decides who may write the Legion agent registry. It returns the text of a refusal,
// or the Legion project token that a daemon's write is held to. Both are empty for a caller without a
// broker token that the policy lets through, whose write no project bounds.
func RegistryWriteRule(r *http.Request, policy LegionKeyPolicy, logger *logging.Logger) (refusal, project string) {
	caller := AdmissionOf(r).Broker
	if caller == nil {
		if policy != LegionKeyEnforce {
			return "", ""
		}
		logger.Warn("listener: a caller without a broker token writes the Legion agent registry",
			RequestPath(r))
		return legionRegistryRefusal, ""
	}
	if daemonCaller(r) {
		if project := legionclaim.ProjectToken(caller.Projects[0]); project != "" {
			return "", project
		}
		logger.Warn("listener: broker token of a Legion daemon of no Legion project writes the Legion agent registry",
			slog.String("token_session", caller.Session),
			RequestPath(r))
		return fmt.Sprintf("this access token is the Legion daemon of project %s, which has no Legion project token, so it may not write the Legion agent registry", caller.Projects[0]), ""
	}
	logger.Warn("listener: broker token of a session writes the Legion agent registry",
		slog.String("token_session", caller.Session),
		RequestPath(r))
	return fmt.Sprintf("this access token acts as session %s, and a secrets-broker access token may not write the Legion agent registry", caller.Session), ""
}

const legionRegistryRefusal = "only a Legion daemon's own broker token may write the Legion agent registry"
