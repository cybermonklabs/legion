package askcmd

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/asks"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

const askHintLimit = 8

var (
	canonicalID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	compactID   = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	idPrefix    = regexp.MustCompile(`^[0-9a-fA-F][0-9a-fA-F-]{7,}$`)
)

func normalizeUUID(value string) (string, bool) {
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
	compact = strings.ToLower(compact)
	return fmt.Sprintf("%s-%s-%s-%s-%s", compact[:8], compact[8:12], compact[12:16], compact[16:20], compact[20:]), true
}

func isIDPrefix(value string) bool {
	if !idPrefix.MatchString(value) {
		return false
	}
	_, whole := normalizeUUID(value)
	return !whole
}

func askIDOf(value string) string {
	if !strings.HasPrefix(value, "dispatch://") {
		return value
	}
	at := strings.LastIndex(value, "/ask/")
	if at < 0 {
		return value
	}
	id := value[at+len("/ask/"):]
	if id == "" || strings.Contains(id, "/") {
		return value
	}
	return id
}

func askReferenceOwner(reference string) (issue string, document string, ok bool) {
	rest, found := strings.CutPrefix(reference, "dispatch://")
	if !found {
		return "", "", false
	}
	at := strings.LastIndex(rest, "/ask/")
	if at < 0 {
		return "", "", false
	}
	owner := rest[:at]
	if project, slug, isDocument := strings.Cut(owner, "/artifact/"); isDocument {
		return "", project + "/" + slug, true
	}
	return owner, "", true
}

func sessionOpenAsks(ctx context.Context, x dispatchcli.Exec, session string) ([]asks.OpenAsk, error) {
	var page asks.OpenAsks
	if _, err := x.Step(ctx, "list-open-ask", dispatchcli.StepInput{Query: url.Values{"author_session": {session}}}, &page); err != nil {
		return nil, err
	}
	return page.Asks, nil
}

func openAskHints(open []asks.OpenAsk) string {
	if len(open) == 0 {
		return "you have no open asks"
	}
	hints := make([]string, 0, askHintLimit)
	for _, ask := range open[:min(len(open), askHintLimit)] {
		hints = append(hints, fmt.Sprintf("%s — %s", ask.ID[:min(len(ask.ID), 8)], textHead(ask.Question)))
	}
	return "your open asks: " + strings.Join(hints, "; ")
}

const askIDShapeProblem = "ask ids are uuids (a prefix of at least 8 hex characters works)"

func hyphenatedPrefix(digits string) string {
	parts := []string{digits[:8]}
	for at := 8; at < len(digits); at += 4 {
		parts = append(parts, digits[at:min(at+4, len(digits))])
	}
	return strings.Join(parts, "-")
}

func resolveOpenAskID(ctx context.Context, x dispatchcli.Exec, id, session string) (string, error) {
	if whole, ok := normalizeUUID(id); ok {
		return whole, nil
	}
	digits := strings.ReplaceAll(id, "-", "")
	if !isIDPrefix(id) || len(digits) < 8 {
		return "", clikit.Usage(fmt.Sprintf("ask id %s must be a full uuid or a prefix of at least 8 hex characters", id))
	}
	if hyphenated := hyphenatedPrefix(digits); !strings.HasPrefix(hyphenated+"-", id) {
		return "", clikit.Usage(fmt.Sprintf("ask id %s must have the hyphens of a uuid in their places: write %s", id, hyphenated))
	}
	open, err := sessionOpenAsks(ctx, x, session)
	if err != nil {
		return "", err
	}
	prefix := strings.ToLower(id)
	matches := make([]asks.OpenAsk, 0, 1)
	for _, ask := range open {
		if strings.HasPrefix(strings.ToLower(ask.ID), prefix) {
			matches = append(matches, ask)
		}
	}
	if len(matches) == 1 {
		return matches[0].ID, nil
	}
	if len(matches) == 0 {
		return "", clikit.Usage(fmt.Sprintf("ask id %s matches none of the asks on this session; use the full id", id))
	}
	return "", clikit.Usage(fmt.Sprintf("ask id %s matches %d asks on this session; use the full id", id, len(matches)))
}

