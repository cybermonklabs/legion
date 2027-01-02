package legionagents

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

type Entry = listenerwire.LegionAgentEntry

type Agent = listenerwire.LegionAgent

var Harnesses = []string{"omp", "claude", "codex"}

const MaxBatch = 256

const (
	maxSessionIDBytes = 128
	maxProjectBytes   = 64
	maxIssueBytes     = 32
	maxRoleBytes      = legionclaim.MaxRoleBytes
	maxTitleBytes     = 1024
)

var (
	sessionIDPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	projectTokenPattern = regexp.MustCompile(`^[a-z0-9]+$`)
	issueKeyPattern     = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
)

var ErrInvalid = errors.New("invalid legion agent")

var ErrNotFound = errors.New("unknown legion agent")

var ErrMalformedRecord = errors.New("malformed legion agent registry record")

// MalformedEntriesError is what a list answers beside the entries it decoded, one MalformedEntry for
// each that it did not. It reads as the first of them.
type MalformedEntriesError []MalformedEntry

// MalformedEntry is the ErrMalformedRecord of a listed entry, with the session its key names.
type MalformedEntry struct {
	SessionID string
	Err       error
}

func (e MalformedEntriesError) Error() string { return e[0].Err.Error() }

func (e MalformedEntriesError) Unwrap() error { return e[0].Err }

var ErrTooMany = fmt.Errorf("a batch takes at most %d legion agents", MaxBatch)

type ConflictError struct {
	SessionID, Issue, Role string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("legion agent %s is recorded for %s %s", e.SessionID, e.Issue, e.Role)
}

type BatchError struct {
	Index int
	Err   error
}

func (e *BatchError) Error() string { return fmt.Sprintf("entries[%d]: %v", e.Index, e.Err) }

func (e *BatchError) Unwrap() error { return e.Err }

type PartialWriteError struct {
	Written, Total int
	Err            error
}

func (e *PartialWriteError) Error() string {
	return fmt.Sprintf("wrote %d of %d legion agents, then %v", e.Written, e.Total, e.Err)
}

func (e *PartialWriteError) Unwrap() error { return e.Err }

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func ValidateSessionID(id string) error {
	if len(id) > maxSessionIDBytes {
		return invalid("session_id is %d bytes, past %d", len(id), maxSessionIDBytes)
	}
	if !sessionIDPattern.MatchString(id) {
		return invalid("session_id %q must be letters, digits, '-' and '_'", id)
	}
	return nil
}

func ValidateIssue(issue string) error {
	if len(issue) > maxIssueBytes {
		return invalid("issue is %d bytes, past %d", len(issue), maxIssueBytes)
	}
	if !issueKeyPattern.MatchString(issue) {
		return invalid("issue %q is not a Dispatch issue key (PROJECT-123)", issue)
	}
	return nil
}

func ValidateRoleToken(token string) error {
	if limit := len("legion-") + maxProjectBytes + 1 + maxIssueBytes + 1 + maxRoleBytes; len(token) > limit {
		return invalid("role_token is %d bytes, past %d", len(token), limit)
	}
	if project, ok := legionclaim.CutControllerToken(token); ok {
		return ValidateProject(project)
	}
	if _, _, _, ok := legionclaim.CutClaimToken(token); !ok {
		return invalid("role_token %q is not legion-<legion_project>-<issue>-<role> or legion-<legion_project>-controller", token)
	}
	return nil
}

const controllerRole = "controller"

func RoleTokenParts(token string) (project, issue string) {
	if ValidateRoleToken(token) != nil {
		return "", ""
	}
	if project, ok := legionclaim.CutControllerToken(token); ok {
		return project, ""
	}
	project, issue, _, _ = legionclaim.CutClaimToken(token)
	return project, issue
}

func Validate(entry Entry) error {
	if err := ValidateSessionID(entry.SessionID); err != nil {
		return err
	}
	if err := ValidateProject(entry.LegionProject); err != nil {
		return err
	}
	if entry.Role == controllerRole {
		if entry.Issue != "" {
			return invalid("issue %q is named by a controller's entry, which is of no issue", entry.Issue)
		}
		if project, ok := legionclaim.CutControllerToken(entry.RoleToken); !ok || project != entry.LegionProject {
			return invalid("role_token %q is not legion-<legion_project>-controller of legion_project %q", entry.RoleToken, entry.LegionProject)
		}
		return validateDescription(entry)
	}
	if err := ValidateIssue(entry.Issue); err != nil {
		return err
	}
	if !legionclaim.IsRole(entry.Role) {
		return invalid("role %q is not one of %s, a role of the grammar %s, or controller", entry.Role, strings.Join(legionclaim.Roles, ", "), legionclaim.RolePattern)
	}
	if want := legionclaim.RoleToken(entry.LegionProject, entry.Issue, entry.Role); entry.RoleToken != want && !numberedAgentToken(entry) {
		return invalid("role_token %q is not legion-<legion_project>-<issue>-<role> or a numbered agent of the role, %q", entry.RoleToken, want)
	}
	return validateDescription(entry)
}

