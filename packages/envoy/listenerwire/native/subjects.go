package native

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The subject builders of the native families, the twins of packages/contracts'
// src/envoy-native-subjects.ts, which fixtures/envoy-native/subjects.json holds both to. A
// project-less direct message's subject is contracts.AgentSubject(contracts.NoProject, sid); this
// package has no builder for it.

// legionTokenAlphabet is every character a Legion project token holds.
const legionTokenAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// ValidSubjectToken reports whether token is one NATS subject token that names nothing but itself:
// non-empty UTF-8 holding no '.', '*', '>', white space or control character. It is
// natsgrant.SessionToken's rule plus valid UTF-8, restated because this package imports no other
// Envoy package.
func ValidSubjectToken(token string) bool {
	return token != "" && utf8.ValidString(token) && !strings.ContainsFunc(token, func(r rune) bool {
		return r == '.' || r == '*' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

// ValidNativeSessionID reports whether sid is a session id of the native path: at most
// NativeSessionIDMaxBytes bytes of sessionIDPattern, the bound read first. The presence, position
// and transfer keys hold the session id, and nats.go refuses a KV key byte outside
// [-/_=.a-zA-Z0-9]; the id is one token of those keys and of every subject here, so it holds no
// '.'.
func ValidNativeSessionID(sid string) bool {
	return len(sid) <= NativeSessionIDMaxBytes && sessionIDPattern.MatchString(sid)
}

// ValidLegacySessionID reports whether sid is a session id of the legacy path, which <sid>.legacy
// names: at most LegacySessionIDMaxBytes bytes of sessionIDPattern, the bound read first.
func ValidLegacySessionID(sid string) bool {
	return len(sid) <= LegacySessionIDMaxBytes && sessionIDPattern.MatchString(sid)
}

// checkNativeSessionID refuses sid unless it is a session id of the native path.
func checkNativeSessionID(sid string) error {
	if !ValidNativeSessionID(sid) {
		return fmt.Errorf("native: %q is not a session id of the native path", sid)
	}
	return nil
}

// ValidContextID reports whether ctx is a context id: lowercase hexadecimal SHA-256 (ContextID).
func ValidContextID(ctx string) bool {
	return isDigestHex(ctx)
}

// validLegionToken reports whether token is a Legion project token: lowercase letters and digits.
func validLegionToken(token string) bool {
	return token != "" && strings.Trim(token, legionTokenAlphabet) == ""
}

// legionTokenProject is the project a Legion project token names, as the notifications.legion.>
// row of contracts.SubjectProject reads it: the token's upper case, when the token is lowercase
// letters and digits and that upper case is a project key.
func legionTokenProject(token string) (string, bool) {
	if !validLegionToken(token) {
		return "", false
	}
	project := strings.ToUpper(token)
	return project, projectKeyPattern.MatchString(project)
}

// underContext is prefix followed by sid and ctx, the two tokens a context's subjects end in.
func underContext(prefix, sid, ctx string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	if !ValidContextID(ctx) {
		return "", fmt.Errorf("native: %q is not a context id", ctx)
	}
	return prefix + sid + "." + ctx, nil
}

// bounded refuses a subject past the bus's longest.
func bounded(subject string) (string, error) {
	if len(subject) > SubjectMaxBytes {
		return "", fmt.Errorf("native: a subject of %d bytes, past %d", len(subject), SubjectMaxBytes)
	}
	return subject, nil
}

// SessionMailboxSubject is a session context's mailbox in ENVOY_MAILBOXES.
func SessionMailboxSubject(sid, ctx string) (string, error) {
	return underContext(SessionMailboxPrefix, sid, ctx)
}

// underRole is prefix followed by project and role, the two tokens a role's subjects end in, neither
// changed: project a project key, or the project-less token for a role of no project, and role one
// subject token. A subject past SubjectMaxBytes is refused.
func underRole(prefix, project, role string) (string, error) {
	if project != noProject && !projectKeyPattern.MatchString(project) {
		return "", fmt.Errorf("native: %q is not a project key", project)
	}
	if !ValidSubjectToken(role) {
		return "", fmt.Errorf("native: role %q is not one subject token", role)
	}
	return bounded(prefix + project + "." + role)
}

// RoleMailboxSubject is a role's mailbox in ENVOY_MAILBOXES, under its project as a token of its
// own.
func RoleMailboxSubject(project, role string) (string, error) {
	return underRole(RoleMailboxPrefix, project, role)
}

// SessionLiveSubject is the live subject a session context's copies are republished to.
func SessionLiveSubject(sid, ctx string) (string, error) {
	return underContext(SessionLivePrefix, sid, ctx)
}

// repositoryToken is one part of a repository as an authority record's key holds it: the GitHub
// producers' own encoding (each of subjectSegmentReplaced written as '_', as
// contracts.SanitizeSubjectSegment writes it) with its ASCII letters lowered. A GitHub owner and
// name are ASCII, and both languages lower those alike.
func repositoryToken(part string) (string, error) {
	if !utf8.ValidString(part) {
		return "", fmt.Errorf("native: repository part %q is not UTF-8", part)
	}
	token := strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune(subjectSegmentReplaced, r):
			return '_'
		case 'A' <= r && r <= 'Z':
			return r + ('a' - 'A')
		}
		return r
	}, part)
	if !ValidSubjectToken(token) {
		return "", fmt.Errorf("native: repository part %q is not one subject token", part)
	}
	return token, nil
}

