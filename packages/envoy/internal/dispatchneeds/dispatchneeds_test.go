package dispatchneeds_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatchneeds"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestDispatchsGrantAllowsWhatItsProgramsPerform(t *testing.T) {
	t.Parallel()
	document, err := dispatchneeds.Of(strings.Repeat("0123456789", 4))
	require.NoError(t, err)
	grant := natsgrant.Dispatch(dispatchneeds.Machine)
	callout := append(slices.Clone(grant.Publish), natsgrant.PrivateProjectsWrite()...)
	for _, program := range document.Programs {
		require.NotEmpty(t, program.Needs, program.Program)
		for _, need := range program.Needs {
			allowed, denied := grant.Subscribe, grant.SubscribeDeny
			if need.Act == dispatchneeds.Publish {
				allowed, denied = grant.Publish, grant.PublishDeny
				if need.SignIn == dispatchneeds.Callout {
					allowed = callout
				}
			}
			require.True(t, slices.ContainsFunc(allowed, func(entry string) bool {
				subject, queue, _ := strings.Cut(entry, " ")
				return queue == need.Queue && server.SubjectMatchesFilter(need.Subject, subject)
			}), "%s performs %+v, which Dispatch's user may not", program.Program, need)
			require.False(t, slices.ContainsFunc(denied, func(entry string) bool {
				return server.SubjectMatchesFilter(need.Subject, entry)
			}), "%s performs %+v, which Dispatch's user is denied", program.Program, need)
		}
	}
}
