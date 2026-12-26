package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// The storage kind's grant publishes catch-up's confirmation record and its witness on their
// ENVOY_CONTROL subjects, each by its literal subject, and neither on the ENVOY_NOTIFICATIONS
// subjects it wrote before, nor any other subject of the control lane
// notifications.envoy.control.catchup.>, whose family row keeps the grant literal.
func TestTheCatchupStorageKindPublishesTheConfirmationRecordInEnvoyControl(t *testing.T) {
	t.Parallel()
	grant := natsgrant.CatchupStore()
	for _, subject := range []string{"notifications.envoy.control.catchup.visibility", "notifications.envoy.control.catchup.witness"} {
		require.True(t, publishes(grant, subject), "the storage kind's grant does not publish %s", subject)
		require.Contains(t, grant.Publish, subject, "the storage kind's grant reaches %s by no literal entry", subject)
	}
	for _, subject := range []string{
		"notifications.envoy.catchup.visibility",
		"notifications.envoy.catchup.witness",
		"notifications.envoy.control.catchup.other",
		"notifications.envoy.control.fanout.pass",
	} {
		require.False(t, publishes(grant, subject), "the storage kind's grant publishes %s", subject)
	}
}

// fanoutStream is the stream of fan-out's bucket envoy_fanout.
const fanoutStream = "KV_envoy_fanout"

// reachesFanout reports whether row, an allow entry of a grant, can match a subject of
// envoy_fanout, a * matching any one token and a > any tail: one of its keys, or a $JS. subject
// whose first token after $JS.<family> and the JetStream API's words (jetStreamAPIWord) that is
// not a * is the bucket's stream or a >. A row that names another stream there, as the second form
// of an acknowledgement does after its domain and account tokens, takes no subject of this bucket,
// whatever its tail holds.
func reachesFanout(row string) bool {
	if natsserver.SubjectsCollide(row, "$KV.envoy_fanout.>") {
		return true
	}
	tokens := strings.Split(row, ".")
	if len(tokens) < 3 || (tokens[0] != "$JS" && tokens[0] != "*") {
		return false
	}
	for _, token := range tokens[2:] {
		switch {
		case token == ">" || token == fanoutStream:
			return true
		case token == "*" || jetStreamAPIWord.MatchString(token):
		default:
			return false
		}
	}
	return false
}

// The storage kind's grant reads fan-out's bucket by one row, the literal direct get of its
// readiness key, and by nothing else: it publishes that subject, refuses a direct get of another
// key or of the stream, the stream's message get, whose key travels in its body and could read
// the wake-key, and a write of the key, and no other allow entry can match a subject of the
// bucket.
func TestTheCatchupStorageKindReadsOnlyTheReadinessKeyOfEnvoyFanout(t *testing.T) {
	t.Parallel()
	const readiness = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness"
	grant := natsgrant.CatchupStore()
	require.True(t, publishes(grant, readiness), "the storage kind's grant does not publish %s", readiness)
	for _, refused := range []string{
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.wake-key",
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0",
		"$JS.API.DIRECT.GET.KV_envoy_fanout",
		"$JS.API.STREAM.MSG.GET.KV_envoy_fanout",
		"$JS.API.STREAM.INFO.KV_envoy_fanout",
		"$KV.envoy_fanout.readiness",
	} {
		require.False(t, publishes(grant, refused), "the storage kind's grant publishes %s", refused)
	}
	var reaching []string
	for _, entry := range append(append([]string{}, grant.Publish...), grant.Subscribe...) {
		row, _, _ := strings.Cut(entry, " ")
		if row != readiness && reachesFanout(row) {
			reaching = append(reaching, entry)
		}
	}
	require.Empty(t, reaching, "the storage kind's grant reaches envoy_fanout by rows other than %s", readiness)

	t.Run("control: each row that reaches the bucket another way", func(t *testing.T) {
		for _, row := range []string{
			"$JS.API.STREAM.MSG.GET.KV_envoy_fanout",
			"$JS.API.DIRECT.GET.KV_envoy_fanout.>",
			"$JS.API.DIRECT.GET.KV_envoy_fanout",
			"$JS.API.>",
			"$KV.envoy_fanout.*",
			"$JS.ACK.KV_envoy_fanout.>",
			"$JS.FC.*.>",
		} {
			require.True(t, reachesFanout(row), "the checker passes %s", row)
		}
		for _, row := range []string{
			"$JS.API.STREAM.MSG.GET.KV_envoy_fanout_liveness",
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$KV.envoy_context_records.>",
			"_INBOX.>",
		} {
			require.False(t, reachesFanout(row), "the checker refuses %s", row)
		}
	})
}

