package artifactcmd

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

func resolveWritten(ctx context.Context, x dispatchcli.Exec, command, raw string, steps docref.Steps, options docref.Options) (docref.Target, error) {
	ref, err := docref.Parse(raw)
	if err != nil {
		return docref.Target{}, err
	}
	if ref.Version != nil {
		return docref.Target{}, clikit.Usage(fmt.Sprintf("dispatch artifact %s writes the live document, so %q takes no @vN. Give the REF without a version.", command, raw))
	}
	if ref.Kind == docref.AgentFile {
		return docref.Target{}, clikit.Usage(fmt.Sprintf("dispatch artifact %s writes an issue or project document, and %q names a session's file.", command, raw))
	}
	return docref.ResolveRef(ctx, x, ref, "", steps, options)
}

func ownerLabel(target docref.Target) string {
	if target.Issue == "" && target.Project != "" {
		return target.Project + "/" + target.Slug
	}
	return target.Issue
}

func documentNames(name, slug string, target docref.Target) string {
	owner := target.Issue
	if owner == "" && target.Project != "" {
		owner = target.Project + "/" + slug
	}
	return fmt.Sprintf("%s (%s) of %s", name, slug, owner)
}

func writeDetails(target docref.Target, slug string, fields map[string]any) map[string]any {
	details := map[string]any{}
	if target.Issue == "" && target.Project != "" {
		details["project"], details["artifact"], details["document"] = target.Project, target.ID, target.Project+"/"+slug
	} else {
		details["issue"] = target.Issue
	}
	for k, v := range fields {
		details[k] = v
	}
	return details
}
