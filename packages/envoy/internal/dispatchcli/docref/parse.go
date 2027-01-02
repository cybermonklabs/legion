// Package docref resolves a Dispatch document reference through a leaf's declared steps.
package docref

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchref"
)

// The reference kinds distinguish issue addresses, plan selectors and conversation files.
const (
	Issue     = "issue"
	Artifact  = "artifact"
	Spec      = "spec"
	Plan      = "plan"
	AgentFile = "agent-file"
)

// Ref is a parsed address. Version is nil when the address does not pin it.
type Ref struct {
	Kind     string
	ID       string
	Issue    string
	Project  string
	Session  string
	Slug     string
	External string
	Version  *int
}

var externalIssue = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)

// Parse reads the address locally so that a caller can reject bad syntax before any request. It
// reads a reference by the grammar the Dispatch server reads one by (dispatchref): an issue key,
// a project key and a session id as written, a slug as written, a store uuid in lower case, and
// `@vN` as a positive decimal with no leading zero. A `dispatch://` address or a dashboard URL
// that the server reads as a document is that document here. The command adds what the server's
// grammar has no form for: an artifact id (`<uuid>` or `artifact/<uuid>`), `KEY/plan`,
// `KEY/verification` for the issue's `verification-md`, `KEY/spec@vN`, a document's name in
// place of its slug (`KEY/artifact/Notes.txt`), and an `owner/repo#N` or GitHub URL of an
// issue that a Dispatch issue mirrors. A reference that names a project, a handoff, an ask, a
// comment, a message, a log, the children or the comments of an issue exits 2 and names the
// command that reads it.
func Parse(ref string) (Ref, error) {
	raw := ref
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		return parsePage(raw)
	}
	ref = strings.TrimPrefix(ref, "dispatch://")
	if externalIssue.MatchString(ref) {
		return Ref{Kind: Issue, External: ref}, nil
	}
	if ref == "" || strings.ContainsAny(ref, "?#") || strings.ContainsFunc(ref, unicode.IsControl) {
		return Ref{}, invalid(raw)
	}
	parts := strings.Split(ref, "/")
	last := len(parts) - 1
	name, pin, pinned := strings.Cut(parts[last], "@")
	var version *int
	if pinned {
		number, ok := parseVersion(pin)
		if !ok || name == "" {
			return Ref{}, invalid(raw)
		}
		version = &number
	}
	key := parts[0]
	issue := dispatchref.IsIssueKey(key)
	switch {
	case len(parts) == 1 && dispatchref.IsStoreUUID(name), len(parts) == 2 && key == "artifact" && dispatchref.IsStoreUUID(name):
		return Ref{Kind: Artifact, ID: name, Version: version}, nil
	case len(parts) == 1 && dispatchref.IsIssueKey(name):
		return Ref{Kind: Issue, Issue: name, Version: version}, nil
	case len(parts) == 1 && dispatchref.IsProjectKey(name) && version == nil:
		return Ref{}, clikit.Usage(fmt.Sprintf("%q names a project. Use dispatch project view %s.", raw, name))
	case len(parts) == 2 && issue && name == "plan":
		return Ref{Kind: Plan, Issue: key, Version: version}, nil
	case len(parts) == 2 && issue && name == "spec":
		return Ref{Kind: Spec, Issue: key, Version: version}, nil
	case len(parts) == 2 && issue && name == "verification":
		return Ref{Kind: Artifact, Issue: key, Slug: "verification-md", Version: version}, nil
	case len(parts) >= 3 && parts[last-1] == "artifact":
		if target, ok := parseDocument(ref, parts, name, version); ok {
			return target, nil
		}
	case len(parts) >= 3 && issue && parts[1] == "handoff":
		return Ref{}, clikit.Usage(fmt.Sprintf("%q names a handoff. Use dispatch read %s.", raw, raw))
	case len(parts) >= 2 && issue && strings.Contains("|ask|comment|message|log|children|comments|tab|block|", "|"+parts[1]+"|"):
		return Ref{}, clikit.Usage(fmt.Sprintf("%q names a %s. Use dispatch read %s.", raw, parts[1], raw))
	}
	return Ref{}, invalid(raw)
}

func parseDocument(ref string, parts []string, name string, version *int) (Ref, bool) {
	if shared, written, ok := dispatchref.ParseAddress(ref); ok {
		if shared.Kind != "artifact" {
			return Ref{}, false
		}
		return document(shared, written)
	}
	if dispatchref.IsArtifactSlug(name) {
		return Ref{}, false
	}
	decoded, err := url.PathUnescape(name)
	if err != nil || decoded == "" || dispatchref.IsArtifactSlug(decoded) || strings.ContainsAny(decoded, "/\\?#") || strings.ContainsFunc(decoded, unicode.IsControl) {
		return Ref{}, false
	}
	target := Ref{Kind: Artifact, Slug: decoded, Version: version}
	switch {
	case len(parts) == 3 && dispatchref.IsIssueKey(parts[0]):
		target.Issue = parts[0]
	case len(parts) == 3 && dispatchref.IsProjectKey(parts[0]):
		target.Project = parts[0]
	case len(parts) == 4 && parts[0] == "agent" && dispatchref.IsSessionID(parts[1]):
		target.Kind, target.Session = AgentFile, parts[1]
	default:
		return Ref{}, false
	}
	return target, true
}

func parsePage(raw string) (Ref, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return Ref{}, invalid(raw)
	}
	if strings.EqualFold(parsed.Hostname(), "github.com") {
		parts := strings.Split(strings.Trim(parsed.EscapedPath(), "/"), "/")
		if len(parts) == 4 && (parts[2] == "issues" || parts[2] == "pull") && parsed.Fragment == "" {
			if external := parts[0] + "/" + parts[1] + "#" + parts[3]; externalIssue.MatchString(external) {
				return Ref{Kind: Issue, External: external}, nil
			}
		}
		return Ref{}, invalid(raw)
	}
	shared, version, ok := dispatchref.ParsePage(raw, dispatchref.NewOrigins(parsed.Scheme+"://"+parsed.Host))
	switch {
	case ok && shared.Kind == "issue":
		return Ref{Kind: Issue, Issue: shared.IssueKey}, nil
	case ok && shared.Kind == "artifact":
		if target, ok := document(shared, version); ok {
			return target, nil
		}
	}
	return Ref{}, invalid(raw)
}

func document(shared dispatchref.Ref, version string) (Ref, bool) {
	var target Ref
	if version != "" {
		number, ok := parseVersion("v" + version)
		if !ok {
			return Ref{}, false
		}
		target.Version = &number
	}
	switch {
	case shared.Session != "":
		target.Kind, target.Session, target.Slug = AgentFile, shared.Session, shared.ID
	case shared.IssueKey != "" && shared.ID == "spec":
		target.Kind, target.Issue = Spec, shared.IssueKey
	default:
		target.Kind, target.Issue, target.Project = Artifact, shared.IssueKey, shared.Project
		if dispatchref.IsStoreUUID(shared.ID) {
			target.ID = shared.ID
		} else {
			target.Slug = shared.ID
		}
	}
	return target, true
}

func parseVersion(pin string) (int, bool) {
	number, ok := strings.CutPrefix(pin, "v")
	if !ok || !dispatchref.IsVersion(number) {
		return 0, false
	}
	version, err := strconv.Atoi(number)
	return version, err == nil
}

func invalid(ref string) error {
	return clikit.Usage(fmt.Sprintf("%q is not a document reference. Use KEY/artifact/%s, KEY/spec, or a full artifact ID.", ref, ref))
}