// RepositoryAuthoritySubject is a repository's authority record, keyed by the GitHub producers'
// lower-case encoding of the repository (repositoryToken), so acme/a.b and acme/A_B share one key.
func RepositoryAuthoritySubject(owner, repo string) (string, error) {
	ownerToken, err := repositoryToken(owner)
	if err != nil {
		return "", err
	}
	repoToken, err := repositoryToken(repo)
	if err != nil {
		return "", err
	}
	return bounded(AuthorityRecordPrefix + ownerToken + "." + repoToken)
}

// ContextSubject is a session context's head subject, notifications.envoy.context.<sid>.<ctx>,
// where the source of envoy_context_records stores each value of the context's head key: exactly as
// long as the head key's subject (ContextHeadKeySubject), since both prefixes are 28 bytes.
func ContextSubject(sid, ctx string) (string, error) {
	return underContext(ContextPrefix, sid, ctx)
}

// RetirementRequestSubject is a fan-out partition owner's request to retire a context of
// partition, notifications.envoy.retire.<partition>.
func RetirementRequestSubject(partition uint64) string {
	return RetirePrefix + strconv.FormatUint(partition, 10)
}

// SessionServiceSubject is a session context's catch-up request,
// envoy.catchup.v1.<verb>.session.<sid>.<ctx>.
func SessionServiceSubject(verb, sid, ctx string) (string, error) {
	if !catchupVerbPattern.MatchString(verb) {
		return "", fmt.Errorf("native: %q is not a catch-up verb", verb)
	}
	subject, err := underContext(CatchupPrefix+verb+".session.", sid, ctx)
	if err != nil {
		return "", err
	}
	return bounded(subject)
}

// RoleCatchupSubject is a session context's ordered role catch-up request,
// envoy.roles.v1.catchup.session.<sid>.<ctx>: the role service's request subject under the verb
// catchup for a session caller, of the context that sends it, which may be any context of the
// session whose scope sees the role's project.
func RoleCatchupSubject(sid, ctx string) (string, error) {
	return underContext(RoleServicePrefix+"catchup.session.", sid, ctx)
}

// roleChainPrefix opens every chain request subject: the role service's prefix and the chain verb.
const roleChainPrefix = RoleServicePrefix + RoleChainVerb + "."

// validRoleChainIdentity reports whether identity is a chain caller's identity: one subject token
// of at most RoleChainIdentityMaxBytes bytes, the bound read first. The builders and the parser
// both ask it, so the parser refuses whatever the builders refuse.
func validRoleChainIdentity(identity string) bool {
	return len(identity) <= RoleChainIdentityMaxBytes && ValidSubjectToken(identity)
}

// underRoleChain is prefix followed by caller and identity, the two tokens a chain request subject
// and its reply prefix end in: caller one of roleChainCallers, and identity a chain caller's
// identity.
func underRoleChain(prefix, caller, identity string) (string, error) {
	if !slices.Contains(roleChainCallers, caller) {
		return "", fmt.Errorf("native: %q is not a chain caller", caller)
	}
	if !validRoleChainIdentity(identity) {
		return "", fmt.Errorf("native: identity %q is not one subject token of at most %d bytes", identity, RoleChainIdentityMaxBytes)
	}
	return prefix + caller + "." + identity, nil
}

// RoleChainSubject is a chain caller's request to the role service,
// envoy.roles.v1.successors.<caller>.<identity>: caller RoleChainCallerCatchup or
// RoleChainCallerFanout, and identity one subject token of at most RoleChainIdentityMaxBytes bytes.
func RoleChainSubject(caller, identity string) (string, error) {
	return underRoleChain(roleChainPrefix, caller, identity)
}

// RoleChainReplyPrefix is the reply prefix of a chain caller's requests,
// _INBOX_envoy.<caller>.<identity>, for the caller and identity RoleChainSubject takes.
func RoleChainReplyPrefix(caller, identity string) (string, error) {
	return underRoleChain(callerInboxPrefix, caller, identity)
}

// ParseRoleChainSubject is the caller and identity a chain request subject names
// (RoleChainSubject); ok is false for any other subject, a reply prefix among them.
func ParseRoleChainSubject(subject string) (caller, identity string, ok bool) {
	rest, ok := strings.CutPrefix(subject, roleChainPrefix)
	if !ok {
		return "", "", false
	}
	caller, identity, _ = strings.Cut(rest, ".")
	if !slices.Contains(roleChainCallers, caller) || !validRoleChainIdentity(identity) {
		return "", "", false
	}
	return caller, identity, true
}

// SessionReplyPrefix is the reply prefix of a session context's requests.
func SessionReplyPrefix(sid, ctx string) (string, error) {
	return underContext(SessionInboxPrefix, sid, ctx)
}

