package program_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/program"
)

const (
	firstCluster  = "https://container.example.com/first"
	secondCluster = "https://container.example.com/second"
	google        = "https://accounts.google.com"
)

func named(t *testing.T, issuer, account string) string {
	t.Helper()
	name, err := program.Name(issuer, account)
	require.NoError(t, err)
	return name
}

func TestAProgramIsNamedAfterItsAccount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ issuer, account, readable string }{
		{firstCluster, "system:serviceaccount:billing:billing-watch", "program_billing_billing-watch_"},
		{firstCluster, "system:serviceaccount:default:billing-watch", "program_default_billing-watch_"},
		{firstCluster, "system:serviceaccount:billing:watch.v2", "program_billing_watch-v2_"},
		{google, "billing-watch@example-project.iam.gserviceaccount.com", "program_example-project_billing-watch_"},
	} {
		name := named(t, row.issuer, row.account)
		require.Regexp(t, "^"+regexp.QuoteMeta(row.readable)+"[0-9a-f]{32}$", name)
		require.Equal(t, name, named(t, row.issuer, row.account), "the same token gives the same name")
	}
}

func TestTwoAccountsNeverShareAName(t *testing.T) {
	t.Parallel()
	const kubernetes = "system:serviceaccount:"
	long := strings.Repeat("a", 252)
	names := map[string]string{}
	for _, row := range [][2]string{
		{firstCluster, kubernetes + "billing:watch"},
		{secondCluster, kubernetes + "billing:watch"},
		{firstCluster + "/", kubernetes + "billing:watch"},
		{firstCluster, kubernetes + "billing:watch-v2"},
		{firstCluster, kubernetes + "billing:watch.v2"},
		{firstCluster, kubernetes + "billing-watch:v2"},
		{firstCluster, kubernetes + "billing:" + long + "a"},
		{firstCluster, kubernetes + "billing:" + long + "b"},
		{google, "billing-watch@example-project.iam.gserviceaccount.com"},
		{firstCluster, kubernetes + "example-project:billing-watch"},
	} {
		name := named(t, row[0], row[1])
		require.NotContains(t, names, name, "%v has the name of %s", row, names[name])
		names[name] = row[0] + " " + row[1]
	}
}

func TestBothSpellingsOfGooglesIssuerAreOneIssuer(t *testing.T) {
	t.Parallel()
	const account = "billing-watch@example-project.iam.gserviceaccount.com"
	require.Equal(t, named(t, google, account), named(t, "accounts.google.com", account))

	const inACluster = "system:serviceaccount:billing:watch"
	require.NotEqual(t, named(t, "https://container.example.com", inACluster), named(t, "container.example.com", inACluster),
		"a cluster's issuer counts letter for letter")
}

func TestTheLongestNameIsASessionIDThatTheLoginTakes(t *testing.T) {
	t.Parallel()
	name := named(t, firstCluster, "system:serviceaccount:"+strings.Repeat("n", 63)+":"+strings.Repeat("a", 253))
	require.LessOrEqual(t, len(name), exchange.MaxSessionBytes)
	_, err := native.SessionServiceSubject(native.HeartbeatVerb, name, strings.Repeat("a", 64))
	require.NoError(t, err)
}

func TestAnAccountOfSeveralProgramsIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range [][2]string{
		{firstCluster, "system:serviceaccount:billing:default"},
		{google, "123456789012-compute@developer.gserviceaccount.com"},
		{google, "example-project@appspot.gserviceaccount.com"},
		{google, "123456789012@cloudservices.gserviceaccount.com"},
		{google, "123456789012@cloudbuild.gserviceaccount.com"},
		{google, "service-123456789012@gcp-sa-pubsub.iam.gserviceaccount.com"},
		{google, "service-123456789012@compute-system.iam.gserviceaccount.com"},
	} {
		name, err := program.Name(row[0], row[1])
		require.ErrorIs(t, err, program.ErrSharedAccount, row[1])
		require.ErrorContains(t, err, row[1])
		require.Empty(t, name)
	}
}

func TestWhatIsNoServiceAccountHasNoName(t *testing.T) {
	t.Parallel()
	for _, row := range [][2]string{
		{"", "system:serviceaccount:billing:watch"},
		{firstCluster, ""},
		{firstCluster, "system:node:example"},
		{firstCluster, "system:serviceaccount:billing"},
		{firstCluster, "system:serviceaccount:billing:"},
		{firstCluster, "system:serviceaccount::watch"},
		{firstCluster, "system:serviceaccount:billing:watch:v2"},
		{firstCluster, "system:serviceaccount:billing:watch\n"},
		{firstCluster, "system:serviceaccount:billing:watch_v2"},
		{firstCluster, "system:serviceaccount:billing.x:watch"},
		{firstCluster, "system:serviceaccount:" + strings.Repeat("n", 64) + ":watch"},
		{firstCluster, "system:serviceaccount:billing:" + strings.Repeat("a", 254)},
		{google, "ada@example.com"},
		{google, "billing-watch@example-project.iam.gserviceaccount.com.example.com"},
		{google, "billing-watch@iam.gserviceaccount.com"},
		{google, "Billing-Watch@example-project.iam.gserviceaccount.com"},
		{google, "billing_watch@example-project.iam.gserviceaccount.com"},
		{google, "123456789012-compute@developer.gserviceaccount.com.example.com"},
	} {
		name, err := program.Name(row[0], row[1])
		require.Error(t, err, "%v", row)
		require.False(t, errors.Is(err, program.ErrSharedAccount), "%v", row)
		require.Empty(t, name)
	}
}

func TestAProgramStatesTheRightsThatTheReadServiceTakes(t *testing.T) {
	t.Parallel()
	name, other := named(t, firstCluster, "system:serviceaccount:billing:watch"), named(t, secondCluster, "system:serviceaccount:billing:watch")
	rights := program.Rights(name)
	contextID, err := rights.ContextID(name)
	require.NoError(t, err)

	verified, _, err := native.ValidateRoleAuthority(
		native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: name, ContextID: contextID}, native.RoleRequestAuthority{Scope: &rights}, nil)
	require.NoError(t, err)
	reader := visible.ReaderOf(name, verified.Scope)
	require.Equal(t, visible.FullMember, reader.Member, "a program sees every public project")
	require.True(t, reader.ScopeOpensMail)
	require.Empty(t, reader.Projects, "no private project is open to a program")

	_, _, err = native.ValidateRoleAuthority(
		native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: other, ContextID: contextID}, native.RoleRequestAuthority{Scope: &rights}, nil)
	require.Error(t, err, "the rights of one program under the name of another")
}
