package rolelease

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The buckets that hold role-lease keys.
const (
	LeaseBucket      = "envoy_role_leases"
	SuccessionBucket = "envoy_role_succession"
)

// The keys of no generation. The hold barrier keys, wake-key and roles-fence belong to other
// owners: a scan classes them and decodes nothing under them. SuccessionMarkersKey and
// SuccessionCheckpointKey are keys of envoy_role_succession.
const (
	StampKey                = "stamp"
	AccountsMovedKey        = "accounts.moved"
	SuccessionMarkersKey    = "markers"
	SuccessionCheckpointKey = "checkpoint"
	HoldBarrierKey          = "hold.barrier"
	HoldBarrierPrefix       = "hold.barrier."
	WakeKey                 = "wake-key"
	RolesFenceKey           = "roles-fence"
)

// KindUnknownForm is the kind that a refusal names for a key of no form this package knows.
const KindUnknownForm Kind = "unknown"

// KeyInfo is what one key names: its kind, its bucket, the generation of a key that belongs to
// one (0 otherwise) and the kind's other tokens. Role is a RoleClaimKey token, which can hold one
// dot. OperationID is 64 lowercase hex for a caller-visible CONTROL and 32 for a maintenance
// operation or a clearing reset. Successor and Predecessor are a succession link's sessions.
type KeyInfo struct {
	Key             string
	Kind            Kind
	Bucket          string
	Generation      uint64
	Role            string
	Project         string
	Sequence        uint64
	IDHash          string
	GroupID         string
	OperationID     string
	SenderHash      string
	PublicationHash string
	Instance        string
	Successor       string
	Predecessor     string
}

// ParseKey reads a key of envoy_role_leases or of envoy_role_succession. It refuses every key of
// an unknown or malformed form with a *DecodeError, naming the kind whose form the key began, and
// every key whose KV subject $KV.<bucket>.<key> is longer than native.SubjectMaxBytes. It classes
// the keys of other owners as KindOtherOwner without refusing them.
func ParseKey(key string) (KeyInfo, error) {
	info, err := parseKey(key)
	if err != nil || info.Kind == KindOtherOwner {
		return info, err
	}
	if subject := len("$KV.") + len(info.Bucket) + len(".") + len(key); subject > native.SubjectMaxBytes {
		return KeyInfo{}, malformed(info.Kind, key, "its KV subject is %d bytes, past %d", subject, native.SubjectMaxBytes)
	}
	return info, nil
}

func parseKey(key string) (KeyInfo, error) {
	switch {
	case key == StampKey:
		return KeyInfo{Key: key, Kind: KindStamp, Bucket: LeaseBucket}, nil
	case key == AccountsMovedKey:
		return KeyInfo{Key: key, Kind: KindAccountsMoved, Bucket: LeaseBucket}, nil
	case key == SuccessionMarkersKey:
		return KeyInfo{Key: key, Kind: KindMarkerCheckpoint, Bucket: SuccessionBucket}, nil
	case key == SuccessionCheckpointKey:
		return KeyInfo{Key: key, Kind: KindSuccessionCheckpoint, Bucket: SuccessionBucket}, nil
	case key == HoldBarrierKey, key == WakeKey, key == RolesFenceKey, strings.HasPrefix(key, HoldBarrierPrefix):
		return KeyInfo{Key: key, Kind: KindOtherOwner, Bucket: LeaseBucket}, nil
	}
	tokens := strings.Split(key, ".")
	switch tokens[0] {
	case "dropped":
		return formRebuilt(key, tokens)
	case "link":
		return formSuccessionLink(key, tokens)
	}
	form, ok := keyForms[tokens[0]]
	if !ok {
		return KeyInfo{}, malformed(KindUnknownForm, key, "no key form begins with %q", tokens[0])
	}
	info := KeyInfo{Key: key, Kind: form.kind, Bucket: LeaseBucket}
	if len(tokens) < 2 {
		return KeyInfo{}, malformed(form.kind, key, "the key names no generation")
	}
	generation, err := parseGenerationToken(form.kind, key, tokens[1])
	if err != nil {
		return KeyInfo{}, err
	}
	info.Generation = generation
	if err := form.tail(&info, tokens[2:]); err != nil {
		return KeyInfo{}, err
	}
	return info, nil
}

