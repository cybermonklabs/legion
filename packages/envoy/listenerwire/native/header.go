package native

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The native subjects the copy headers name. The subject builders own them; these private copies
// keep this file's checks standing on their own.
const (
	sessionMailboxPrefix = "notifications.envoy.mailbox.session."
	roleMailboxPrefix    = "notifications.envoy.mailbox.role."
	mailboxFencePrefix   = "notifications.envoy.mailbox.fence."
)

var (
	projectKey = regexp.MustCompile(projectKeyPattern)
	streamID   = regexp.MustCompile(streamIDPattern)
)

// HeaderField is one header line: a name and one value.
type HeaderField struct {
	Name  string
	Value string
}

// Headers is one header block, in order. The copy and frame builders write one, which a vector
// compares byte for byte; Map gives the nats.Header a publish takes.
type Headers []HeaderField

// Map is h as a nats.Header holds it: each name to its values in order.
func (h Headers) Map() map[string][]string {
	m := make(map[string][]string, len(h))
	for _, field := range h {
		m[field.Name] = append(m[field.Name], field.Value)
	}
	return m
}

// EncodeHeaderBlock is the header block NATS sends for h: "NATS/1.0\r\n", one "Name: value\r\n"
// line for each field in order, then "\r\n". A name is printable ASCII without a colon; a value
// holds no carriage return or line feed.
func EncodeHeaderBlock(h Headers) ([]byte, error) {
	size := 12
	for _, field := range h {
		size += len(field.Name) + len(field.Value) + 4
	}
	block := make([]byte, 0, size)
	block = append(block, "NATS/1.0\r\n"...)
	for _, field := range h {
		if !validHeaderName(field.Name) {
			return nil, fmt.Errorf("native: %q is no header name", field.Name)
		}
		if strings.ContainsAny(field.Value, "\r\n") {
			return nil, fmt.Errorf("native: header %s holds a line break", field.Name)
		}
		block = append(block, field.Name...)
		block = append(block, ": "...)
		block = append(block, field.Value...)
		block = append(block, "\r\n"...)
	}
	return append(block, "\r\n"...), nil
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		if c := name[i]; c < '!' || c > '~' || c == ':' {
			return false
		}
	}
	return true
}

// CopyHeaderFits reports whether a copy header block of size encoded bytes keeps
// CopyHeaderMaxBytes.
func CopyHeaderFits(size int) bool {
	return size <= CopyHeaderMaxBytes
}

// FormatSequence is a sequence's header value: decimal, no sign and no leading zero.
func FormatSequence(seq uint64) string {
	return strconv.FormatUint(seq, 10)
}

// ParseSequence is the sequence a header value names, and false for anything but
// FormatSequence's form.
func ParseSequence(value string) (uint64, bool) {
	if value == "" || (len(value) > 1 && value[0] == '0') {
		return 0, false
	}
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	seq, err := strconv.ParseUint(value, 10, 64)
	return seq, err == nil
}

var (
	epoch       = time.Unix(0, 0)
	latestStore = time.Unix(0, math.MaxInt64)
)

// FormatNatsTimeStamp is t as NATS writes Nats-Time-Stamp on a republish: time.RFC3339Nano in
// UTC, so the fraction drops its trailing zeros and is left out when it is zero. The time is from
// the Unix epoch to the largest a signed 64-bit nanosecond count holds, as a stream stores it.
func FormatNatsTimeStamp(t time.Time) (string, error) {
	if t.Before(epoch) || t.After(latestStore) {
		return "", fmt.Errorf("native: %s is no stored time", t)
	}
	return t.UTC().Format(time.RFC3339Nano), nil
}

