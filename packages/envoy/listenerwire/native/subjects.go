package native

import (
	"fmt"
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
		BrokerWakePrefix + ">",
	}
}

// BrokerWakeSubject is the secrets broker's wake of session sid, notifications.envoy.brokerwake.<sid>,
// which only the broker-wake kind publishes.
func BrokerWakeSubject(sid string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return BrokerWakePrefix + sid, nil
}

// ParseBrokerWakeSubject is the session BrokerWakeSubject named in subject, and false for any other
// subject.
func ParseBrokerWakeSubject(subject string) (sid string, ok bool) {
	sid, ok = strings.CutPrefix(subject, BrokerWakePrefix)
	if !ok || !ValidNativeSessionID(sid) {
		return "", false
	}
	return sid, true
}

// NoticeSubject is the listener's notice to session sid under project, a project key or the
// project-less token: notifications.envoy.notice.<project>.<sid>.
func NoticeSubject(project, sid string) (string, error) {
	if project != noProject && !projectKeyPattern.MatchString(project) {
		return "", fmt.Errorf("native: %q is not a project key", project)
	}
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return NoticePrefix + project + "." + sid, nil
}

// ParseNoticeSubject is the project token, a key or the project-less token, and the session
// NoticeSubject named in subject, and false for any other subject.
func ParseNoticeSubject(subject string) (project, sid string, ok bool) {
	rest, ok := strings.CutPrefix(subject, NoticePrefix)
	if !ok {
		return "", "", false
	}
	project, sid, ok = strings.Cut(rest, ".")
	if !ok || (project != noProject && !projectKeyPattern.MatchString(project)) || !ValidNativeSessionID(sid) {
		return "", "", false
	}
	return project, sid, true
}

// DispatchAgentSubject is Dispatch's copy for session sid under project, a project key or the
// project-less token: notifications.dispatch.agent.<project>.<sid>.
func DispatchAgentSubject(project, sid string) (string, error) {
	if project != noProject && !projectKeyPattern.MatchString(project) {
		return "", fmt.Errorf("native: %q is not a project key", project)
	}
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return DispatchAgentPrefix + project + "." + sid, nil
}

// ParseDispatchAgentSubject is the project token, a key or the project-less token, and the
// session DispatchAgentSubject named in subject, and false for any other subject.
func ParseDispatchAgentSubject(subject string) (project, sid string, ok bool) {
	rest, ok := strings.CutPrefix(subject, DispatchAgentPrefix)
	if !ok {
		return "", "", false
	}
	project, sid, ok = strings.Cut(rest, ".")
	if !ok || (project != noProject && !projectKeyPattern.MatchString(project)) || !ValidNativeSessionID(sid) {
		return "", "", false
	}
	return project, sid, true
}

// validPullRequestNumber reports whether n is a pull request's number as a subject writes it: a
// whole number from 1, with no leading zero.
func validPullRequestNumber(n string) bool {
	return n != "" && n[0] != '0' && strings.Trim(n, "0123456789") == ""
}

// githubSegment is part, a GitHub owner or name, as the GitHub producers write it into a subject
// (each of subjectSegmentReplaced written as '_', as contracts.SanitizeSubjectSegment writes it),
// refused unless it is then one subject token.
func githubSegment(part string) (string, error) {
	token := strings.Map(func(r rune) rune {
		if strings.ContainsRune(subjectSegmentReplaced, r) {
			return '_'
		}
		return r
	}, part)
	if !ValidSubjectToken(token) {
		return "", fmt.Errorf("native: repository part %q is not one subject token", part)
	}
	return token, nil
}

// MergeStateSubject is the merge-state copy of pull request pullRequest of owner/repo that names
// session sid, notifications.github._._.merge_state.<sid>.<owner>.<repo>.<n>, the owner and name
// written as the GitHub producers write them.
func MergeStateSubject(owner, repo, pullRequest, sid string) (string, error) {
	ownerToken, err := githubSegment(owner)
	if err != nil {
		return "", err
	}
	repoToken, err := githubSegment(repo)
	if err != nil {
		return "", err
	}
	if !validPullRequestNumber(pullRequest) {
		return "", fmt.Errorf("native: %q is not a pull request number", pullRequest)
	}
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	return bounded(GithubMergeStatePrefix + sid + "." + ownerToken + "." + repoToken + "." + pullRequest)
}

// ParseMergeStateSubject is the owner and name tokens, the pull request's number and the session
// MergeStateSubject named in subject, and false for any other subject, every other GitHub subject
// among them.
func ParseMergeStateSubject(subject string) (owner, repo, pullRequest, sid string, ok bool) {
	rest, ok := strings.CutPrefix(subject, GithubMergeStatePrefix)
	if !ok {
		return "", "", "", "", false
	}
	tokens := strings.Split(rest, ".")
	if len(tokens) != 4 || !ValidNativeSessionID(tokens[0]) || !ValidSubjectToken(tokens[1]) || !ValidSubjectToken(tokens[2]) || !validPullRequestNumber(tokens[3]) {
		return "", "", "", "", false
	}
	return tokens[1], tokens[2], tokens[3], tokens[0], true
}
