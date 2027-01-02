package topology

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

// Captures returns the subjects that the hub's stream captures, and nil where the hub does not hold it.
func Captures(ctx context.Context, conn Requester, stream string) ([]string, error) {
	held, found, code, err := readConfig(ctx, conn, streamInfoSubject(stream), errCodeStreamNotFound)
	eventline.APIErrorCode("Captures", "STREAM.INFO", code)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", named(stream, ""), err)
	}
	if !found {
		return nil, nil
	}
	config, err := legacyConfig[nats.StreamConfig](held.config)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", named(stream, ""), err)
	}
	return config.Subjects, nil
}