// FormatKey builds the key that info names from its kind and tokens; it ignores info.Key and
// takes an empty Bucket as the kind's own. It refuses every info that ParseKey would not give
// back for the key it builds.
func FormatKey(info KeyInfo) (string, error) {
	g := generationToken(info.Generation)
	var key string
	switch info.Kind {
	case KindLease:
		key = "lease." + g + "." + info.Role
	case KindAdmission:
		key = "adm." + g + "." + info.IDHash
	case KindIndex:
		key = "seq." + g + "." + info.Role + "." + info.Project + "." + strconv.FormatUint(info.Sequence, 10)
	case KindStamp:
		key = StampKey
	case KindComplete:
		key = "complete." + g
	case KindForward:
		key = "fwd." + g
	case KindRebuilt:
		key = "dropped.rebuilt." + g
	case KindImportGroup:
		key = "kimp." + g + "." + info.Role + "." + info.GroupID
	case KindImportCoverage:
		key = "kcov." + g + "." + info.Role
	case KindControlHead:
		key = "ctl." + g + "." + info.Role
	case KindControlOperation:
		key = "ctl." + g + "." + info.Role + "." + info.OperationID
	case KindAccountsMoved:
		key = AccountsMovedKey
	case KindMarkerCheckpoint:
		key = "markers." + g
		if info.Bucket == SuccessionBucket {
			key = SuccessionMarkersKey
		}
	case KindPendingRefund:
		key = PendingRefundKey{Generation: info.Generation, SenderHash: info.SenderHash, PublicationHash: info.PublicationHash, Instance: info.Instance}.String()
	case KindSuccessionLink:
		key = "link." + info.Successor + "." + info.Predecessor
	case KindSuccessionCheckpoint:
		key = SuccessionCheckpointKey
	default:
		return "", malformed(KindUnknownForm, "", "no key form of kind %q", info.Kind)
	}
	parsed, err := ParseKey(key)
	if err != nil {
		return "", err
	}
	info.Key = key
	if info.Bucket == "" {
		info.Bucket = parsed.Bucket
	}
	if parsed != info {
		return "", malformed(info.Kind, key, "the key reads back as %+v", parsed)
	}
	return key, nil
}

// LeaseKey returns lease.<generation>.<role>.
func LeaseKey(generation uint64, role string) (string, error) {
	return FormatKey(KeyInfo{Kind: KindLease, Generation: generation, Role: role})
}

// CompleteKey returns complete.<generation>.
func CompleteKey(generation uint64) (string, error) {
	return FormatKey(KeyInfo{Kind: KindComplete, Generation: generation})
}

type keyForm struct {
	kind Kind
	tail func(info *KeyInfo, tail []string) error
}

var keyForms = map[string]keyForm{
	"lease":    {KindLease, formRoleOnly},
	"adm":      {KindAdmission, formAdmission},
	"seq":      {KindIndex, formIndex},
	"complete": {KindComplete, formGenerationOnly},
	"fwd":      {KindForward, formGenerationOnly},
	"kimp":     {KindImportGroup, formImportGroup},
	"kcov":     {KindImportCoverage, formRoleOnly},
	"ctl":      {KindControlHead, formControl},
	"markers":  {KindMarkerCheckpoint, formGenerationOnly},
	"refund":   {KindPendingRefund, formRefund},
}

func formRebuilt(key string, tokens []string) (KeyInfo, error) {
	if len(tokens) != 3 || tokens[1] != "rebuilt" {
		return KeyInfo{}, malformed(KindRebuilt, key, "the one key of the dropped. family is dropped.rebuilt.<generation>")
	}
	generation, err := parseGenerationToken(KindRebuilt, key, tokens[2])
	if err != nil {
		return KeyInfo{}, err
	}
	return KeyInfo{Key: key, Kind: KindRebuilt, Bucket: LeaseBucket, Generation: generation}, nil
}

func formSuccessionLink(key string, tokens []string) (KeyInfo, error) {
	if len(tokens) != 3 || !native.ValidNativeSessionID(tokens[1]) || !native.ValidNativeSessionID(tokens[2]) {
		return KeyInfo{}, malformed(KindSuccessionLink, key, "the key is not link.<successor>.<predecessor> of two session ids")
	}
	return KeyInfo{Key: key, Kind: KindSuccessionLink, Bucket: SuccessionBucket, Successor: tokens[1], Predecessor: tokens[2]}, nil
}

