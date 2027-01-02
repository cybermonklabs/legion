package natslayout_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
)

const levelLine = `server_metadata: {"envoy-login-level": "1"}` + "\n"

func hubFile(t *testing.T, golden string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "infra", "core", "testdata", golden))
	require.NoError(t, err)
	return string(raw)
}

func entryFor(name, text string) string {
	sum := sha256.Sum256([]byte(text))
	return name + " " + hex.EncodeToString(sum[:])
}

func withEntry(t *testing.T, name, text string) string {
	t.Helper()
	written, err := natslayout.WithFileEntry(name, []byte(text))
	require.NoError(t, err)
	return string(written)
}

const linkToNewServers = `mappings {
  "$JS.OLD.API.>": "$JS.API.>"
}
leafnodes {
  remotes: [
    {
      url: "nats-leaf://new-hub:7422"
      nkey: $NATS_HUB_LINK_SEED
    }
  ]
}
`

func TestFileEntryNamesTheFileAndTheHashOfTheRestOfIt(t *testing.T) {
	t.Parallel()
	accounts := hubFile(t, "authorization-containment.golden")
	level := hubFile(t, "authorization-callout.golden") + levelLine
	for name, c := range map[string]struct{ text, want string }{
		"accounts and no level": {accounts, accounts + `server_metadata: {"envoy-file": "` + entryFor("example-config", accounts) + "\"}\n"},
		"a level and no accounts": {level, strings.TrimSuffix(level, levelLine) +
			`server_metadata: {"envoy-login-level": "1", "envoy-file": "` + entryFor("example-config", level) + "\"}\n"},
		"a level before other lines": {levelLine + accounts, `server_metadata: {"envoy-login-level": "1", "envoy-file": "` +
			entryFor("example-config", levelLine+accounts) + "\"}\n" + accounts},
		"a level and the link to other servers": {levelLine + linkToNewServers, `server_metadata: {"envoy-login-level": "1", "envoy-file": "` +
			entryFor("example-config", levelLine+linkToNewServers) + "\"}\n" + linkToNewServers},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			written := withEntry(t, "example-config", c.text)
			require.Equal(t, c.want, written)
			require.Equal(t, written, withEntry(t, "example-config", written), "a second write over the first")

			entry, err := natslayout.FileEntryOf([]byte(written))
			require.NoError(t, err)
			require.Equal(t, entryFor("example-config", c.text), entry)
			require.Contains(t, withEntry(t, "other.config-2", written), entryFor("other.config-2", c.text), "a write under another name")
		})
	}
}

func TestFileEntryWrittenAnewTakesTheHashOfTheChangedFile(t *testing.T) {
	t.Parallel()
	text := hubFile(t, "authorization-containment.golden")
	written := withEntry(t, "example-config", text)
	changed := func(text string) string { return strings.Replace(text, "ping_max: 2", "ping_max: 3", 1) }
	require.NotEqual(t, text, changed(text))
	require.Equal(t, withEntry(t, "example-config", changed(text)), withEntry(t, "example-config", changed(written)))

	line := `server_metadata: {"envoy-file": "` + entryFor("example-config", text+"max_payload: 1MB\n") + "\"}\n"
	require.Equal(t, text+line+"max_payload: 1MB\n", withEntry(t, "example-config", written+"max_payload: 1MB\n"), "a line added after the entry's stays after it")
}

func TestFileEntryOfAFileWithNoneOfItsOwnIsRefused(t *testing.T) {
	t.Parallel()
	text := hubFile(t, "authorization-containment.golden")
	written := withEntry(t, "example-config", text)
	hash := strings.TrimPrefix(entryFor("example-config", text), "example-config ")
	for name, c := range map[string]struct{ text, says string }{
		"no metadata":         {text, "no envoy-file entry"},
		"a level alone":       {text + levelLine, "no envoy-file entry"},
		"a changed file":      {strings.Replace(written, "ping_max: 2", "ping_max: 3", 1), "not the hash of this file"},
		"another hash":        {strings.Replace(written, hash, strings.Repeat("0", 64), 1), "not the hash of this file"},
		"no hash":             {strings.Replace(written, " "+hash, "", 1), "a name and a hash"},
		"a hash in capitals":  {strings.Replace(written, hash, strings.ToUpper(hash), 1), "a name and a hash"},
		"a name with a gap":   {strings.Replace(written, `"example-config `, `"example..config `, 1), "a name and a hash"},
		"two entries":         {strings.Replace(written, `{"envoy-file": `, `{"envoy-file": "`+entryFor("other-config", text)+`", "envoy-file": `, 1), "server_metadata"},
		"a name of two words": {strings.Replace(written, `"example-config `, `"example config `, 1), "a name and a hash"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := natslayout.FileEntryOf([]byte(c.text))
			require.ErrorContains(t, err, c.says)
		})
	}
}

func TestFileEntryIsWrittenOnlyIntoTheFormThatTheRenderWrites(t *testing.T) {
	t.Parallel()
	text := hubFile(t, "authorization-containment.golden")
	for name, c := range map[string]struct{ name, text, says string }{
		"a name with a space":            {"example config", text, "no ConfigMap's name"},
		"a name with a quote":            {`example"config`, text, "no ConfigMap's name"},
		"a name with a gap":              {"example..config", text, "no ConfigMap's name"},
		"a part that begins with a dash": {"example.-config", text, "no ConfigMap's name"},
		"a name of 254 characters":       {strings.Repeat("a", 254), text, "no ConfigMap's name"},
		"no name":                        {"", text, "no ConfigMap's name"},
		"no newline at the end":          {"example-config", strings.TrimSuffix(text, "\n"), "newline"},
		"an empty metadata block":        {"example-config", text + "server_metadata: {}\n", "server_metadata"},
		"a metadata block on two lines":  {"example-config", text + "server_metadata: {\n\"envoy-login-level\": \"1\"}\n", "server_metadata"},
		"a metadata block in capitals":   {"example-config", text + "Server_Metadata: {\"envoy-login-level\": \"1\"}\n", "server_metadata"},
		"two metadata blocks":            {"example-config", text + levelLine + levelLine, "server_metadata"},
		"a metadata block in an account": {"example-config", strings.Replace(text, "accounts {\n", "accounts {\n"+levelLine, 1) + levelLine, "server_metadata"},
		"a file in one pair of braces":   {"example-config", "{\n" + text + "}\n", "closing brace"},
		"a file with an include":         {"example-config", text + "include other.conf\n", "include"},
		"another variable":               {"example-config", strings.Replace(linkToNewServers, "$NATS_HUB_LINK_SEED", "$HOME", 1), "a variable reference"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := natslayout.WithFileEntry(c.name, []byte(c.text))
			require.ErrorContains(t, err, c.says)
		})
	}
}
