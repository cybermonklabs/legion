package logread

import (
	"fmt"

	"github.com/nats-io/nats.go/jetstream"
)

// CheckSettings refuses log settings that allow removal other than by age.
func CheckSettings(cfg jetstream.StreamConfig) error {
	switch {
	case !cfg.DenyDelete:
		return fmt.Errorf("log setting deny_delete must be true")
	case !cfg.DenyPurge:
		return fmt.Errorf("log setting deny_purge must be true")
	case cfg.AllowMsgTTL:
		return fmt.Errorf("log setting allow_msg_ttl must be false")
	case cfg.Retention != jetstream.LimitsPolicy:
		return fmt.Errorf("log setting retention must be limits")
	case cfg.Discard != jetstream.DiscardNew:
		return fmt.Errorf("log setting discard must be new")
	case cfg.MaxMsgsPerSubject != -1 && cfg.MaxMsgsPerSubject != 0:
		return fmt.Errorf("log setting max_msgs_per_subject must be unlimited")
	}
	return nil
}
