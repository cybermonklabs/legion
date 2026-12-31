package embedqueue

import (
	"context"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
)

const embedCanary = "dispatch embedqueue confirmation canary"

func confirmSoloFailure(ctx context.Context, deps Deps, group []pendingRow, rowErr error) bisectResult {
	reserveBackgroundTokens(ctx, deps, []string{embedCanary})
	_, canaryErr := deps.embedDocuments(ctx, []string{embedCanary})
	if canaryErr != nil {
		slog.Error("dispatch embedqueue: a known-good canary also failed right after this row's own failure - systemic, not this row's fault",
			"kind", group[0].kind, "id", group[0].id, "rowError", rowErr, "canaryError", canaryErr)
		if deps.pace != nil && embed.IsOutage(canaryErr) {
			deps.pace.BackOff()
		}
		return bisectResult{retry: group, throttled: embed.IsThrottled(canaryErr)}
	}
	slog.Error("dispatch embedqueue: a known-good canary embedded successfully right after this row's own failure - confirmed",
		"kind", group[0].kind, "id", group[0].id, "error", rowErr)
	return bisectResult{permanent: group}
}

func proveEmbedder(ctx context.Context, deps Deps) error {
	reserveBackgroundTokens(ctx, deps, []string{embedCanary})
	_, err := deps.embedDocuments(ctx, []string{embedCanary})
	return err
}
