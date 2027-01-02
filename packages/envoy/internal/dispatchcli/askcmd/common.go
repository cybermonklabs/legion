package askcmd

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/asks"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
)

const (
	source          = "Dispatch API"
	noStdin         = "Read stdin only when a -file flag is -."
	authority       = "Uses the caller's Dispatch credential; Dispatch checks that the caller may write where the ask stands."
	commandBarAgent = "command-bar"
	followsAsk      = "You follow this ask: its answer and replies reach you directly."
)

var documentSteps = docref.Steps{
	Artifact: "read-ask-artifact", Issue: "read-issue", ExternalIssue: "list-issue-by-reference",
	IssueArtifacts: "list-issue-artifact", ProjectArtifact: "list-project-artifact-by-slug", ProjectArtifacts: "list-project-artifact",
}

func flagValue(x dispatchcli.Exec, name string) (string, bool) {
	f := x.Command().Flags().Lookup(name)
	if f == nil || !f.Changed {
		return "", false
	}
	return f.Value.String(), true
}

func optional(x dispatchcli.Exec, name string) *string {
	if v, ok := flagValue(x, name); ok {
		return &v
	}
	return nil
}

func textFlag(x dispatchcli.Exec, name string) (string, bool, error) {
	inline, hasInline := flagValue(x, name)
	file, hasFile := flagValue(x, name+"-file")
	if !hasInline && !hasFile {
		return "", false, nil
	}
	value, err := x.ReadText(name, inline, file)
	return value, err == nil, err
}

func problemsOf(err error) []string {
	var refusal *clikit.CommandError
	if errors.As(err, &refusal) && refusal.Exit == clikit.BadUsage {
		if len(refusal.Problem.Problems) > 0 {
			return refusal.Problem.Problems
		}
		return []string{refusal.Problem.Detail}
	}
	return nil
}

func identity(ctx context.Context, x dispatchcli.Exec) (*issues.Actor, error) {
	if _, err := x.Session(ctx); err != nil {
		return nil, err
	}
	return dispatchcli.Actor(ctx, x)
}

type owner struct {
	issue    docref.Ref
	document docref.Ref
	named    bool
}

func ownerOf(x dispatchcli.Exec, artifact string) (owner, []string) {
	if artifact != "" {
		ref, err := docref.Parse(artifact)
		if err != nil || ref.Kind == docref.Issue {
			return owner{}, []string{fmt.Sprintf("--artifact %q must name a document: PROJECT/artifact/SLUG, KEY/artifact/SLUG or its dispatch:// address", artifact)}
		}
		return owner{document: ref, named: true}, nil
	}
	given, named := flagValue(x, "issue")
	if !named {
		given = x.Getenv("LEGION_ISSUE")
	}
	if given == "" {
		return owner{}, []string{"issue is required; supply --issue KEY, --artifact REF or set LEGION_ISSUE"}
	}
	ref, err := docref.Parse(given)
	if err != nil || ref.Kind != docref.Issue {
		return owner{}, []string{"issue must be a native issue key (e.g. LEGION-3) or an external owner/repo#n reference"}
	}
	return owner{issue: ref, named: true}, nil
}

type place struct {
	key, document, project, slug string
}

func (p place) topic() subscribe.Owner {
	if p.key != "" {
		return subscribe.IssueTopic(p.key)
	}
	return subscribe.DocumentTopic(p.project, p.slug)
}

func (p place) projectKey() string {
	if p.key == "" {
		return p.project
	}
	if at := strings.LastIndex(p.key, "-"); at > 0 {
		return p.key[:at]
	}
	return p.key
}

func resolvePlace(ctx context.Context, x dispatchcli.Exec, o owner) (place, error) {
	if o.document.Kind == "" {
		key, err := docref.ResolveIssue(ctx, x, o.issue, "", "list-issue-by-reference")
		return place{key: strings.ToUpper(key)}, err
	}
	target, err := docref.ResolveRef(ctx, x, o.document, "", documentSteps)
	if err != nil {
		return place{}, err
	}
	if target.Issue != "" {
		return place{key: target.Issue}, nil
	}
	return place{document: target.ID, project: target.Project, slug: target.Slug}, nil
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func answered(err error, status int) (*dispatchclient.Error, bool) {
	var remote *dispatchclient.Error
	return remote, errors.As(err, &remote) && remote.Problem.Status == status
}

func actorActText(person string, act *asks.Act) string {
	switch {
	case act == nil:
		return person
	case act.Agent == commandBarAgent && act.TokenName != "":
		return person + ", through the command bar with token " + act.TokenName
	case act.Agent == commandBarAgent:
		return person + ", through the command bar"
	case act.Session != "":
		return person + ", acting through session " + act.Session
	case act.TokenName != "":
		return person + ", acting through token " + act.TokenName
	}
	return person
}

func followLine(ctx context.Context, x dispatchcli.Exec, p place) string {
	if line := subscribe.Line(ctx, x, p.topic()); line != "" {
		return followsAsk + " " + line
	}
	return followsAsk
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