func formGenerationOnly(info *KeyInfo, tail []string) error {
	if len(tail) != 0 {
		return malformed(info.Kind, info.Key, "the key holds %d tokens after its generation", len(tail))
	}
	return nil
}

func formRoleOnly(info *KeyInfo, tail []string) error {
	return takeRole(info, tail)
}

func formAdmission(info *KeyInfo, tail []string) error {
	if len(tail) != 1 || !isLowerHex(tail[0], 64) {
		return malformed(info.Kind, info.Key, "the key names no 64-character lowercase hex id hash")
	}
	info.IDHash = tail[0]
	return nil
}

func formIndex(info *KeyInfo, tail []string) error {
	if len(tail) < 3 {
		return malformed(info.Kind, info.Key, "the key names no role, project and sequence")
	}
	project, sequence := tail[len(tail)-2], tail[len(tail)-1]
	if !isProjectToken(project) {
		return malformed(info.Kind, info.Key, "%q is not a project key", project)
	}
	seq, err := parseSequenceToken(info.Kind, info.Key, sequence)
	if err != nil {
		return err
	}
	info.Project, info.Sequence = project, seq
	return takeRole(info, tail[:len(tail)-2])
}

func formImportGroup(info *KeyInfo, tail []string) error {
	if len(tail) < 2 || !isLowerHex(tail[len(tail)-1], 64) {
		return malformed(info.Kind, info.Key, "the key names no 64-character lowercase hex group id")
	}
	info.GroupID = tail[len(tail)-1]
	return takeRole(info, tail[:len(tail)-1])
}

func formControl(info *KeyInfo, tail []string) error {
	switch {
	case len(tail) == 1 || len(tail) == 2 && isRoleKeyToken(strings.Join(tail, ".")):
		return takeRole(info, tail)
	case len(tail) == 0:
		return malformed(info.Kind, info.Key, "the key names no role")
	}
	info.Kind = KindControlOperation
	id := tail[len(tail)-1]
	if !isLowerHex(id, 64) && !isLowerHex(id, 32) {
		return malformed(info.Kind, info.Key, "the operation id %q is neither 64 nor 32 lowercase hex characters", id)
	}
	info.OperationID = id
	return takeRole(info, tail[:len(tail)-1])
}

func formRefund(info *KeyInfo, tail []string) error {
	if len(tail) != 3 {
		return malformed(info.Kind, info.Key, "the key is not refund.<generation>.<sender-hash>.<publication-hash>.<instance>")
	}
	switch {
	case !isLowerHex(tail[0], 64):
		return malformed(info.Kind, info.Key, "the sender hash is not 64 lowercase hex characters")
	case !isLowerHex(tail[1], 64):
		return malformed(info.Kind, info.Key, "the publication hash is not 64 lowercase hex characters")
	case !isLowerHex(tail[2], 32):
		return malformed(info.Kind, info.Key, "the reservation instance is not 32 lowercase hex characters")
	}
	info.SenderHash, info.PublicationHash, info.Instance = tail[0], tail[1], tail[2]
	return nil
}

func takeRole(info *KeyInfo, tokens []string) error {
	role := strings.Join(tokens, ".")
	if len(tokens) == 0 || len(tokens) > 2 || !isRoleKeyToken(role) {
		return malformed(info.Kind, info.Key, "%q is not a role key", role)
	}
	info.Role = role
	return nil
}

var (
	keyRoleNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	keyProjectPattern  = regexp.MustCompile(contracts.ProjectKeyPattern)
)

func isRoleKeyToken(token string) bool {
	claim, err := contracts.RoleClaimOf(token)
	if err != nil || claim.Key != token || !keyRoleNamePattern.MatchString(claim.Role) {
		return false
	}
	_, err = native.RoleMailboxSubject(claim.Project, claim.Role)
	return err == nil
}

func isProjectToken(project string) bool {
	return project == contracts.NoProject || keyProjectPattern.MatchString(project)
}

func parseSequenceToken(kind Kind, key, token string) (uint64, error) {
	if token == "" || token[0] == '0' || len(token) > 16 {
		return 0, malformed(kind, key, "%q is no sequence", token)
	}
	seq, err := strconv.ParseUint(token, 10, 64)
	if err != nil || seq > MaxCounter {
		return 0, malformed(kind, key, "%q is no sequence from 1 to 2^53-1", token)
	}
	return seq, nil
}