func askSession(ctx context.Context, x dispatchcli.Exec) (string, error) {
	identity, err := x.Session(ctx)
	if err != nil {
		return "", err
	}
	if identity.Session == "" {
		return "", clikit.Failure(clikit.Problem{Code: "NO_SESSION", Title: "No session", Detail: fmt.Sprintf("%s needs the id of the session it acts for, and this call has none.", x.Command().CommandPath())})
	}
	return identity.Session, nil
}

func readAsk(ctx context.Context, x dispatchcli.Exec, id string) (asks.Ask, error) {
	var read asks.Read
	if _, err := x.Step(ctx, "read-ask", dispatchcli.StepInput{Path: map[string]string{"id": id}}, &read); err != nil {
		return asks.Ask{}, err
	}
	return read.Ask, nil
}

func refuseAskOffReference(x dispatchcli.Exec, reference string, ask asks.Ask) error {
	issue, document, ok := askReferenceOwner(reference)
	if !ok {
		return nil
	}
	switch {
	case issue != "":
		if ask.IssueKey != nil && *ask.IssueKey == issue {
			return nil
		}
	case ask.IssueKey == nil:
		if ask.BlockArtifact != nil && document == ask.BlockArtifact.Project+"/"+ask.BlockArtifact.Slug {
			return nil
		}
		if ask.ArtifactID != nil && document == *ask.ArtifactID {
			return nil
		}
	}
	where := "another document"
	if ask.IssueKey != nil {
		where = fmt.Sprintf("%s; name it dispatch://%s/ask/%s", *ask.IssueKey, *ask.IssueKey, ask.ID)
	}
	owner := issue
	if owner == "" {
		owner = document
	}
	return clikit.Usage(fmt.Sprintf("%s names ask %s on %s, but it is on %s", reference, ask.ID, owner, where))
}

func resolveAskArgument(ctx context.Context, x dispatchcli.Exec, reference string) (string, *asks.Ask, error) {
	id := askIDOf(reference)
	_, whole := normalizeUUID(id)
	session, err := askSession(ctx, x)
	if err != nil {
		return "", nil, err
	}
	if !whole && !isIDPrefix(id) {
		open, listErr := sessionOpenAsks(ctx, x, session)
		if listErr != nil {
			return "", nil, clikit.Usage(askIDShapeProblem)
		}
		return "", nil, clikit.Usage(askIDShapeProblem + "; " + openAskHints(open))
	}
	resolved, err := resolveOpenAskID(ctx, x, id, session)
	if err != nil {
		return "", nil, err
	}
	if !strings.HasPrefix(reference, "dispatch://") {
		return resolved, nil, nil
	}
	ask, err := readAsk(ctx, x, resolved)
	if err != nil {
		return "", nil, err
	}
	if err := refuseAskOffReference(x, reference, ask); err != nil {
		return "", nil, err
	}
	return resolved, &ask, nil
}

func askOwnerDetails(ctx context.Context, x dispatchcli.Exec, ask asks.Ask) (map[string]any, error) {
	if ask.IssueKey != nil {
		return map[string]any{"issue": *ask.IssueKey, "ask": ask.ID}, nil
	}
	if ask.ArtifactID == nil {
		return nil, clikit.Failure(clikit.Problem{Code: "ASK_WITHOUT_OWNER", Title: "Ask without an owner", Detail: fmt.Sprintf("Dispatch answered ask %s with no issue and no document.", ask.ID)})
	}
	document, err := readArtifact(ctx, x, *ask.ArtifactID)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"project":  document.Project,
		"artifact": document.ID,
		"document": document.Project + "/" + document.Slug,
		"ask":      ask.ID,
	}, nil
}

func readArtifact(ctx context.Context, x dispatchcli.Exec, id string) (asks.Artifact, error) {
	var document asks.Artifact
	if _, err := x.Step(ctx, "read-artifact", dispatchcli.StepInput{Path: map[string]string{"id": id}}, &document); err != nil {
		return asks.Artifact{}, err
	}
	return document, nil
}
