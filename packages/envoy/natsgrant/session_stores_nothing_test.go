package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

var (
	subjectsOutsideTheTable = map[string][]string{
		bus.Stream:               bus.StreamCarriedSubjects(),
		native.MailboxStream:     {"notifications.envoy.mailbox.>"},
		native.RoleMailboxStream: {native.RoleMailboxPrefix + ">"},
		topology.ControlStream:   {"notifications.envoy.control.>"},
	}
	streamsNoCodeGivesSubjects = []string{natsgrant.HoldBarrierStream}
)

func storedByStream(t *testing.T) map[string][]string {
	t.Helper()
	stored := map[string][]string{}
	for _, store := range topology.Declared() {
		stored[store.Name()] = store.Config().Subjects
	}
	layout, err := natslayout.Declared(natslayout.StepContainment, natslayout.Inputs{})
	require.NoError(t, err)
	for _, account := range layout.StoreAccounts() {
		for _, stream := range account.JetStream.Streams {
			if stored[stream] != nil || slices.Contains(streamsNoCodeGivesSubjects, stream) {
				continue
			}
			stored[stream] = subjectsOutsideTheTable[stream]
			if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
				stored[stream] = []string{"$KV." + bucket + ".>"}
			}
			require.NotEmpty(t, stored[stream], "the test does not know what %s stores", stream)
		}
	}
	return stored
}

func storedBy(grant natsgrant.Permissions, stored map[string][]string) []string {
	var found []string
	for _, entry := range grant.Publish {
		for stream, subjects := range stored {
			for _, subject := range subjects {
				if natsgrant.SubjectsOverlap(entry, subject) {
					found = append(found, entry+" is stored by "+stream)
				}
			}
		}
	}
	return found
}

func TestASessionsGrantPublishesNothingThatIsStored(t *testing.T) {
	t.Parallel()
	stored := storedByStream(t)
	const operatorsMoveTool = "SessionMove"
	var builders []string
	for name, grant := range grantTable(t) {
		builder, _, _ := strings.Cut(name, "(")
		if !strings.Contains(builder, "Session") || builder == operatorsMoveTool {
			continue
		}
		builders = append(builders, builder)
		require.Empty(t, storedBy(grant, stored), name)
	}
	require.ElementsMatch(t, []string{"Session", "SessionPattern", "HeldSession", "RoleSession", "SessionWatch", "NativeSession"}, builders)

	presence, err := native.PresenceKeySubject("ses_a", "client-1")
	require.NoError(t, err)
	control, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	control.Publish = append(control.Publish, presence)
	require.Equal(t, []string{presence + " is stored by KV_" + native.PresenceBucket}, storedBy(control, stored), "control: a session that writes its own presence")
}
