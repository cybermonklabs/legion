package native

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const legionTokenAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

func ValidSubjectToken(token string) bool {
	return token != "" && utf8.ValidString(token) && !strings.ContainsFunc(token, func(r rune) bool {
		return r == '.' || r == '*' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func ValidNativeSessionID(sid string) bool {
	return len(sid) <= NativeSessionIDMaxBytes && sessionIDPattern.MatchString(sid)
}

func ValidLegacySessionID(sid string) bool {
	return len(sid) <= LegacySessionIDMaxBytes && sessionIDPattern.MatchString(sid)
}

func checkNativeSessionID(sid string) error {
	if !ValidNativeSessionID(sid) {
		return fmt.Errorf("native: %q is not a session id of the native path", sid)
	}
	return nil
}

func ValidContextID(ctx string) bool {
	return isDigestHex(ctx)
}

func validLegionToken(token string) bool {
	return token != "" && strings.Trim(token, legionTokenAlphabet) == ""
}

func legionTokenProject(token string) (string, bool) {
	if !validLegionToken(token) {
		return "", false
	}
	project := strings.ToUpper(token)
	return project, projectKeyPattern.MatchString(project)
}

func underContext(prefix, sid, ctx string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	if !ValidContextID(ctx) {
		return "", fmt.Errorf("native: %q is not a context id", ctx)
	}
	return prefix + sid + "." + ctx, nil
}

func bounded(subject string) (string, error) {
	if len(subject) > SubjectMaxBytes {
		return "", fmt.Errorf("native: a subject of %d bytes, past %d", len(subject), SubjectMaxBytes)
	}
	return subject, nil
}

func SessionMailboxSubject(sid, ctx string) (string, error) {
	return underContext(SessionMailboxPrefix, sid, ctx)
}

func underRole(prefix, project, role string) (string, error) {
	if project != noProject && !projectKeyPattern.MatchString(project) {
		return "", fmt.Errorf("native: %q is not a project key", project)
	}
	if !ValidSubjectToken(role) {
		return "", fmt.Errorf("native: role %q is not one subject token", role)
	}
	return bounded(prefix + project + "." + role)
}

func RoleMailboxSubject(project, role string) (string, error) {
	return underRole(RoleMailboxPrefix, project, role)
}

func SessionLiveSubject(sid, ctx string) (string, error) {
	return underContext(SessionLivePrefix, sid, ctx)
}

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

func ContextSubject(sid, ctx string) (string, error) {
	return underContext(ContextPrefix, sid, ctx)
}

func RetirementRequestSubject(partition uint64) string {
	return RetirePrefix + strconv.FormatUint(partition, 10)
}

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

func SessionReplyPrefix(sid, ctx string) (string, error) {
	return underContext(SessionInboxPrefix, sid, ctx)
}

func CopyFenceSubject(partition uint64) string {
	return CopyFencePrefix + strconv.FormatUint(partition, 10)
}

func MailboxFenceSubject(partition uint64) string {
	return MailboxFencePrefix + strconv.FormatUint(partition, 10)
}

func DeadLetterSubject(sid, ctx string) (string, error) {
	return underContext(DeadLetterPrefix, sid, ctx)
}

func RoleDeadLetterSubject(project, role string) (string, error) {
	return underRole(RoleDeadLetterPrefix, project, role)
}

func keySubject(bucket, key string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return "$KV." + bucket + "." + key, nil
}

func TransferKeySubject(sid string) (string, error) {
	key, err := TransferKey(sid)
	return keySubject(TransfersBucket, key, err)
}

func PresenceKeySubject(sid, clientInstanceID string) (string, error) {
	key, err := PresenceKey(sid, clientInstanceID)
	return keySubject(PresenceBucket, key, err)
}

func LegacyPositionKeySubject(sid string) (string, error) {
	key, err := LegacyPositionKey(sid)
	return keySubject(PositionsBucket, key, err)
}

func NativePositionKeySubject(sid, ctx string) (string, error) {
	key, err := NativePositionKey(sid, ctx)
	return keySubject(PositionsBucket, key, err)
}

func NativePositionDirectGetSubject(sid, ctx string) (string, error) {
	subject, err := NativePositionKeySubject(sid, ctx)
	if err != nil {
		return "", err
	}
	return jetStreamDirectGetPrefix + kvStreamPrefix + PositionsBucket + "." + subject, nil
}

func PredecessorProgressKeySubject(sid, ctx, predecessor string) (string, error) {
	key, err := PredecessorProgressKey(sid, ctx, predecessor)
	return keySubject(PositionsBucket, key, err)
}

func legionToken(token string) (string, error) {
	if !validLegionToken(token) {
		return "", fmt.Errorf("native: %q is not a Legion project token", token)
	}
	return token, nil
}

func DaemonReadSubject(token string) (string, error) {
	token, err := legionToken(token)
	if err != nil {
		return "", err
	}
	return CatchupPrefix + "read.daemon." + token, nil
}

func DaemonReplyPrefix(token string) (string, error) {
	token, err := legionToken(token)
	if err != nil {
		return "", err
	}
	return DaemonInboxPrefix + token, nil
}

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