// The storage kind's grant puts a predecessor's progress key on envoy_session_positions,
// $KV.envoy_session_positions.p.<digest>, by its one row there, $KV.envoy_session_positions.p.*,
// and no other key of the bucket: neither a session's own position key n.<pkey> nor the move
// tool's <sid>.legacy.
func TestTheCatchupStorageKindPutsOnlyPredecessorProgressOnThePositionsBucket(t *testing.T) {
	t.Parallel()
	const sid, predecessor = "ses_grant_progress", "ses_grant_predecessor"
	ctx, err := native.ContextID(sid, native.NewContextAuthority("project", false, []string{"INFRA"}, "", 0))
	require.NoError(t, err)
	grant := natsgrant.CatchupStore()
	progress, err := native.PredecessorProgressKeySubject(sid, ctx, predecessor)
	require.NoError(t, err)
	require.True(t, publishes(grant, progress), "the storage kind's grant does not publish %s", progress)
	require.Contains(t, grant.Publish, "$KV.envoy_session_positions.p.*", "the storage kind's grant reaches the progress keys by no row of their own")
	own, err := native.NativePositionKeySubject(sid, ctx)
	require.NoError(t, err)
	legacy, err := native.LegacyPositionKeySubject(sid)
	require.NoError(t, err)
	for _, refused := range []string{own, legacy, "$KV.envoy_session_positions.p", progress + ".more"} {
		require.False(t, publishes(grant, refused), "the storage kind's grant publishes %s", refused)
	}
}

// The answering kind's grant subscribes every stored read, envoy.catchup.v1.read.>, so a read of a
// caller kind catch-up serves no read for, read.dispatch.<identity> among them, reaches the
// read-other-kinds endpoint, which refuses it bad_request, rather than finding no responder.
func TestTheCatchupAnswerKindSubscribesEveryStoredRead(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.CatchupAnswer("catchup-grant")
	require.NoError(t, err)
	readOtherKinds := native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + ".>"
	require.Contains(t, grant.Subscribe, readOtherKinds)
	require.True(t, subscribes(t, grant, readOtherKinds), "the answering kind's grant does not subscribe %s", readOtherKinds)
	dispatchRead := native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + "." + listenerwire.CatchupDispatchKind + ".dispatch-example"
	require.True(t, slices.ContainsFunc(grant.Subscribe, func(row string) bool { return natsserver.SubjectMatchesFilter(dispatchRead, row) }),
		"no subscribe row of the answering kind's grant takes a read on %s", dispatchRead)
}

// dispatchCollisions are the subscribe rows of grant that take a request on subject, a pattern
// under the dispatch kind: each row whose subjects meet subject's, unless a deny takes subject
// whole.
func dispatchCollisions(grant natsgrant.Permissions, subject string) []string {
	if slices.ContainsFunc(grant.SubscribeDeny, func(deny string) bool { return natsserver.SubjectMatchesFilter(subject, deny) }) {
		return nil
	}
	var rows []string
	for _, row := range grant.Subscribe {
		if natsserver.SubjectsCollide(row, subject) {
			rows = append(rows, row)
		}
	}
	return rows
}

// Under the dispatch kind the answering kind's grant subscribes Dispatch's unfollow and follows
// endpoints and the stored read, and nothing else: no subscribe row of it meets
// envoy.catchup.v1.<verb>.dispatch.* for any other verb of listenerwire.AllCatchupVerbs, so the
// server refuses a replica's subscription to an endpoint added there, and the stored read answers
// a read under the kind bad_request.
func TestTheCatchupAnswerKindTakesNoOtherVerbUnderTheDispatchKind(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.CatchupAnswer("catchup-grant")
	require.NoError(t, err)
	underDispatch := func(verb string) string {
		return native.CatchupPrefix + verb + "." + listenerwire.CatchupDispatchKind + ".*"
	}
	for _, served := range []string{listenerwire.CatchupDispatchUnfollowPattern, listenerwire.CatchupDispatchFollowsPattern, underDispatch(string(listenerwire.CatchupVerbRead))} {
		require.NotEmpty(t, dispatchCollisions(grant, served), "the answering kind's grant takes no request on %s", served)
	}
	for _, verb := range listenerwire.AllCatchupVerbs {
		if verb == listenerwire.CatchupVerbUnfollow || verb == listenerwire.CatchupVerbRead {
			continue
		}
		subject := underDispatch(string(verb))
		require.Empty(t, dispatchCollisions(grant, subject), "the answering kind's grant takes a request on %s", subject)
	}

	t.Run("control: a row of every verb under the dispatch kind", func(t *testing.T) {
		widened := grant
		widened.Subscribe = append(slices.Clone(grant.Subscribe), native.CatchupPrefix+"*."+listenerwire.CatchupDispatchKind+".*")
		for _, verb := range []listenerwire.CatchupVerb{listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbRetire} {
			require.NotEmpty(t, dispatchCollisions(widened, underDispatch(string(verb))), "the walk passes a row that takes %s", verb)
		}
	})
}