// CopyFenceSubject is the copy fence of fan-out partition on the source stream.
func CopyFenceSubject(partition uint64) string {
	return CopyFencePrefix + strconv.FormatUint(partition, 10)
}

// MailboxFenceSubject is the mailbox stream's fence of fan-out partition.
func MailboxFenceSubject(partition uint64) string {
	return MailboxFencePrefix + strconv.FormatUint(partition, 10)
}

// DeadLetterSubject is a session context's dead letters.
func DeadLetterSubject(sid, ctx string) (string, error) {
	return underContext(DeadLetterPrefix, sid, ctx)
}

// RoleDeadLetterSubject is a role's dead letters, notifications.envoy.deadletter.r.<project>.<role>,
// under RoleMailboxSubject's grammar. Its three tokens after DeadLetterPrefix, where
// DeadLetterSubject makes two, keep notifications.envoy.deadletter.r.*.* and
// notifications.envoy.deadletter.*.* from matching one subject, a session id r's included. Its
// prefix is as long as RoleMailboxPrefix, so a role whose mailbox subject fits has a dead-letter
// subject that fits.
func RoleDeadLetterSubject(project, role string) (string, error) {
	return underRole(RoleDeadLetterPrefix, project, role)
}

// keySubject is the subject of key in bucket, $KV.<bucket>.<key>, the one subject a write of the
// key publishes to, or err when the key's builder refused it.
func keySubject(bucket, key string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return "$KV." + bucket + "." + key, nil
}

// TransferKeySubject is the subject of a session's transfer key, sid in the envoy_transfers bucket.
func TransferKeySubject(sid string) (string, error) {
	key, err := TransferKey(sid)
	return keySubject(TransfersBucket, key, err)
}

// PresenceKeySubject is the subject of a client instance's presence key in the envoy_presence
// bucket (PresenceKey): the missing-instance key's for an empty clientInstanceID.
func PresenceKeySubject(sid, clientInstanceID string) (string, error) {
	key, err := PresenceKey(sid, clientInstanceID)
	return keySubject(PresenceBucket, key, err)
}

// LegacyPositionKeySubject is the subject of a session's legacy position key, <sid>.legacy in the
// envoy_session_positions bucket (LegacyPositionKey).
func LegacyPositionKeySubject(sid string) (string, error) {
	key, err := LegacyPositionKey(sid)
	return keySubject(PositionsBucket, key, err)
}

// NativePositionKeySubject is the subject of a native context's position key, n.<pkey> in the
// envoy_session_positions bucket (NativePositionKey): 94 bytes, whatever the session id's length.
func NativePositionKeySubject(sid, ctx string) (string, error) {
	key, err := NativePositionKey(sid, ctx)
	return keySubject(PositionsBucket, key, err)
}

// NativePositionDirectGetSubject is the direct get a session reads its own native position by,
// $JS.API.DIRECT.GET.KV_envoy_session_positions.$KV.envoy_session_positions.n.<pkey>: 140 bytes,
// whatever the session id's length.
func NativePositionDirectGetSubject(sid, ctx string) (string, error) {
	subject, err := NativePositionKeySubject(sid, ctx)
	if err != nil {
		return "", err
	}
	return jetStreamDirectGetPrefix + kvStreamPrefix + PositionsBucket + "." + subject, nil
}

// PredecessorProgressKeySubject is the subject of a predecessor-progress key, p.<pred> in the
// envoy_session_positions bucket (PredecessorProgressKey): 94 bytes, whatever the two session ids'
// lengths.
func PredecessorProgressKeySubject(sid, ctx, predecessor string) (string, error) {
	key, err := PredecessorProgressKey(sid, ctx, predecessor)
	return keySubject(PositionsBucket, key, err)
}

// legionToken refuses token unless it is a Legion project token.
func legionToken(token string) (string, error) {
	if !validLegionToken(token) {
		return "", fmt.Errorf("native: %q is not a Legion project token", token)
	}
	return token, nil
}

// DaemonReadSubject is a Legion daemon's trusted read, under its project token.
func DaemonReadSubject(token string) (string, error) {
	token, err := legionToken(token)
	if err != nil {
		return "", err
	}
	return CatchupPrefix + "read.daemon." + token, nil
}

// DaemonReplyPrefix is the reply prefix of a Legion daemon's requests, under its project token.
func DaemonReplyPrefix(token string) (string, error) {
	token, err := legionToken(token)
	if err != nil {
		return "", err
	}
	return DaemonInboxPrefix + token, nil
}

// Families is every native family of the source and mailbox streams, each as the pattern naming
// all of it: a prefix and '>', or one literal subject. contracts.SubjectProject has a row for each,
// answering no project (the bus census holds it to this list). Each call returns a fresh slice.
func Families() []string {
	return []string{
		SessionMailboxPrefix + ">",
		RoleMailboxPrefix + ">",
		MailboxFencePrefix + ">",
		ContextPrefix + ">",
		AuthorityRecordPrefix + ">",
		AuthorityPassSubject,
		AuthorityIndexSubject,
		CopyFencePrefix + ">",
		DeadLetterPrefix + ">",
		AgentInputCutSubject,
		CatchupVisibilitySubject,
		RetirePrefix + ">",
	}
}
