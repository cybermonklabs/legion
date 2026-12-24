package rolelease

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// IndexEntry is the value of an expiry index key, seq.<generation>.<role key>.<project>.<sequence>:
// the key of its message's admission record, which names the same generation, so the expiry pass
// finds each record by role, project and stream sequence.
type IndexEntry struct {
	Admission string
}

type indexEntryWire struct {
	Admission *string `json:"admission,omitzero"`
}

type indexKeyParts struct {
	generation uint64
	role       string
	project    string
	sequence   uint64
}

func indexKey(generation uint64, role, project string, sequence uint64) string {
	return "seq." + generationToken(generation) + "." + role + "." + project + "." + strconv.FormatUint(sequence, 10)
}

func parseIndexKey(key string) (indexKeyParts, error) {
	tokens := strings.Split(key, ".")
	if len(tokens) < 5 || len(tokens) > 6 || tokens[0] != "seq" {
		return indexKeyParts{}, malformed(KindIndex, key, "the key is not seq.<generation>.<role key>.<project>.<sequence>")
	}
	generation, err := parseGenerationToken(KindIndex, key, tokens[1])
	if err != nil {
		return indexKeyParts{}, err
	}
	role := strings.Join(tokens[2:len(tokens)-2], ".")
	project := tokens[len(tokens)-2]
	if !validRoleToken(role) {
		return indexKeyParts{}, malformed(KindIndex, key, "%q is no role key", role)
	}
	if !validProjectToken(project) {
		return indexKeyParts{}, malformed(KindIndex, key, "%q is no project", project)
	}
	sequence, err := parseCounterToken(KindIndex, key, tokens[len(tokens)-1])
	if err != nil {
		return indexKeyParts{}, err
	}
	return indexKeyParts{generation: generation, role: role, project: project, sequence: sequence}, nil
}

// EncodeIndexEntry encodes the value of the index key key. It refuses an entry whose admission key
// is malformed or names another generation than key.
func EncodeIndexEntry(key string, entry IndexEntry) ([]byte, error) {
	if err := checkIndexEntry(key, entry); err != nil {
		return nil, err
	}
	return encodeCanonical(indexEntryWire{Admission: &entry.Admission})
}

// DecodeIndexEntry strictly decodes the value stored at the index key key.
func DecodeIndexEntry(key string, data []byte) (IndexEntry, error) {
	var wire indexEntryWire
	if err := decodeStrict(KindIndex, key, data, &wire); err != nil {
		return IndexEntry{}, err
	}
	c := recordCheck{kind: KindIndex, key: key}
	entry := IndexEntry{Admission: c.text("admission", wire.Admission)}
	if c.err != nil {
		return IndexEntry{}, c.err
	}
	if err := checkIndexEntry(key, entry); err != nil {
		return IndexEntry{}, err
	}
	return entry, nil
}

func checkIndexEntry(key string, entry IndexEntry) error {
	parts, err := parseIndexKey(key)
	if err != nil {
		return err
	}
	generation, _, err := parseAdmissionKey(entry.Admission)
	if err != nil {
		return malformed(KindIndex, key, "member \"admission\" is no admission key: %w", err)
	}
	if generation != parts.generation {
		return malformed(KindIndex, key, "member \"admission\" names generation %d, and the key generation %d", generation, parts.generation)
	}
	return nil
}

