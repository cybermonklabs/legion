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
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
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

var (
	issueKey      = regexp.MustCompile("^" + keyshape.IssueKeyShape + "$")
	externalIssue = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)
	projectKey    = regexp.MustCompile(keyshape.ProjectKeyPattern)
	uuid          = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
)

// Parse reads the address locally so that a caller can reject bad syntax before any request.
func Parse(ref string) (Ref, error) {
	raw := ref
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		parsed, err := url.Parse(ref)
		if err != nil || parsed.Host == "" || parsed.Fragment != "" {
			return Ref{}, invalid(raw)
		}
		parts := strings.Split(strings.Trim(parsed.EscapedPath(), "/"), "/")
		switch {
		case len(parts) == 2 && parts[0] == "issues":
			ref = parts[1]
		case len(parts) == 4 && strings.EqualFold(parsed.Hostname(), "github.com") && (parts[2] == "issues" || parts[2] == "pull"):
			ref = parts[0] + "/" + parts[1] + "#" + parts[3]
		case len(parts) == 4 && (parts[0] == "issues" || parts[0] == "projects") && (parts[2] == "artifacts" || parts[2] == "documents"):
			ref = parts[1] + "/artifact/" + parts[3]
		case len(parts) == 4 && parts[0] == "agents" && parts[2] == "artifacts":
			ref = "agent/" + parts[1] + "/artifact/" + parts[3]
		default:
			return Ref{}, invalid(raw)
		}
		if version := parsed.Query().Get("version"); version != "" {
			ref += "@v" + version
		}
	}
	ref = strings.TrimPrefix(ref, "dispatch://")
	if externalIssue.MatchString(ref) {
		return Ref{Kind: Issue, External: ref}, nil
	}
	if ref == "" || strings.ContainsAny(ref, "?#") {
		return Ref{}, invalid(raw)
	}
	parts := strings.Split(ref, "/")
	for i, part := range parts {
		decoded, err := url.PathUnescape(part)
		if err != nil || decoded == "" || strings.ContainsAny(decoded, "/\\?#") || strings.ContainsFunc(decoded, unicode.IsControl) {
			return Ref{}, invalid(raw)
		}
		parts[i] = decoded
	}
	last := len(parts) - 1
	target := Ref{}
	if stem, version, ok := strings.Cut(parts[last], "@v"); ok {
		number, err := strconv.ParseUint(version, 10, 31)
		if err != nil || number == 0 || strconv.FormatUint(number, 10) != version || stem == "" {
			return Ref{}, invalid(raw)
		}
		v := int(number)
		target.Version = &v
		parts[last] = stem
	}
	name := parts[last]
	key := strings.ToUpper(parts[0])
	switch {
	case len(parts) == 1 && uuid.MatchString(strings.ToLower(name)), len(parts) == 2 && parts[0] == "artifact" && uuid.MatchString(strings.ToLower(name)):
		target.Kind, target.ID = Artifact, strings.ToLower(name)
	case len(parts) == 1 && issueKey.MatchString(key):
		target.Kind, target.Issue = Issue, key
	case len(parts) == 1 && projectKey.MatchString(key) && target.Version == nil:
		return Ref{}, clikit.Usage(fmt.Sprintf("%q names a project. Use dispatch project view %s.", raw, key))
	case len(parts) == 4 && parts[0] == "agent" && parts[2] == "artifact":
		target.Kind, target.Session, target.Slug = AgentFile, parts[1], name
	case len(parts) == 2 && issueKey.MatchString(key) && name == "plan":
		target.Kind, target.Issue = Plan, key
	case len(parts) == 2 && issueKey.MatchString(key) && name == "spec":
		target.Kind, target.Issue = Spec, key
	case len(parts) == 2 && issueKey.MatchString(key) && name == "verification":
		target.Kind, target.Issue, target.Slug = Artifact, key, "verification-md"
	case len(parts) == 3 && parts[1] == "artifact" && (issueKey.MatchString(key) || projectKey.MatchString(key)):
		target.Kind = Artifact
		if issueKey.MatchString(key) {
			target.Issue = key
		} else {
			target.Project = key
		}
		if uuid.MatchString(strings.ToLower(name)) {
			target.ID = strings.ToLower(name)
		} else {
			target.Slug = name
		}
	case len(parts) >= 3 && issueKey.MatchString(key) && parts[1] == "handoff":
		return Ref{}, clikit.Usage(fmt.Sprintf("%q names a handoff. Use dispatch read %s.", raw, raw))
	case len(parts) >= 2 && issueKey.MatchString(key) && strings.Contains("|ask|comment|message|log|children|comments|tab|block|", "|"+parts[1]+"|"):
		return Ref{}, clikit.Usage(fmt.Sprintf("%q names a %s. Use dispatch read %s.", raw, parts[1], raw))
	default:
		return Ref{}, invalid(raw)
	}
	return target, nil
}

func invalid(ref string) error {
	return clikit.Usage(fmt.Sprintf("%q is not a document reference. Use KEY/artifact/%s, KEY/spec, or a full artifact ID.", ref, ref))
}