// ParseNatsTimeStamp is the time a Nats-Time-Stamp names, and false for any text
// FormatNatsTimeStamp does not write.
func ParseNatsTimeStamp(value string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || t.Before(epoch) || t.After(latestStore) || t.UTC().Format(time.RFC3339Nano) != value {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// ValidStreamID reports whether value is a mailbox or source stream identity: 1 to
// StreamIDMaxBytes letters, digits, '.', '_' or '-', none of which a header value or a JSON
// string escapes.
func ValidStreamID(value string) bool {
	return streamID.MatchString(value)
}

// validSubjectToken reports whether t is one subject token: UTF-8 with no '.', '*' or '>', no
// character unicode.IsSpace reports and no control character.
func validSubjectToken(t string) bool {
	if t == "" || !utf8.ValidString(t) {
		return false
	}
	for _, r := range t {
		if r == '.' || r == '*' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validOriginSubject reports whether value is an Envoy-Origin-Subject: a subject of at most
// SubjectMaxBytes bytes whose every token validSubjectToken takes.
func validOriginSubject(value string) bool {
	if value == "" || len(value) > SubjectMaxBytes {
		return false
	}
	for token := range strings.SplitSeq(value, ".") {
		if !validSubjectToken(token) {
			return false
		}
	}
	return true
}

// validOriginProject reports whether value is an Envoy-Origin-Project: empty for a source of no
// project, else a project key.
func validOriginProject(value string) bool {
	return value == "" || projectKey.MatchString(value)
}

// mailboxKindOf is the mailbox kind of a mailbox subject, and "" for any other subject: a session
// mailbox notifications.envoy.mailbox.session.<sid>.<ctx> or a role mailbox
// notifications.envoy.mailbox.role.<project>.<role>, at most SubjectMaxBytes bytes.
func mailboxKindOf(subject string) string {
	if len(subject) > SubjectMaxBytes {
		return ""
	}
	var kind, rest string
	switch {
	case strings.HasPrefix(subject, sessionMailboxPrefix):
		kind, rest = MailboxKindSession, subject[len(sessionMailboxPrefix):]
	case strings.HasPrefix(subject, roleMailboxPrefix):
		kind, rest = MailboxKindRole, subject[len(roleMailboxPrefix):]
	default:
		return ""
	}
	first, second, ok := strings.Cut(rest, ".")
	if !ok || !validSubjectToken(first) || !validSubjectToken(second) {
		return ""
	}
	return kind
}

// FanoutCopy is a fan-out session copy: the source as fan-out read it, and where the copy goes.
type FanoutCopy struct {
	// SourceSubject is the source's subject, its original destination: Envoy-Origin-Subject and
	// the digest's destination subject.
	SourceSubject  string
	SourceStreamID string
	SourceSeq      uint64
	// SourceHeaders is the source's own header block, of which the copy carries nothing.
	SourceHeaders map[string][]string
	// Sender and PublicationID are the source's stated sender and publication id.
	Sender        string
	PublicationID string
	// OriginProject is the project fan-out resolved for the source, "" for none.
	OriginProject   string
	MailboxSubject  string
	MailboxStreamID string
	// FencePartition is the partition whose mailbox fence the publish checks, at FenceSeq.
	FencePartition uint64
	FenceSeq       uint64
	// Nonce is the retry nonce fan-out recorded before a publish under its copy id and a nonce:
	// 32 lowercase hex characters, or "" for none.
	Nonce string
}

// RoleCopy is a role copy the role service stores on a role mailbox.
type RoleCopy struct {
	// OriginSubject is the send's original destination subject.
	OriginSubject   string
	Sender          string
	PublicationID   string
	OriginProject   string
	MailboxSubject  string
	MailboxStreamID string
	// Predecessor is the role mailbox subject's last sequence, which the publish expects and the
	// copy stores as its predecessor; 0 when the subject holds none.
	Predecessor uint64
}

func checkCopyCommon(originSubject, originProject, mailboxStreamID string) error {
	switch {
	case !validOriginSubject(originSubject):
		return errors.New("native: the origin subject is no subject")
	case !validOriginProject(originProject):
		return errors.New("native: the origin project is neither empty nor a project key")
	case !ValidStreamID(mailboxStreamID):
		return errors.New("native: the mailbox stream id is no stream id")
	}
	return nil
}

// BuildFanoutCopyHeader is the header block fan-out writes on a session copy, in this order:
// Nats-TTL FanoutCopyTTL, Nats-Msg-Id FanoutMsgIDPrefix and the copy id (with ":" and the nonce
// on a retry under a nonce), the mailbox fence's Nats-Expected-Last-Subject-Sequence and
// Nats-Expected-Last-Subject-Sequence-Subject, Envoy-Publication-Digest, Envoy-Origin-Subject,
// Envoy-Origin-Project, Envoy-Mailbox-Stream-Id, Envoy-Source-Stream-Id and Envoy-Source-Seq. It
// computes the digest from the stated sender, the publication id and the source subject, and
// takes nothing from the source's headers, a source-supplied Envoy-Publication-Digest included,
// so the block keeps FanoutCopyHeaderMaxBytes whatever the source held.
func BuildFanoutCopyHeader(in FanoutCopy) (Headers, error) {
	if err := checkCopyCommon(in.SourceSubject, in.OriginProject, in.MailboxStreamID); err != nil {
		return nil, err
	}
	switch {
	case mailboxKindOf(in.MailboxSubject) != MailboxKindSession:
		return nil, errors.New("native: a fan-out copy goes to a session mailbox")
	case !ValidStreamID(in.SourceStreamID):
		return nil, errors.New("native: the source stream id is no stream id")
	case in.SourceSeq < 1:
		return nil, errors.New("native: a source is stored at a sequence above 0")
	case in.Nonce != "" && !isRequestID(in.Nonce):
		return nil, errors.New("native: a retry nonce is 32 lowercase hex characters")
	}
	digest, err := ComputePublicationDigest(in.Sender, in.PublicationID, in.SourceSubject)
	if err != nil {
		return nil, err
	}
	id, err := CopyID(digest, in.MailboxSubject)
	if err != nil {
		return nil, err
	}
	msgID := FanoutMsgIDPrefix + id
	if in.Nonce != "" {
		msgID += ":" + in.Nonce
	}
	return Headers{
		{HeaderNatsTTL, FanoutCopyTTL},
		{HeaderNatsMsgID, msgID},
		{HeaderNatsExpectedLastSubjectSequence, FormatSequence(in.FenceSeq)},
		{HeaderNatsExpectedLastSubjectSequenceSubject, mailboxFencePrefix + FormatSequence(in.FencePartition)},
		{HeaderPublicationDigest, digest.String()},
		{HeaderOriginSubject, in.SourceSubject},
		{HeaderOriginProject, in.OriginProject},
		{HeaderMailboxStreamID, in.MailboxStreamID},
		{HeaderSourceStreamID, in.SourceStreamID},
		{HeaderSourceSeq, FormatSequence(in.SourceSeq)},
	}, nil
}

// BuildRoleCopyHeader is the header block the role service writes on a role copy, in this order:
// Nats-TTL RoleCopyTTL, Nats-Msg-Id RoleCopyMsgIDPrefix and the publication digest,
// Nats-Expected-Last-Subject-Sequence (the predecessor), Envoy-Publication-Digest,
// Envoy-Origin-Subject, Envoy-Origin-Project, Envoy-Mailbox-Stream-Id and Envoy-Role-Predecessor.
// The expectation makes the store land only directly after its predecessor, so concurrent stores
// by two replicas keep stored order.
func BuildRoleCopyHeader(in RoleCopy) (Headers, error) {
	if err := checkCopyCommon(in.OriginSubject, in.OriginProject, in.MailboxStreamID); err != nil {
		return nil, err
	}
	if mailboxKindOf(in.MailboxSubject) != MailboxKindRole {
		return nil, errors.New("native: a role copy goes to a role mailbox")
	}
	digest, err := ComputePublicationDigest(in.Sender, in.PublicationID, in.OriginSubject)
	if err != nil {
		return nil, err
	}
	predecessor := FormatSequence(in.Predecessor)
	return Headers{
		{HeaderNatsTTL, RoleCopyTTL},
		{HeaderNatsMsgID, RoleCopyMsgIDPrefix + digest.String()},
		{HeaderNatsExpectedLastSubjectSequence, predecessor},
		{HeaderPublicationDigest, digest.String()},
		{HeaderOriginSubject, in.OriginSubject},
		{HeaderOriginProject, in.OriginProject},
		{HeaderMailboxStreamID, in.MailboxStreamID},
		{HeaderRolePredecessor, predecessor},
	}, nil
}

// isRequestID reports whether value is 128 random bits as 32 lowercase hexadecimal characters:
// a catch-up request id or a retry nonce.
func isRequestID(value string) bool {
	return isLowerHex(value, 32)
}