// CopyRecordToGeneration is a generation copy, into generation to, of one key of the admission,
// index, import, pending-refund, ctl, fwd, dropped.rebuilt and collection-checkpoint kinds, and its
// value. It decodes the value strictly first. An admission record, an import group and a coverage
// record keep their bytes, so a SEND record keeps its creation time, wake-pending mark and wake id;
// an index entry names the admission key of the new generation; a pending refund changes its
// generation in key and value together and keeps its reservation instance. carried is false for the
// ctl keys, fwd, dropped.rebuilt and the collection checkpoint, which no generation copy carries:
// the new generation starts each of them absent, or rebuilds it.
func CopyRecordToGeneration(key string, value []byte, to uint64) (copied string, copiedValue []byte, carried bool, err error) {
	if to == 0 || to > MaxCounter {
		return "", nil, false, fmt.Errorf("rolelease: generation %d is outside 1 to 2^53-1", to)
	}
	switch prefix, _, _ := strings.Cut(key, "."); prefix {
	case "adm":
		_, idHash, err := parseAdmissionKey(key)
		if err == nil {
			_, err = DecodeAdmissionRecord(key, value)
		}
		if err != nil {
			return "", nil, false, err
		}
		return admissionKey(to, idHash), slices.Clone(value), true, nil
	case "seq":
		parts, err := parseIndexKey(key)
		if err != nil {
			return "", nil, false, err
		}
		entry, err := DecodeIndexEntry(key, value)
		if err != nil {
			return "", nil, false, err
		}
		_, idHash, _ := parseAdmissionKey(entry.Admission)
		copied = indexKey(to, parts.role, parts.project, parts.sequence)
		copiedValue, err = EncodeIndexEntry(copied, IndexEntry{Admission: admissionKey(to, idHash)})
		return copied, copiedValue, err == nil, err
	case "kimp":
		_, role, groupID, err := parseImportGroupKey(key)
		if err == nil {
			_, err = DecodeImportGroup(key, value)
		}
		if err != nil {
			return "", nil, false, err
		}
		return importGroupKey(to, role, groupID), slices.Clone(value), true, nil
	case "kcov":
		_, role, err := parseImportCoverageKey(key)
		if err == nil {
			_, err = DecodeImportCoverage(key, value)
		}
		if err != nil {
			return "", nil, false, err
		}
		return importCoverageKey(to, role), slices.Clone(value), true, nil
	case "refund":
		refund, err := DecodePendingRefund(key, value)
		if err != nil {
			return "", nil, false, err
		}
		refund = refund.ForGeneration(to)
		copied = refund.Key().String()
		copiedValue, err = EncodePendingRefund(copied, refund)
		return copied, copiedValue, err == nil, err
	case "ctl", "fwd", "dropped", "markers":
		return "", nil, false, nil
	}
	return "", nil, false, fmt.Errorf("rolelease: %q is no key that a generation copy decides", key)
}

var (
	roleNamePattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	projectTokenPattern = regexp.MustCompile(contracts.ProjectKeyPattern)
)

func validRoleToken(token string) bool {
	if len(token) > contracts.SubjectMaxBytes {
		return false
	}
	claim, err := contracts.RoleClaimOf(token)
	return err == nil && claim.Key == token && roleNamePattern.MatchString(claim.Role)
}

func validProjectToken(token string) bool {
	return token == contracts.NoProject || projectTokenPattern.MatchString(token)
}

func validStreamToken(token string) bool { return isLowerHex(token, 32) }

func validSessionToken(token string) bool { return native.ValidNativeSessionID(token) }

func validProcessToken(token string) bool {
	return len(token) <= native.PresenceClientInstanceIDMaxBytes && validText(token)
}

func validPublicationID(id string) bool { return id != "" && validText(id) }

func validText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func parseCounterToken(kind Kind, key, token string) (uint64, error) {
	if token == "" || token[0] == '0' || len(token) > 16 {
		return 0, malformed(kind, key, "%q is no sequence", token)
	}
	value, err := strconv.ParseUint(token, 10, 64)
	if err != nil || value > MaxCounter {
		return 0, malformed(kind, key, "%q is no sequence from 1 to 2^53-1", token)
	}
	return value, nil
}

type recordCheck struct {
	kind Kind
	key  string
	err  error
}

func (c *recordCheck) fail(format string, args ...any) {
	if c.err == nil {
		c.err = malformed(c.kind, c.key, format, args...)
	}
}

func (c *recordCheck) present(member string, ok bool) bool {
	if !ok {
		c.fail("member %q is missing", member)
	}
	return ok
}

func (c *recordCheck) text(member string, value *string) string {
	if !c.present(member, value != nil) {
		return ""
	}
	if *value == "" || !validText(*value) {
		c.fail("member %q is not a non-empty text with no control character", member)
	}
	return *value
}

func (c *recordCheck) counter(member string, value *uint64, least uint64) uint64 {
	if !c.present(member, value != nil) {
		return 0
	}
	if *value < least || *value > MaxCounter {
		c.fail("member %q is %d, outside %d to 2^53-1", member, *value, least)
	}
	return *value
}

func (c *recordCheck) stream(member string, value *string) string {
	if !c.present(member, value != nil) {
		return ""
	}
	if !validStreamToken(*value) {
		c.fail("member %q is not 32 lowercase hex characters", member)
	}
	return *value
}

func (c *recordCheck) hex(member string, value *string, length int) string {
	if !c.present(member, value != nil) {
		return ""
	}
	if !isLowerHex(*value, length) {
		c.fail("member %q is not %d lowercase hex characters", member, length)
	}
	return *value
}

func (c *recordCheck) flag(member string, value *bool) bool {
	if value == nil {
		return false
	}
	if !*value {
		c.fail("member %q is false; a record omits a mark it does not set", member)
	}
	return *value
}
