package natscred_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/googleidentity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

func TestCredentialResolution(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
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
		name    string
		env     map[string]string
		user    string
		nkey    bool
		none    bool
		refuses []string
	}{
		{name: "none", env: map[string]string{}, none: true},
		{name: "a seed file", env: map[string]string{natscred.NkeySeedFileEnvVar: seedFile}, nkey: true},
		{name: "a seed", env: map[string]string{natscred.NkeySeedEnvVar: seed}, nkey: true},
		{name: "a seed file beside a seed, the file winning", env: map[string]string{natscred.NkeySeedFileEnvVar: seedFile, natscred.NkeySeedEnvVar: "not-read"}, nkey: true},
		{name: "a service token file", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile}, user: natscred.ServiceUser},
		{name: "a Google audience", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: "envoy-nats"}, user: natscred.ServiceUser},
		{name: "a token file beside an audience", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile, natscred.ServiceGoogleAudienceEnvVar: "envoy-nats"},
			refuses: []string{natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar, "are both set"}},
		{name: "a token file beside a seed file", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile, natscred.NkeySeedFileEnvVar: seedFile},
			refuses: []string{natscred.ServiceTokenFileEnvVar, natscred.NkeySeedFileEnvVar, "are both set"}},
		{name: "an audience beside a seed", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: "envoy-nats", natscred.NkeySeedEnvVar: seed},
			refuses: []string{natscred.ServiceGoogleAudienceEnvVar, natscred.NkeySeedEnvVar, "are both set"}},
		{name: "an empty token file setting", env: map[string]string{natscred.ServiceTokenFileEnvVar: ""}, refuses: []string{natscred.ServiceTokenFileEnvVar + " is set but empty"}},
		{name: "a token file setting of white space alone", env: map[string]string{natscred.ServiceTokenFileEnvVar: "  "},
			refuses: []string{natscred.ServiceTokenFileEnvVar, "could not be read", "no such file or directory"}},
		{name: "a token file that is not there", env: map[string]string{natscred.ServiceTokenFileEnvVar: filepath.Join(dir, "missing")},
			refuses: []string{natscred.ServiceTokenFileEnvVar, "could not be read", "no such file or directory"}},
		{name: "an empty audience", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: " \t "}, refuses: []string{natscred.ServiceGoogleAudienceEnvVar + " is set but empty"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			option, keeper, err := natscred.EnvironmentCredential(func(name string) (string, bool) {
				value, set := row.env[name]
				return value, set
			}).Option()
			if len(row.refuses) > 0 {
				require.Error(t, err)
				for _, name := range row.refuses {
					require.Contains(t, err.Error(), name)
				}
				require.NotContains(t, err.Error(), seed)
				require.NotContains(t, err.Error(), dir)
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

// A Credential whose caller read the seed itself, as Dispatch's settings do, is refused by the name
// of the variable the seed came from: beside a service credential, with a seed that is no nkey seed,
// and with an account's seed. No refusal holds the seed or a file's path.
func TestTheRefusalOfAHandedSeedNamesItsVariableAlone(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	accountSeed, err := account.Seed()
	require.NoError(t, err)
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("a.b.c"), 0o600))
	for _, row := range []struct {
		name       string
		credential natscred.Credential
		refusal    string
	}{
		{"a bare seed beside a service token file",
			natscred.Credential{Seed: seed, SeedVariable: natscred.NkeySeedEnvVar, ServiceTokenFile: tokenFile, ServiceTokenFileSet: true},
			"NATS_SERVICE_TOKEN_FILE and NATS_NKEY_SEED are both set"},
		{"a file's seed beside a Google audience",
			natscred.Credential{Seed: seed, SeedVariable: natscred.NkeySeedFileEnvVar, ServiceGoogleAudience: "envoy-nats", ServiceGoogleAudienceSet: true},
			"NATS_SERVICE_GOOGLE_AUDIENCE and NATS_NKEY_SEED_FILE are both set"},
		{"a bare seed that is no nkey seed",
			natscred.Credential{Seed: "hunter2", SeedVariable: natscred.NkeySeedEnvVar},
			"NATS_NKEY_SEED does not hold a valid nkey seed"},
		{"a file's seed that is no nkey seed",
			natscred.Credential{Seed: "not-a-valid-seed", SeedVariable: natscred.NkeySeedFileEnvVar},
			"NATS_NKEY_SEED_FILE does not hold a valid nkey seed"},
		{"a file's seed of an account",
			natscred.Credential{Seed: string(accountSeed), SeedVariable: natscred.NkeySeedFileEnvVar},
			"NATS_NKEY_SEED_FILE holds an nkey seed that is not a user's"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, _, err := row.credential.Option()
			require.Error(t, err)
			require.Truef(t, strings.HasPrefix(err.Error(), row.refusal), "the refusal is %q, want it to open with %q", err, row.refusal)
			require.NotContains(t, err.Error(), row.credential.Seed)
			require.NotContains(t, err.Error(), "/")
		})
	}
}

