package natslayout

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"
)

// FileEntryKey is the key of server_metadata under which a hub's auth.conf names itself. Each of the
// hub's servers reports the entry in its metadata, which shows the file that the server runs. A
// server's own config_digest cannot show it, since the servers of one hub have configurations that
// differ around the one auth.conf.
//
// The entry's text is the name of the ConfigMap that holds the file, one space, and the hex SHA-256
// of the file without the entry.
const FileEntryKey = "envoy-file"

var (
	configMapName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
	metadataLine   = regexp.MustCompile(`(?m)^server_metadata: \{("[^"\\\n]*": "[^"\\\n]*"(?:, "[^"\\\n]*": "[^"\\\n]*")*)\}\n`)
	metadataEntry  = regexp.MustCompile(`"([^"]*)": "([^"]*)"`)
	fileEntryValue = regexp.MustCompile(`^([a-z0-9.-]+) ([0-9a-f]{64})$`)
)

var errNoFileEntry = fmt.Errorf("natslayout: auth.conf holds no %s entry", FileEntryKey)

// WithFileEntry returns authConf, a file as the hub's render writes it, with the entry FileEntryKey
// for the ConfigMap named name: in the file's server_metadata line, last, or in a line of its own at
// the end of a file that has none. An entry that the file already holds is written anew in its place.
// No other byte changes. It refuses a file that PrepareConf refuses and a server_metadata that is not
// one line as the render writes it.
func WithFileEntry(name string, authConf []byte) ([]byte, error) {
	if !isConfigMapName(name) {
		return nil, fmt.Errorf("natslayout: %q is no ConfigMap's name", name)
	}
	read, err := readFileEntry(authConf)
	if err != nil {
		return nil, err
	}
	return read.written(name)
}

// RenewFileEntry is WithFileEntry under the name that the file's entry already holds, for a caller
// that changes the text of a file and does not know which ConfigMap holds it. A hub with a layout step
// needs a new name for a new text, which hubfile.ConfigMapName gives. It refuses a file without an entry.
func RenewFileEntry(authConf []byte) ([]byte, error) {
	read, err := readFileEntry(authConf)
	if err != nil {
		return nil, err
	}
	name, _, err := read.parts()
	if err != nil {
		return nil, err
	}
	return read.written(name)
}

// FileEntryOf is the entry that authConf holds, as a server that runs the file reports it. It refuses
// a file without an entry, and one whose entry is not the hash of the file, which WithFileEntry or
// RenewFileEntry did not write last.
func FileEntryOf(authConf []byte) (string, error) {
	read, err := readFileEntry(authConf)
	if err != nil {
		return "", err
	}
	name, hash, err := read.parts()
	if err != nil {
		return "", err
	}
	if hash != read.hash() {
		return "", fmt.Errorf("natslayout: the %s entry of auth.conf holds a hash that is not the hash of this file", FileEntryKey)
	}
	return name + " " + hash, nil
}

// FileHashOf is the hex SHA-256 of authConf without its entry, as the entry holds it. It is the same
// with the entry and without it, so a ConfigMap's name can hold it too.
func FileHashOf(authConf []byte) (string, error) {
	read, err := readFileEntry(authConf)
	if err != nil {
		return "", err
	}
	return read.hash(), nil
}

// IsFileEntry is whether text has the form of an entry FileEntryKey: a ConfigMap's name, one space and
// a hex SHA-256. It says nothing of the file that holds it, which FileEntryOf does.
func IsFileEntry(text string) bool {
	_, _, ok := fileEntryParts(text)
	return ok
}

func fileEntryParts(text string) (name, hash string, ok bool) {
	parts := fileEntryValue.FindStringSubmatch(text)
	if parts == nil || !isConfigMapName(parts[1]) {
		return "", "", false
	}
	return parts[1], parts[2], true
}

const longestObjectName = 253

func isConfigMapName(name string) bool {
	return len(name) <= longestObjectName && configMapName.MatchString(name)
}

type fileEntryText struct {
	before, after []byte
	others        []string
	present       bool
	value         string
}

func readFileEntry(authConf []byte) (fileEntryText, error) {
	declared, err := metadataOf(authConf)
	if err != nil {
		return fileEntryText{}, err
	}
	at := metadataLine.FindSubmatchIndex(authConf)
	if at == nil {
		switch {
		case declared != nil:
			return fileEntryText{}, errMetadataForm
		case !bytes.HasSuffix(authConf, []byte{'\n'}):
			return fileEntryText{}, errors.New("natslayout: auth.conf does not end in a newline, as the render writes it")
		}
		return fileEntryText{before: authConf}, nil
	}
	read := fileEntryText{before: authConf[:at[0]], after: authConf[at[1]:]}
	found := map[string]string{}
	for _, entry := range metadataEntry.FindAllSubmatch(authConf[at[2]:at[3]], -1) {
		key, value := string(entry[1]), string(entry[2])
		if _, twice := found[key]; twice {
			return fileEntryText{}, errMetadataForm
		}
		found[key] = value
		if key == FileEntryKey {
			read.present, read.value = true, value
		} else {
			read.others = append(read.others, string(entry[0]))
		}
	}
	if !maps.Equal(found, declared) {
		return fileEntryText{}, errMetadataForm
	}
	return read, nil
}

var errMetadataForm = errors.New("natslayout: the server_metadata of auth.conf is not one line of texts, as the render writes it")

func metadataOf(authConf []byte) (map[string]string, error) {
	prepared, err := PrepareConf(authConf, ConfAllowance{})
	if err != nil {
		return nil, fmt.Errorf("natslayout: auth.conf: %w", err)
	}
	parsed, err := conf.Parse(string(prepared))
	if err != nil {
		return nil, errors.New("natslayout: nats-server's configuration parser refuses auth.conf")
	}
	var declared map[string]string
	for key, value := range parsed {
		if !strings.EqualFold(key, "server_metadata") {
			continue
		}
		entries, ok := value.(map[string]any)
		if !ok || declared != nil {
			return nil, errMetadataForm
		}
		declared = map[string]string{}
		for name, value := range entries {
			text, ok := value.(string)
			if !ok {
				return nil, errMetadataForm
			}
			declared[name] = text
		}
	}
	return declared, nil
}

func (f fileEntryText) parts() (name, hash string, err error) {
	if !f.present {
		return "", "", errNoFileEntry
	}
	name, hash, ok := fileEntryParts(f.value)
	if !ok {
		return "", "", fmt.Errorf("natslayout: the %s entry of auth.conf is not a name and a hash", FileEntryKey)
	}
	return name, hash, nil
}

func (f fileEntryText) text(entries []string) []byte {
	line := ""
	if len(entries) > 0 {
		line = "server_metadata: {" + strings.Join(entries, ", ") + "}\n"
	}
	return slices.Concat(f.before, []byte(line), f.after)
}

func (f fileEntryText) hash() string {
	sum := sha256.Sum256(f.text(f.others))
	return hex.EncodeToString(sum[:])
}

func (f fileEntryText) written(name string) ([]byte, error) {
	entry := fmt.Sprintf("%q: %q", FileEntryKey, name+" "+f.hash())
	text := f.text(append(slices.Clone(f.others), entry))
	if _, err := FileEntryOf(text); err != nil {
		return nil, err
	}
	return text, nil
}
