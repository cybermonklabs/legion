package natsgrant_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestOnlyDispatchsGrantReachesTheRoomSubjects(t *testing.T) {
	require.Equal(t, "dispatch.rooms.", bus.RoomSubjectPrefix)
	for name, grant := range grantTable(t) {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, roomGrantProblem(name, grant, strings.HasPrefix(name, "Dispatch(")))
		})
	}

	for _, row := range []struct {
		entry   string
		reaches bool
	}{
		{">", true},
		{"dispatch.>", true},
		{"*.rooms.>", true},
		{"dispatch.rooms.*.k", true},
		{"dispatch.roomsx.>", false},
		{"notifications.>", false},
		{"_INBOX.>", false},
	} {
		t.Run("control/"+row.entry, func(t *testing.T) {
			grant := natsgrant.Permissions{Publish: []string{"notifications.>"}, Subscribe: []string{row.entry}}
			err := roomGrantProblem(row.entry, grant, false)
			if row.reaches {
				require.ErrorContains(t, err, fmt.Sprintf("subscribe allow entry %q overlaps dispatch.rooms.>", row.entry))
			} else {
				require.NoError(t, err)
			}
		})
	}

	for _, row := range []struct {
		name      string
		grant     natsgrant.Permissions
		direction string
	}{
		{"empty publish", natsgrant.Permissions{Subscribe: []string{"_INBOX.>"}}, "publish"},
		{"empty subscribe", natsgrant.Permissions{Publish: []string{"notifications.>"}}, "subscribe"},
		{"blank entry", natsgrant.Permissions{Publish: []string{"notifications.>"}, Subscribe: []string{"_INBOX.>", " \t"}}, "subscribe"},
	} {
		t.Run("control/"+row.name, func(t *testing.T) {
			require.EqualError(t, roomGrantProblem(row.name, row.grant, false), row.name+": open "+row.direction+" direction")
		})
	}
}

func roomGrantProblem(name string, grant natsgrant.Permissions, dispatch bool) error {
	if direction, open := natsgrant.OpenDirection(grant); open {
		return fmt.Errorf("%s: open %s direction", name, direction)
	}
	for _, direction := range []struct {
		name   string
		allow  []string
		admits func(subject string) bool
	}{
		{"publish", grant.Publish, func(subject string) bool { return publishes(grant, subject) }},
		{"subscribe", grant.Subscribe, func(subject string) bool { return admitsPlain(grant, subject) }},
	} {
		if !dispatch {
			if reach := reachingEntries(direction.allow, "dispatch.rooms.>"); len(reach) > 0 {
				return fmt.Errorf("%s: %s allow entry %q overlaps dispatch.rooms.>", name, direction.name, reach[0])
			}
			continue
		}
		for _, subject := range []string{"dispatch.rooms.d.k", "dispatch.rooms.d.k.r"} {
			if !direction.admits(subject) {
				return fmt.Errorf("%s: %s does not admit %q", name, direction.name, subject)
			}
		}
	}
	return nil
}