// CredentialName, the listener's name for the NATS user a server refused (cmd/listener,
// natsStart.refusedCredential and startFailureLine), names the user of each credential variable
// the environment sets: a seed's public key, by file or by value, trimmed, with the file winning;
// the service token file by its path as it is set, so white space around it is a file that could
// not be read; the Google identity token by its audience, trimmed; no credential where none is
// set; and an unusable credential by its refusal. It never names the seed or the token.
func TestCredentialName(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	dir := t.TempDir()
	seedFile, seedLineFile, tokenFile := filepath.Join(dir, "seed"), filepath.Join(dir, "seed-line"), filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(seedFile, []byte(seed), 0o600))
	require.NoError(t, os.WriteFile(seedLineFile, []byte(seed+"\n"), 0o600))
	require.NoError(t, os.WriteFile(tokenFile, []byte("a.b.c"), 0o600))
	for _, row := range []struct {
		name     string
		env      map[string]string
		want     string
		unusable bool
	}{
		{name: "none", want: "no credential"},
		{name: "a seed", env: map[string]string{natscred.NkeySeedEnvVar: seed}, want: "nkey user " + public},
		{name: "a seed with white space around it", env: map[string]string{natscred.NkeySeedEnvVar: " " + seed + " "}, want: "nkey user " + public},
		{name: "a seed file whose line ends in a newline", env: map[string]string{natscred.NkeySeedFileEnvVar: seedLineFile}, want: "nkey user " + public},
		{name: "a seed file wins", env: map[string]string{natscred.NkeySeedFileEnvVar: seedFile, natscred.NkeySeedEnvVar: "not-read"}, want: "nkey user " + public},
		{name: "a service token file", env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile}, want: "the service token " + natscred.ServiceTokenFileEnvVar + " names (" + tokenFile + ")"},
		{name: "a service token file with white space before its path", env: map[string]string{natscred.ServiceTokenFileEnvVar: " " + tokenFile},
			want: "an unusable credential (natscred: " + natscred.ServiceTokenFileEnvVar + " names a service token file that could not be read: open: no such file or directory)"},
		{name: "an audience without a token request", env: map[string]string{natscred.ServiceGoogleAudienceEnvVar: " envoy-nats "}, want: "the Google identity token for the audience envoy-nats"},
		{name: "an invalid seed", env: map[string]string{natscred.NkeySeedEnvVar: "not a seed"}, unusable: true},
		{name: "an empty seed pointer wins", env: map[string]string{natscred.NkeySeedFileEnvVar: "", natscred.NkeySeedEnvVar: seed}, unusable: true},
		{name: "an empty seed file setting", env: map[string]string{natscred.NkeySeedFileEnvVar: ""},
			want: "an unusable credential (" + natscred.NkeySeedFileEnvVar + " is set but empty)"},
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
