//go:build unix

package processor_test

//ci:reads packages/envoy/cmd/intake-processor/**/*.go !**/*_test.go TestEachProcessorSettingIsARowOfItsTable parses the processor program's production files for an environment read outside processor.Settings

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
)

// programDir is the processor program's main package, from this package's directory.
const programDir = "../../../cmd/intake-processor"

// environReaders are the calls that read the process's environment.
var environReaders = map[string][]string{
	"os":      {"Getenv", "LookupEnv", "Environ", "ExpandEnv", "Expand"},
	"syscall": {"Getenv", "Environ"},
}

// environReads is each read of the environment in dir's non-test Go files, as "<file> <func>
// <pkg>.<name>".
func environReads(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	var reads []string
	parsed := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		parsed++
		imports := map[string]string{}
		for _, spec := range file.Imports {
			imported, _ := strconv.Unquote(spec.Path.Value)
			name := filepath.Base(imported)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			imports[name] = imported
		}
		for _, decl := range file.Decls {
			function := "(declaration)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				function = fn.Name.Name
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := selector.X.(*ast.Ident)
				if !ok || !slices.Contains(environReaders[imports[pkg.Name]], selector.Sel.Name) {
					return true
				}
				reads = append(reads, filepath.Base(path)+" "+function+" "+imports[pkg.Name]+"."+selector.Sel.Name)
				return true
			})
		}
	}
	require.NotZero(t, parsed, "%s holds no Go source", dir)
	return reads
}

