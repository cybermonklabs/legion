//go:build natslive

package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// copyTTLEnv names the TTL, a Go duration above 0 and at most native.FanoutCopyTTL, that this build
// takes session copies to live (catchup.SetCopyTTL), so it runs beside the rig's fan-out, whose
// copies expire within a case.
const copyTTLEnv = "ENVOY_CATCHUP_TEST_COPY_TTL"

func init() { testSettings = readCopyTTL }

// readCopyTTL gives config the copy TTL environ's last copyTTLEnv names, and refuses one that is not
// a Go duration above 0 and at most native.FanoutCopyTTL; it leaves config as it is where environ
// names none.
func readCopyTTL(environ []string, config *catchup.Config) error {
	raw, ok := "", false
	for _, entry := range environ {
		if value, found := strings.CutPrefix(entry, copyTTLEnv+"="); found {
			raw, ok = value, true
		}
	}
	if !ok {
		return nil
	}
	longest, err := time.ParseDuration(native.FanoutCopyTTL)
	if err != nil {
		return fmt.Errorf("native.FanoutCopyTTL %q: %w", native.FanoutCopyTTL, err)
	}
	ttl, err := time.ParseDuration(raw)
	if err != nil || ttl <= 0 || ttl > longest {
		return fmt.Errorf("invalid %s %q: want a Go duration above 0 and at most %s", copyTTLEnv, raw, native.FanoutCopyTTL)
	}
	catchup.SetCopyTTL(config, ttl)
	config.Logger.Warn("catch-up test build: settings from its environment", copyTTLEnv, ttl.String())
	return nil
}
