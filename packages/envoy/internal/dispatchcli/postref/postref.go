// Package postref resolves the reference that a dispatch command takes for one post: a comment, an
// ask or a message. A reference is a whole id, a dispatch:// address of the post, or an address
// that holds the start of the id, at least 8 hex characters, which the command looks up among the
// posts of the address's owner. A post that a command reads through an address must stand on that
// address's owner.
package postref

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
)

// Kind is the kind of a post.
type Kind string

const (
	// Comment is a comment of an issue, a project document or a direct conversation.
	Comment Kind = "comment"
	// Ask is a question to a person.
	Ask Kind = "ask"
	// Message is a message of an issue or of a direct conversation.
	Message Kind = "message"
)

const (
	// CodeIDStart is the code of a start of an id that names no post, or several, among the posts
	// of its owner.
	CodeIDStart = "POST_ID_START_UNRESOLVED"
	// CodeOffReference is the code of a post that stands on another owner than its address names.
	CodeOffReference = "POST_OFF_REFERENCE"
)

// Ref is a dispatch:// address of a post. Issue names the issue that owns the post, or Project and
// Document the project document and Issue is empty. ID is the whole id or its start as written, and
// Block is the block id after #b-, or empty.
type Ref struct {
	Kind     Kind
	Issue    string
	Project  string
	Document string
	ID       string
	Block    string
}

var (
	issuePost    = regexp.MustCompile(`^dispatch://([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)/(ask|comment|message)/([^/@]+)$`)
	documentPost = regexp.MustCompile(`^dispatch://([A-Z][A-Z0-9]{1,9})/artifact/([^/@]+)/(ask|comment)/([^/@]+)$`)
	canonicalID  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	compactID    = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	idStart      = regexp.MustCompile(`^[0-9a-fA-F][0-9a-fA-F-]{7,}$`)
)

// Parse reads a dispatch:// address of a post, with or without a #b- block. It reports false for
// any other value.
func Parse(value string) (Ref, bool) {
	base, block, _ := strings.Cut(value, "#b-")
	if m := issuePost.FindStringSubmatch(base); m != nil {
		return Ref{Kind: Kind(m[2]), Issue: m[1], ID: m[3], Block: block}, true
	}
	if m := documentPost.FindStringSubmatch(base); m != nil {
		return Ref{Kind: Kind(m[3]), Project: m[1], Document: m[2], ID: m[4], Block: block}, true
	}
	return Ref{}, false
}

// OwnerName names the owner of the post: the issue key, or PROJECT/DOCUMENT.
func (r Ref) OwnerName() string {
	if r.Issue != "" {
		return r.Issue
	}
	return r.Project + "/" + r.Document
}

// DocumentAddress is the dispatch:// address of the project document that owns the post, or empty
// for a post of an issue.
func (r Ref) DocumentAddress() string {
	if r.Issue != "" {
		return ""
	}
	return "dispatch://" + r.Project + "/artifact/" + r.Document
}

// Whole returns the lowercase hyphenated form of a whole id, which may be written without hyphens,
// in braces or after urn:uuid:. It reports false for any other value.
func Whole(value string) (string, bool) {
	compact := value
	switch {
	case len(value) >= 9 && strings.EqualFold(value[:9], "urn:uuid:"):
		compact = value[9:]
	case len(value) == 38 && strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}"):
		compact = value[1 : len(value)-1]
	}
	if canonicalID.MatchString(compact) {
		compact = strings.ReplaceAll(compact, "-", "")
	}
	if !compactID.MatchString(compact) {
		return "", false
	}
	return strings.ToLower(compact[:8] + "-" + compact[8:12] + "-" + compact[12:16] + "-" + compact[16:20] + "-" + compact[20:]), true
}

// IsStart reports whether value can be the start of an id: a hex digit, then hex digits and
// hyphens, at least 8 characters in all, and not a whole id.
func IsStart(value string) bool {
	return idStart.MatchString(value) && !canonicalID.MatchString(value) && !compactID.MatchString(value)
}

// CheckStart refuses, with exit 2 and before any request, an id that is neither whole nor a start
// of at least 8 hex characters with the hyphens of an id in their places.
func CheckStart(kind Kind, id string) error {
	if _, ok := Whole(id); ok {
		return nil
	}
	digits := strings.ReplaceAll(id, "-", "")
	if !IsStart(id) || len(digits) < 8 {
		return clikit.Usage(fmt.Sprintf("%s id %s must be a full uuid or a prefix of at least 8 hex characters", kind, id))
	}
	if placed := hyphenated(digits); !strings.HasPrefix(placed+"-", id) {
		return clikit.Usage(fmt.Sprintf("%s id %s must have the hyphens of a uuid in their places: write %s", kind, id, placed))
	}
	return nil
}

func hyphenated(digits string) string {
	rest := digits[8:]
	take := func() string {
		n := min(4, len(rest))
		part := rest[:n]
		rest = rest[n:]
		return part
	}
	second, third, fourth := take(), take(), take()
	return strings.TrimRight(digits[:8]+"-"+second+"-"+third+"-"+fourth+"-"+rest, "-")
}

// Match returns the one id of ids that starts with id, or the whole id itself. It refuses with
// exit 1 a start that matches none of them or several, naming owner.
func Match(kind Kind, id, owner string, ids []string) (string, error) {
	if whole, ok := Whole(id); ok {
		return whole, nil
	}
	start := strings.ToLower(id)
	var matched []string
	for _, candidate := range ids {
		if strings.HasPrefix(strings.ToLower(candidate), start) {
			matched = append(matched, candidate)
		}
	}
	if len(matched) == 1 {
		return matched[0], nil
	}
	detail := fmt.Sprintf("%s id %s matches %d %ss on %s; use the full id", kind, id, len(matched), kind, owner)
	if len(matched) == 0 {
		detail = fmt.Sprintf("%s id %s matches none of the %ss on %s; use the full id", kind, id, kind, owner)
	}
	return "", clikit.Failure(clikit.Problem{Code: CodeIDStart, Title: "The start of the id names no one post", Detail: detail, Applied: clikit.AppliedNo})
}

// Stand is where a post that a command read stands: the issue that owns it, or nothing, and each
// document id that it names, its own document, the document of its anchor, of its block or of its
// approval.
type Stand struct {
	ID        string
	Issue     string
	Documents []string
}

// CheckStand refuses with exit 1 a post read through ref that stands on another owner. document is
// the id of the project document that ref names, and is empty for a post of an issue.
func CheckStand(ref Ref, refText string, post Stand, document string) error {
	if ref.Issue != "" {
		if post.Issue == ref.Issue {
			return nil
		}
	} else if post.Issue == "" && document != "" && slices.Contains(post.Documents, document) {
		return nil
	}
	where := fmt.Sprintf("%s; name it dispatch://%s/%s/%s", post.Issue, post.Issue, ref.Kind, post.ID)
	if post.Issue == "" {
		where = "another document"
		if ref.Kind == Message {
			where = "no issue: it is a message of a direct conversation"
		}
	}
	return clikit.Failure(clikit.Problem{
		Code: CodeOffReference, Title: "The post stands on another owner", Applied: clikit.AppliedNo,
		Detail: fmt.Sprintf("%s names %s %s on %s, but it is on %s", refText, ref.Kind, post.ID, ref.OwnerName(), where),
	})
}