// The processor reads its settings only through its table of serviceboot.Setting rows (R19): the
// table's 21 rows, each named once with its type, default, rule and description; the program's
// one read of the environment, os.Environ in main, which it hands to processor.ReadSettings, and
// no read of the environment in the processor's package; and each row's malformed values, the
// ports 0 and 65536 of each listen address among them, which stop the start naming the setting,
// with no fallback and with no secret's value or URL in the refusal. The pod token's file
// (AGENT_SECRETS_POD_TOKEN_FILE) is required with no default: unset, a missing file, an unreadable
// file and a blank file each refuse the start, and the refusal prints neither the path nor the
// file's contents. A row whose every value is well formed says why.
func TestEachProcessorSettingIsARowOfItsTable(t *testing.T) {
	t.Parallel()
	rows := processor.Settings()
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		require.NotContains(t, names, row.Name, "the table names %s twice", row.Name)
		names = append(names, row.Name)
		require.NotEmpty(t, row.Type, "%s has no type", row.Name)
		require.NotEmpty(t, row.Default, "%s has no default", row.Name)
		require.NotEmpty(t, row.RuleText, "%s has no rule", row.Name)
		require.NotEmpty(t, row.Description, "%s has no description", row.Name)
	}
	require.Len(t, rows, 21, "the processor's settings table: %q", names)
	for _, name := range []string{"ENVOY_INTAKE_GITHUB_READ_PROFILE", "DISPATCH_URL", processor.PodTokenFileSetting} {
		row := rows[slices.Index(names, name)]
		require.Equal(t, "always", row.Required, "%s is required", name)
		require.Equal(t, "none", row.Default, "%s has no default", name)
	}
	require.Empty(t, rows[slices.Index(names, "ENVOY_MERGE_WINDOW_APP_ID")].Required, "ENVOY_MERGE_WINDOW_APP_ID is optional")

	t.Run("no read of the environment outside the table", func(t *testing.T) {
		t.Parallel()
		require.Empty(t, environReads(t, "."), "the processor's package reads the environment itself")
		require.Equal(t, []string{"main.go main os.Environ"}, environReads(t, programDir),
			"the program reads its environment other than once, in main, to hand processor.ReadSettings")
	})

	seed, err := nkeys.CreateUser()
	require.NoError(t, err)
	userSeed, err := seed.Seed()
	require.NoError(t, err)
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	accountSeed, err := account.Seed()
	require.NoError(t, err)
	dir := t.TempDir()
	unreadable := filepath.Join(dir, "absent")
	badList := filepath.Join(dir, "bad-hooks.json")
	require.NoError(t, os.WriteFile(badList, []byte(`{"hooks": [`), 0o600))
	badSeedFile := filepath.Join(dir, "bad-seed")
	require.NoError(t, os.WriteFile(badSeedFile, []byte("not-a-seed\n"), 0o600))
	seedFile := filepath.Join(dir, "seed")
	require.NoError(t, os.WriteFile(seedFile, userSeed, 0o600))
	// The pod token's files that hold no token: a directory, which no user reads as a file, root
	// included; a file of mode 000 that holds one, which root alone reads, so its row runs only
	// under another user; and a blank file.
	podTokenDirectory := filepath.Join(dir, "pod-token-directory")
	require.NoError(t, os.Mkdir(podTokenDirectory, 0o700))
	const lockedPodTokenText = "example-pod-token-in-a-locked-file"
	lockedPodToken := filepath.Join(dir, "locked-pod-token")
	require.NoError(t, os.WriteFile(lockedPodToken, []byte(lockedPodTokenText), 0o000))
	blankPodToken := filepath.Join(dir, "blank-pod-token")
	require.NoError(t, os.WriteFile(blankPodToken, []byte(" \n\t\n"), 0o600))

	valid := func(t *testing.T) map[string]string {
		settings := proctest.ProgramSettings(t, "nats://127.0.0.1:4222")
		settings[bus.NkeySeedEnvVar] = string(userSeed)
		return settings
	}
	t.Run("control: the valid settings start", func(t *testing.T) {
		t.Parallel()
		settings := valid(t)
		settings["ENVOY_INTAKE_ADMIN_LISTEN"] = "127.0.0.1:65535"
		settings["ENVOY_INTAKE_METRICS_LISTEN"] = ":1"
		settings["ENVOY_INTAKE_FAULT_REPOSITORIES"] = " example-org/example-repo, ,example-org/other "
		settings["ENVOY_GITHUB_REPOSITORY_RENAMES"] = "example-org/old=example-org/new"
		settings["ENVOY_CI_VERIFY"] = "on"
		values, err := processor.ReadSettings(append(proctest.Environ(settings), "HOME=/home/example", "UNRELATED_SETTING=read by no row"))
		require.NoError(t, err)
		require.Equal(t, proctest.HookList(), values.Hooks)
		require.Equal(t, []string{"example-org/example-repo", "example-org/other"}, values.FaultRepositories)
		require.Equal(t, "127.0.0.1:65535", values.AdminListen)
		require.Equal(t, ":1", values.MetricsListen)
		require.Equal(t, []string{"nats://127.0.0.1:4222"}, values.NATSURLs)
		require.Equal(t, proctest.ExampleVerdictAppID, values.VerdictAppID)
		require.Equal(t, "@legion", values.MentionTrigger)
		require.True(t, values.Verify)
		require.Equal(t, proctest.ExampleReadProfile, values.GitHubReadProfile)
		require.Equal(t, proctest.ExampleDispatchURL, values.DispatchURL)
		require.Empty(t, values.MergeWindowApp)
		require.Equal(t, settings[processor.PodTokenFileSetting], values.PodTokenFile)
		for _, name := range names {
			value, set := values.Lookup(name)
			want, wanted := settings[name]
			require.Equal(t, wanted, set, "Lookup of %s", name)
			require.Equal(t, want, value, "Lookup of %s", name)
		}
		_, set := values.Lookup("UNRELATED_SETTING")
		require.False(t, set, "Lookup answers a name that is no row of the table")
		_, set = values.Lookup("HOME")
		require.False(t, set, "Lookup answers a name that is no row of the table")
	})
	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		values, err := processor.ReadSettings(proctest.Environ(valid(t)))
		require.NoError(t, err)
		require.Equal(t, "127.0.0.1:9091", values.AdminListen)
		require.Equal(t, ":9090", values.MetricsListen)
		require.False(t, values.Verify)
		require.Empty(t, values.FaultRepositories)
	})

	// The merge window's App, read as the listener reads it (webhook.LoadWebhookConfig): trimmed,
	// unset or blank as none.
	for _, row := range []struct {
		name, want string
		value      *string
	}{
		{name: "unset"},
		{name: "blank", value: new("   ")},
		{name: "an App id", value: new("5341305"), want: "5341305"},
		{name: "an App id with white space around it", value: new(" 5341305 \t"), want: "5341305"},
	} {
		t.Run("ENVOY_MERGE_WINDOW_APP_ID "+row.name, func(t *testing.T) {
			t.Parallel()
			settings := valid(t)
			if row.value != nil {
				settings["ENVOY_MERGE_WINDOW_APP_ID"] = *row.value
			}
			values, err := processor.ReadSettings(proctest.Environ(settings))
			require.NoError(t, err)
			require.Equal(t, row.want, values.MergeWindowApp)
		})
	}

	// Each row's malformed values. A value set to "" is set and empty; unset marks a row the
	// start requires, refused while it is absent.
	const unset = "\x00unset"
	podTokenFiles := []string{unset, "", " ", unreadable, podTokenDirectory, blankPodToken}
	if os.Geteuid() != 0 {
		podTokenFiles = append(podTokenFiles, lockedPodToken)
	}
	malformed := map[string][]string{
		hooks.ListSetting:                  {unset, "", unreadable, badList},
		"ENVOY_INTAKE_FAULT_REPOSITORIES":  {"example-org", "example-org/", "/example-repo", "example-org/a/b", "example org/repo"},
		"ENVOY_INTAKE_ADMIN_LISTEN":        {"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1", "127.0.0.1:x", "0.0.0.0:9091", ":9091", "192.0.2.1:9091"},
		"ENVOY_INTAKE_METRICS_LISTEN":      {":0", ":65536", "9090", ":x", ""},
		"NATS_URLS":                        {unset, "", " , ", "http://127.0.0.1:4222", "nats://127.0.0.1:0", "nats://127.0.0.1:65536"},
		bus.NkeySeedEnvVar:                 {"", "not-a-seed", string(accountSeed)},
		bus.NkeySeedEnvVar + "_FILE":       {"", unreadable, badSeedFile},
		bus.ServiceTokenFileEnvVar:         {"", unreadable},
		bus.ServiceGoogleAudienceEnvVar:    {"", " "},
		"ENVOY_VERDICT_APP_ID":             {unset, "", "0", "01", "x", "-5"},
		"ENVOY_GITHUB_REPOSITORY_RENAMES":  {"example-org/old", "example-org/a=example-org/a", "a/b=c/d=e/f"},
		"ENVOY_CI_VERIFY":                  {"yes", "ON", "true", " on"},
		cipherclient.BrokerURLVar:          {unset, "", "broker.example.test", "ftp://broker.example.test", "https://"},
		cipherclient.IdentityVar:           {unset, "", "device-login", "no-such-identity"},
		cipherclient.MachineTokenFileVar:   {unset, "", " "},
		cipherclient.MachineAudienceVar:    {"", " "},
		"ENVOY_INTAKE_GITHUB_READ_PROFILE": {unset, "", " "},
		"DISPATCH_URL":                     {unset, "", "dispatch.example.test", "ftp://dispatch.example.test", "https://", "https://user:secret@"},
		"ENVOY_MERGE_WINDOW_APP_ID":        {"0", "01", "x", "-5341305"},
		processor.PodTokenFileSetting:      podTokenFiles,
	}
	wellFormed := map[string]string{
		"ENVOY_GITHUB_MENTION_TRIGGER": "any text is a trigger the listener matches, and blank is the listener's default",
	}
	for _, name := range names {
		_, refused := malformed[name]
		_, why := wellFormed[name]
		require.True(t, refused != why, "%s: list its malformed values or why it has none", name)
	}
	for name := range malformed {
		require.Contains(t, names, name, "a malformed value of %s, which is no row of the table", name)
	}
	for _, listen := range []string{"ENVOY_INTAKE_ADMIN_LISTEN", "ENVOY_INTAKE_METRICS_LISTEN"} {
		ports := strings.Join(malformed[listen], " ")
		require.True(t, strings.Contains(ports, ":0 ") && strings.Contains(ports, ":65536"), "%s's rows hold ports 0 and 65536", listen)
	}
	secret := map[string]bool{bus.NkeySeedEnvVar: true, cipherclient.BrokerURLVar: true, "DISPATCH_URL": true, processor.PodTokenFileSetting: true}
	for _, name := range names {
		for _, value := range malformed[name] {
			label := value
			if value == unset {
				label = "unset"
			}
			t.Run(name+"="+strconv.Quote(label), func(t *testing.T) {
				t.Parallel()
				settings := valid(t)
				if value == unset {
					delete(settings, name)
				} else {
					settings[name] = value
				}
				if name == bus.NkeySeedEnvVar+"_FILE" {
					delete(settings, bus.NkeySeedEnvVar)
				}
				_, err := processor.ReadSettings(proctest.Environ(settings))
				require.Error(t, err, "%s=%q started", name, value)
				require.Contains(t, err.Error(), name, "the refusal of %s=%q does not name the setting", name, value)
				if secret[name] && strings.TrimSpace(value) != "" && value != unset {
					require.NotContains(t, err.Error(), value, "the refusal of %s prints its value", name)
				}
				if name == processor.PodTokenFileSetting {
					require.NotContains(t, err.Error(), lockedPodTokenText, "the refusal of %s prints the file's contents", name)
				}
			})
		}
	}
	t.Run("the seed's file wins over the seed", func(t *testing.T) {
		t.Parallel()
		settings := valid(t)
		settings[bus.NkeySeedEnvVar] = "not-a-seed"
		settings[bus.NkeySeedEnvVar+"_FILE"] = seedFile
		_, err := processor.ReadSettings(proctest.Environ(settings))
		require.NoError(t, err)
	})
	t.Run("two NATS identities", func(t *testing.T) {
		t.Parallel()
		settings := valid(t)
		settings[bus.ServiceGoogleAudienceEnvVar] = "envoy-nats"
		_, err := processor.ReadSettings(proctest.Environ(settings))
		require.ErrorContains(t, err, bus.ServiceGoogleAudienceEnvVar)
		require.ErrorContains(t, err, bus.NkeySeedEnvVar)
	})
}
