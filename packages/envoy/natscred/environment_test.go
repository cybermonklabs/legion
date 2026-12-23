package natscred_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/natscred"
)

// The credential every bus connection presents is the one its environment names: an nkey seed, by
// file or by value with the file winning as it always has, or a service's platform token, by file
// or as this VM's Google identity token. A credential whose own value is refused is refused naming
// it alone, since unsetting it may leave one credential; a service token beside any other
// credential whose own value is taken is refused naming both, since a process connects as one
// identity; none set is no credential. The Google row's token is asked of a refused loopback port
// (googleidentity.MetadataHostVar), never of the metadata server's own name.
func TestCredentialResolution(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (googleidentity.MetadataHostVar).
	t.Setenv(googleidentity.MetadataHostVar, testport.Refused(t))
	seed, _ := testnats.User(t)
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		return path
	}
	seedFile := write("seed", seed)
	tokenFile := write("token", "a.b.c")
	for _, row := range []struct {
		name      string
		env       map[string]string
		user      string // the CONNECT user the options give, ServiceUser for a service
		nkey      bool
		none      bool
		refuses   []string
		withholds []string // the names a refusal leaves out
	}{
		{name: "none", env: map[string]string{}, none: true},
		{name: "a seed file", env: map[string]string{natscred.NkeySeedFileEnvVar: seedFile}, nkey: true},
		{name: "a seed", env: map[string]string{natscred.NkeySeedEnvVar: seed}, nkey: true},
		{name: "a seed file beside a seed, the file winning", env: map[string]string{natscred.NkeySeedFileEnvVar: seedFile, natscred.NkeySeedEnvVar: "not-read"}, nkey: true},
		{name: "a service token file", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile}, user: natscred.ServiceUser},
		{name: "a Google audience", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: "envoy-nats"}, user: natscred.ServiceUser},
		{name: "a token file beside an audience", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile, natscred.ServiceGoogleAudienceEnvVar: "envoy-nats"},
			refuses: []string{natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar}},
		{name: "a token file beside a seed file", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile, natscred.NkeySeedFileEnvVar: seedFile},
			refuses: []string{natscred.ServiceTokenFileEnvVar, natscred.NkeySeedFileEnvVar}},
		{name: "an audience beside a seed", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: "envoy-nats", natscred.NkeySeedEnvVar: seed},
			refuses: []string{natscred.ServiceGoogleAudienceEnvVar, natscred.NkeySeedEnvVar}},
		{name: "an empty token file setting", env: map[string]string{natscred.ServiceTokenFileEnvVar: ""}, refuses: []string{natscred.ServiceTokenFileEnvVar}},
		{name: "a token file that is not there", env: map[string]string{natscred.ServiceTokenFileEnvVar: filepath.Join(dir, "missing")},
			refuses: []string{natscred.ServiceTokenFileEnvVar, "could not be read", "no such file or directory"}},
		{name: "an empty audience", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: " "}, refuses: []string{natscred.ServiceGoogleAudienceEnvVar}},
		{name: "a token file that is not there beside an audience", env: map[string]string{natscred.ServiceTokenFileEnvVar: filepath.Join(dir, "missing"), natscred.ServiceGoogleAudienceEnvVar: "envoy-nats"},
			refuses: []string{natscred.ServiceTokenFileEnvVar, "could not be read"}, withholds: []string{natscred.ServiceGoogleAudienceEnvVar}},
		{name: "a seed file that is not there beside an audience", env: map[string]string{natscred.NkeySeedFileEnvVar: filepath.Join(dir, "missing"), natscred.ServiceGoogleAudienceEnvVar: "envoy-nats"},
			refuses: []string{natscred.NkeySeedFileEnvVar, "could not be read"}, withholds: []string{natscred.ServiceGoogleAudienceEnvVar}},
		{name: "an empty audience beside a token file", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: " ", natscred.ServiceTokenFileEnvVar: tokenFile},
			refuses: []string{natscred.ServiceGoogleAudienceEnvVar}, withholds: []string{natscred.ServiceTokenFileEnvVar}},
	} {
		t.Run(row.name, func(t *testing.T) {
			option, keeper, err := natscred.FromEnvironment(func(name string) (string, bool) {
				value, set := row.env[name]
				return value, set
			})
			if len(row.refuses) > 0 {
				require.Error(t, err)
				for _, name := range row.refuses {
					require.Contains(t, err.Error(), name)
				}
				for _, name := range row.withholds {
					require.NotContains(t, err.Error(), name)
				}
				require.NotContains(t, err.Error(), seed)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.user != "", keeper != nil, "only a service credential has a keeper")
			if row.none {
				require.Nil(t, option)
				return
			}
			var options nats.Options
			require.NoError(t, option(&options))
			require.Equal(t, row.nkey, options.Nkey != "", "the options carry an nkey")
			if row.user != "" {
				require.NotNil(t, options.UserInfo)
				user, _ := options.UserInfo()
				require.Equal(t, row.user, user)
				require.True(t, options.IgnoreAuthErrorAbort)
			}
		})
	}
}

func TestCredentialName(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	dir := t.TempDir()
	seedFile, tokenFile := filepath.Join(dir, "seed"), filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(seedFile, []byte(seed), 0o600))
	require.NoError(t, os.WriteFile(tokenFile, []byte("a.b.c"), 0o600))
	for _, row := range []struct {
		name     string
		env      map[string]string
		want     string
		unusable bool
	}{
		{name: "none", want: "no credential"},
		{name: "a seed", env: map[string]string{natscred.NkeySeedEnvVar: seed}, want: "nkey user " + public},
		{name: "a seed file wins", env: map[string]string{natscred.NkeySeedFileEnvVar: seedFile, natscred.NkeySeedEnvVar: "not-read"}, want: "nkey user " + public},
		{name: "a service token file", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile}, want: "the service token " + natscred.ServiceTokenFileEnvVar + " names (" + tokenFile + ")"},
		{name: "an audience without a token request", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: " envoy-nats "}, want: "the Google identity token for the audience envoy-nats"},
		{name: "an invalid seed", env: map[string]string{natscred.NkeySeedEnvVar: "not a seed"}, unusable: true},
		{name: "an empty seed pointer wins", env: map[string]string{natscred.NkeySeedFileEnvVar: "", natscred.NkeySeedEnvVar: seed}, unusable: true},
		{name: "a missing token file", env: map[string]string{natscred.ServiceTokenFileEnvVar: filepath.Join(dir, "missing")}, unusable: true},
		{name: "a blank audience", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: " "}, unusable: true},
		{name: "two identities", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile, natscred.NkeySeedEnvVar: seed}, unusable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := natscred.CredentialName(func(name string) (string, bool) {
				value, set := row.env[name]
				return value, set
			})
			if row.unusable {
				require.Contains(t, got, "an unusable credential (")
			} else {
				require.Equal(t, row.want, got)
			}
			require.NotContains(t, got, seed)
			require.NotContains(t, got, "a.b.c")
		})
	}
}
