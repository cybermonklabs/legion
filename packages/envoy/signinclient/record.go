package signinclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Kind says what sort of record an entry ends.
type Kind string

const (
	KindToken        Kind = "token"
	KindCredential   Kind = "credential"
	KindSignIn       Kind = "signin"
	KindRegistration Kind = "registration"
	KindBinding      Kind = "binding"
	KindPerson       Kind = "person"
	KindService      Kind = "service"
)

func (k Kind) parts() int {
	switch k {
	case KindToken, KindCredential, KindSignIn, KindPerson, KindService:
		return 1
	case KindBinding:
		return 2
	case KindRegistration:
		return 4
	default:
		return 0
	}
}

// MaxRecordIDBytes is the longest record ID, in bytes of UTF-8. Services keep an index of the IDs, and a PostgreSQL
// B-tree index refuses an entry of more than 2,704 bytes with the default page size.
const MaxRecordIDBytes = 2048

// RecordID gives the one text that names a record of its kind. Two kinds can have the same ID, so store and match the
// kind with it. The issuer of a token, the service that looks it up and the entry that ends it must all use this
// function: an end that is written in another way misses its record.
//
// RecordID refuses an ID of more than MaxRecordIDBytes, and a part that is empty or has a control character, U+2028,
// U+2029 or U+FFFD. Refuse such a record before any token or identity depends on it. Never shorten the parts to fit.
// Without these characters, the JSON text that RecordID writes has no escapes but \" and \\. Go's decoder puts U+FFFD
// in place of damaged text, so two different names could become one.
//
// The parts of each kind are:
//   - token: the ID of the token request, which the token's lookup gives
//   - credential: the credential's ID
//   - signin: the sign-in's ID
//   - registration: "pod" or "pane", the pod's UID or the machine, the session, the ID of the row that admitted it
//   - binding: the session, the generation in decimal
//   - person, service: the exact name from the lookup. The entry ends that name for good, so the authority writes it
//     only for a name that nobody can have again.
func RecordID(kind Kind, parts ...string) (string, error) {
	count := kind.parts()
	if count == 0 {
		return "", errors.New("signinclient: the kind of record is unknown")
	}
	if len(parts) != count {
		return "", fmt.Errorf("signinclient: this kind of record is named by %d parts", count)
	}
	if slices.ContainsFunc(parts, func(part string) bool { return !plain(part) }) {
		return "", errors.New("signinclient: a part is empty or has a character that is not allowed")
	}
	switch kind {
	case KindRegistration:
		if parts[0] != "pod" && parts[0] != "pane" {
			return "", errors.New(`signinclient: a registration is for a "pod" or a "pane"`)
		}
	case KindBinding:
		generation, err := strconv.ParseUint(parts[1], 10, 64)
		if err != nil || strconv.FormatUint(generation, 10) != parts[1] {
			return "", errors.New("signinclient: a generation is a decimal number in its shortest form")
		}
	default:
		return limited(parts[0])
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(parts); err != nil {
		return "", fmt.Errorf("signinclient: write the record ID: %w", err)
	}
	return limited(strings.TrimSuffix(text.String(), "\n"))
}

func limited(id string) (string, error) {
	if len(id) > MaxRecordIDBytes {
		return "", fmt.Errorf("signinclient: a record ID is longer than %d bytes", MaxRecordIDBytes)
	}
	return id, nil
}

func plain(text string) bool {
	return text != "" && !strings.ContainsFunc(text, func(r rune) bool {
		return r == unicode.ReplacementChar || r == '\u2028' || r == '\u2029' || unicode.IsControl(r)
	})
}