// numberedAgentToken mirrors the daemon's claim.NumberedAgentName: <role>-<n>, n from 2, with the
// role cut so the name keeps to 32 bytes.
func numberedAgentToken(entry Entry) bool {
	project, issue, agent, ok := legionclaim.CutClaimToken(entry.RoleToken)
	if !ok || project != entry.LegionProject || issue != entry.Issue {
		return false
	}
	cut := strings.LastIndexByte(agent, '-')
	if cut < 1 {
		return false
	}
	n, err := strconv.Atoi(agent[cut+1:])
	if err != nil || n < 2 || agent[cut+1:] != strconv.Itoa(n) {
		return false
	}
	if agent[:cut] == entry.Role {
		return true
	}
	return len(agent) == maxAgentName && strings.HasPrefix(entry.Role, agent[:cut]) && len(entry.Role)+len(agent)-cut > maxAgentName
}

const maxAgentName = 32

func validateDescription(entry Entry) error {
	if len(entry.Title) > maxTitleBytes {
		return invalid("title is %d bytes, past %d", len(entry.Title), maxTitleBytes)
	}
	if !slices.Contains(Harnesses, entry.Harness) {
		return invalid("harness %q is not one of %s", entry.Harness, strings.Join(Harnesses, ", "))
	}
	if !isUTCTimestamp(entry.StartedAt) {
		return invalid("started_at %q is not an RFC 3339 UTC time (2026-10-26T03:15:00Z)", entry.StartedAt)
	}
	return validateCapabilities(entry.Capabilities)
}

// MaxCapabilities and MaxCapabilityBytes bound an entry's Capabilities, the open list the Legion
// daemon's registry mirror writes and Dispatch reads in the stopped answer view (INFRA-204).
const (
	MaxCapabilities    = 16
	MaxCapabilityBytes = 64
)

// validateCapabilities takes at most MaxCapabilities capabilities, each 1 to MaxCapabilityBytes bytes
// of UTF-8 with no whitespace or control character, and none named twice. An entry with none is valid.
func validateCapabilities(capabilities []string) error {
	if len(capabilities) > MaxCapabilities {
		return invalid("capabilities name %d entries, past %d", len(capabilities), MaxCapabilities)
	}
	for i, capability := range capabilities {
		if capability == "" || len(capability) > MaxCapabilityBytes {
			return invalid("capabilities[%d] is %d bytes, not 1 to %d", i, len(capability), MaxCapabilityBytes)
		}
		if !utf8.ValidString(capability) || strings.ContainsFunc(capability, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return invalid("capabilities[%d] %q holds whitespace, a control character or bytes that are not UTF-8", i, capability)
		}
		if slices.Contains(capabilities[:i], capability) {
			return invalid("capabilities[%d] %q names a capability twice", i, capability)
		}
	}
	return nil
}

func isUTCTimestamp(value string) bool {
	_, err := time.Parse(time.RFC3339, value)
	return err == nil && strings.HasSuffix(value, "Z")
}

func sameSession(stored, next Entry) bool {
	return stored.LegionProject == next.LegionProject && stored.Issue == next.Issue &&
		stored.Role == next.Role && stored.RoleToken == next.RoleToken
}

func startedAt(e Entry) time.Time {
	at, _ := time.Parse(time.RFC3339, e.StartedAt)
	return at
}

func oldestFirst(a, b Entry) int {
	return cmp.Or(startedAt(a).Compare(startedAt(b)), cmp.Compare(a.RecordedAt, b.RecordedAt), cmp.Compare(a.SessionID, b.SessionID))
}

func succession(entries []Entry) []Agent {
	slices.SortFunc(entries, oldestFirst)
	agents := make([]Agent, len(entries))
	for i, entry := range entries {
		agents[i] = Agent{LegionAgentEntry: entry}
		if i+1 < len(entries) {
			next := entries[i+1]
			agents[i].ReplacedBy, agents[i].ReplacedAt = &next.SessionID, &next.StartedAt
		}
	}
	slices.Reverse(agents)
	return agents
}

func issueOrder(entries []Entry) []Agent {
	byToken := map[string][]Entry{}
	for _, entry := range entries {
		byToken[entry.RoleToken] = append(byToken[entry.RoleToken], entry)
	}
	agents := make([]Agent, 0, len(entries))
	for _, sessions := range byToken {
		agents = append(agents, succession(sessions)...)
	}
	slices.SortStableFunc(agents, func(a, b Agent) int {
		return cmp.Or(
			legionclaim.CompareRoles(a.Role, b.Role),
			cmp.Compare(a.RoleToken, b.RoleToken),
			-oldestFirst(a.LegionAgentEntry, b.LegionAgentEntry),
		)
	})
	return agents
}
