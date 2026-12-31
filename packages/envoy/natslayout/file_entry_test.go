package natslayout_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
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

func TestFileEntryRenewedKeepsItsNameAndTakesTheHashOfTheChangedFile(t *testing.T) {
	t.Parallel()
	const tag, closed = `server_tags: ["envoy-layout-containment"]`, `server_tags: ["envoy-layout-containment", "closed"]`
	text := hubFile(t, "authorization-containment.golden")
	require.Contains(t, text, tag)
	written := withEntry(t, "example-config", text)
	changed := strings.Replace(text, tag, closed, 1)

	renewed, err := natslayout.RenewFileEntry([]byte(strings.Replace(written, tag, closed, 1)))
	require.NoError(t, err)
	require.Equal(t, withEntry(t, "example-config", changed), string(renewed))

	line := `server_metadata: {"envoy-file": "` + entryFor("example-config", text+"ping_max: 3\n") + "\"}\n"
	renewed, err = natslayout.RenewFileEntry([]byte(written + "ping_max: 3\n"))
	require.NoError(t, err)
	require.Equal(t, text+line+"ping_max: 3\n", string(renewed), "a line added after the entry's stays after it")
}

func TestFileEntryOfAFileWithNoneOfItsOwnIsRefused(t *testing.T) {
	t.Parallel()
	text := hubFile(t, "authorization-containment.golden")
	written := withEntry(t, "example-config", text)
	hash := strings.TrimPrefix(entryFor("example-config", text), "example-config ")
	for name, c := range map[string]struct {
		text, says string
		renews     bool
	}{
		"no metadata":         {text, "no envoy-file entry", false},
		"a level alone":       {text + levelLine, "no envoy-file entry", false},
		"a changed file":      {strings.Replace(written, "ping_max: 2", "ping_max: 3", 1), "not the hash of this file", true},
		"another hash":        {strings.Replace(written, hash, strings.Repeat("0", 64), 1), "not the hash of this file", true},
		"no hash":             {strings.Replace(written, " "+hash, "", 1), "a name and a hash", false},
		"a hash in capitals":  {strings.Replace(written, hash, strings.ToUpper(hash), 1), "a name and a hash", false},
		"a name with a gap":   {strings.Replace(written, `"example-config `, `"example..config `, 1), "a name and a hash", false},
		"two entries":         {strings.Replace(written, `{"envoy-file": `, `{"envoy-file": "`+entryFor("other-config", text)+`", "envoy-file": `, 1), "server_metadata", false},
		"a name of two words": {strings.Replace(written, `"example-config `, `"example config `, 1), "a name and a hash", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := natslayout.FileEntryOf([]byte(c.text))
			require.ErrorContains(t, err, c.says)
			renewed, err := natslayout.RenewFileEntry([]byte(c.text))
			if !c.renews {
				require.ErrorContains(t, err, c.says)
				return
			}
			require.NoError(t, err)
			_, err = natslayout.FileEntryOf(renewed)
			require.NoError(t, err)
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
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := natslayout.WithFileEntry(c.name, []byte(c.text))
			require.ErrorContains(t, err, c.says)
		})
	}
}
