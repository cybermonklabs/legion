//go:build testhooks

package docs

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
)

// SetRoomFaults replaces the room coordination faults of a service with test hooks enabled.
func (s *Service) SetRoomFaults(settings roombus.FaultSettings) error {
	if s.roomFaults == nil {
		return ErrTestHooksOff
	}
	if err := CheckLegacyRoomChannels(settings.DropLegacy); err != nil {
		return err
	}
	return s.roomFaults.Set(settings)
}

// CheckLegacyRoomChannels refuses a name that is no PostgreSQL channel of the document rooms.
func CheckLegacyRoomChannels(names []string) error {
	for _, channel := range names {
		if channel != documentAwarenessChannel {
			return fmt.Errorf("dispatch: unknown legacy room channel %q", channel)
		}
	}
	return nil
}

// RoomFaultState reports the active room coordination faults and held message count.
func (s *Service) RoomFaultState() roombus.FaultState {
	return s.roomBus.FaultState()
}
