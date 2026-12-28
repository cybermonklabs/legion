package dispatchneeds_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatchneeds"
	"github.com/sjawhar/envoy/natsgrant"
)

func programs(t *testing.T) []dispatchneeds.Program {
	t.Helper()
	document, err := dispatchneeds.Of(strings.Repeat("0123456789", 4))
	require.NoError(t, err)
	require.Len(t, document.Programs, 2)
	return document.Programs
}

// uses is whether the grant's entry, "<subject>" or "<subject> <queue>", allows need.
func uses(need dispatchneeds.Need, entry string) bool {
	subject, queue, _ := strings.Cut(entry, " ")
	return queue == need.Queue && server.SubjectMatchesFilter(need.Subject, subject)
}

func TestDispatchsGrantAllowsWhatItsProgramsPerform(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Dispatch(dispatchneeds.Machine)
	for _, program := range programs(t) {
		require.NotEmpty(t, program.Needs, program.Program)
		declared := map[dispatchneeds.Need]bool{}
		for _, need := range program.Needs {
			require.False(t, declared[need], "%s declares %+v twice", program.Program, need)
			declared[need] = true
			allowed, denied := grant.Subscribe, grant.SubscribeDeny
			if need.Act == dispatchneeds.Publish {
				allowed, denied = grant.Publish, grant.PublishDeny
			}
			allows := func(entry string) bool { return uses(need, entry) }
			if need.SignIn == dispatchneeds.Callout {
				require.False(t, slices.ContainsFunc(allowed, allows), "a static user may perform %+v too, so its sign-in is no condition", need)
				allowed = natsgrant.PrivateProjectsWrite()
			}
			require.True(t, slices.ContainsFunc(allowed, allows), "%s performs %+v, which Dispatch's user may not", program.Program, need)
			require.False(t, slices.ContainsFunc(denied, func(entry string) bool {
				return server.SubjectMatchesFilter(need.Subject, entry)
			}), "%s performs %+v, which Dispatch's user is denied", program.Program, need)
		}
	}
}

// A new permission in Dispatch's grant fails this until a program declares its use or it is named here.
func TestEachPermissionThatNoProgramUsesHasItsReason(t *testing.T) {
	t.Parallel()
	const stream, api = bus.Stream, "$JS.API."
	unused := map[string][]string{
		"the operator alone creates a bucket that the listener keeps a copy of": {
			api + "STREAM.CREATE.KV_" + bus.InterestBucket,
			api + "STREAM.CREATE.KV_" + bus.RoleClaimBucket,
			api + "STREAM.CREATE.KV_" + bus.SessionBucket,
			api + "STREAM.CREATE.KV_" + bus.KnownSessionBucket,
			api + "STREAM.CREATE.KV_" + bus.CIStateBucket,
		},
		"only a listener with the GitHub webhook route creates it (Program.Unset)": {api + "STREAM.CREATE.KV_" + bus.MergeStateBucket},
		"every listener opens it, and only one with ENVOY_AGENT_SECRETS_URL, which is in Program.Unset, reads or writes a proof": {
			api + "DIRECT.GET.KV_" + bus.DPoPProofBucket + ".>",
			api + "STREAM.MSG.GET.KV_" + bus.DPoPProofBucket,
			"$KV." + bus.DPoPProofBucket + ".>",
			api + "CONSUMER.CREATE.KV_" + bus.DPoPProofBucket + ".>",
			api + "CONSUMER.DELETE.KV_" + bus.DPoPProofBucket + ".>",
			"$JS.FC.KV_" + bus.DPoPProofBucket + ".>",
		},
		"no listener of this build opens the bucket yet (bus.ListenerStateBucket)": natsgrant.ListenerState(dispatchneeds.Machine),
		"no listener of this build opens the bucket yet (bus.RefusalsBucket)":      natsgrant.Refusals(dispatchneeds.Machine),
		"no listener of this build opens the bucket yet (bus.LastSeenBucket)":      natsgrant.LastSeen(),
		"only a release that reads the combined CI lane binds the durable": {
			api + "CONSUMER.CREATE." + stream + "." + bus.DispatchCIDurable,
			api + "CONSUMER.MSG.NEXT." + stream + "." + bus.DispatchCIDurable,
			"$JS.ACK." + stream + "." + bus.DispatchCIDurable + ".>",
		},
		"today's clients do not reach the control store (packages/envoy/ARCHITECTURE.md), and no program here reads it": natsgrant.DispatchControlReads(),
		"nothing starts the merge bot's consumer of its runner's events": {
			api + "CONSUMER.INFO." + stream + "." + bus.DispatchMergeBotRunnerDurable,
			api + "CONSUMER.CREATE." + stream + "." + bus.DispatchMergeBotRunnerDurable + ".>",
			api + "CONSUMER.CREATE." + stream + "." + bus.DispatchMergeBotRunnerDurable,
			api + "CONSUMER.MSG.NEXT." + stream + "." + bus.DispatchMergeBotRunnerDurable,
			"$JS.ACK." + stream + "." + bus.DispatchMergeBotRunnerDurable + ".>",
		},
		"no build of Dispatch takes replies under its own prefix yet": {
			"subscribe " + natsgrant.DispatchReplyPrefix(dispatchneeds.Machine) + ".>",
		},
		"no program connects to the document rooms": {bus.RoomSubjectPrefix + ">", "subscribe " + bus.RoomSubjectPrefix + ">"},
	}
	var named, found []string
	for _, entries := range unused {
		named = append(named, entries...)
	}
	grant := natsgrant.Dispatch(dispatchneeds.Machine)
	for _, side := range []struct {
		act, prefix string
		entries     []string
	}{{dispatchneeds.Publish, "", grant.Publish}, {dispatchneeds.Subscribe, "subscribe ", grant.Subscribe}} {
		for _, entry := range side.entries {
			if !slices.ContainsFunc(programs(t), func(program dispatchneeds.Program) bool {
				return slices.ContainsFunc(program.Needs, func(need dispatchneeds.Need) bool { return need.Act == side.act && uses(need, entry) })
			}) {
				found = append(found, side.prefix+entry)
			}
		}
	}
	require.ElementsMatch(t, named, found, "each permission of Dispatch's grant is a program's need or is named above, and never both")
}
