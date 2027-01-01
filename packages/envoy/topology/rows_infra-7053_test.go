package topology_test

import (
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/topology"
)

// The registry's row adds to the mean measured record, 2,052,652 bytes over 3,155 records, the
// fields below, which the measured records lacked, each at its longest. It counts no machine_label,
// which has no limit. The breaks it catches: a token of session.NewAdmissionToken, an identity of
// id.New, a project key or a token's list of projects that is longer than the row counts.
func TestTheSessionRegistryRowCountsTheFieldsThatTheMeasuredRecordsLacked(t *testing.T) {
	t.Parallel()
	encoded := func(entry session.SessionEntry) int64 {
		record, err := json.Marshal(entry)
		require.NoError(t, err)
		return int64(len(record))
	}
	project, longest := regexp.MustCompile(contracts.ProjectKeyPattern), strings.Repeat("K", 10)
	require.True(t, project.MatchString(longest) && !project.MatchString(longest+"K"), "%s allows a longest key of other than %d characters", project, len(longest))
	gained := encoded(session.SessionEntry{
		AdmissionToken:    session.NewAdmissionToken("principal", "key"),
		KeylessAdmission:  session.NewAdmissionToken("principal", "key"),
		NarrowedUntil:     math.MaxInt64,
		ClaimedAt:         math.MaxInt64,
		ProjectsCheckedAt: math.MaxInt64,
		CredentialAt:      math.MaxInt64,
		BrokerToken:       true,
		ConfirmsGap:       true,
		ToldResumeGap:     &session.ToldResumePoint{StreamID: id.New(), Seq: math.MaxUint64},
		RefusedProjects:   slices.Repeat([]string{longest}, oauthwire.MaxProjects),
		EndDoubt:          id.New(),
	}) - encoded(session.SessionEntry{})
	for _, store := range topology.Declared() {
		if store.Name() != "KV_"+topology.SessionBucket {
			continue
		}
		size, ok := new(big.Rat).SetString(store.Sizing.Terms[0].Size.Value)
		require.True(t, ok, store.Sizing.Terms[0].Size.Value)
		counted := size.Sub(size, big.NewRat(2_052_652, 3_155))
		require.GreaterOrEqual(t, counted.Cmp(big.NewRat(gained, 1)), 0, "the row counts %s bytes for the fields, and a record holds %d", counted.FloatString(1), gained)
		return
	}
	t.Fatal("the table declares no session registry")
}
