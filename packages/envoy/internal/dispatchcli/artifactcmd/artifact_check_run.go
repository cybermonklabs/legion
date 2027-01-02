package artifactcmd

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

var (
	checkSteps      = docref.Steps{Artifact: "read-removed-artifact"}
	checkBareNumber = regexp.MustCompile(`^[1-9][0-9]*$`)
)

func checkRun(ctx context.Context, x dispatchcli.Exec, args []string) error {
	flags := x.Command().Flags()
	root, _ := flags.GetBool("root")
	terms, _ := flags.GetBool("terms")
	if root && terms {
		_, _ = x.Step(ctx, "read-caller", dispatchcli.StepInput{}, nil)
		return clikit.Usage("--root lists the documents under a root, and --terms lists the terms of one root: give one of them.")
	}
	var given string
	switch {
	case len(args) == 1:
		given = args[0]
	case root:
		return clikit.Usage("--root needs the issue KEY of the root as REF: dispatch artifact check KEY --root.")
	default:
		var err error
		if given, err = checkLegionIssue(ctx, x); err != nil {
			return err
		}
	}
	ref, err := docref.Parse(given)
	if err != nil {
		return err
	}
	issue := ref.Kind == docref.Issue
	switch {
	case ref.Kind == docref.AgentFile:
		_, _ = x.Step(ctx, "read-caller", dispatchcli.StepInput{}, nil)
		return clikit.Usage(fmt.Sprintf("%q names a file of an agent, which no root of The Spec covers. Give a document of an issue or a project.", given))
	case root && !issue:
		return clikit.Usage(fmt.Sprintf("--root walks every issue under the root that REF names, so REF is an issue KEY, not %q.", given))
	case issue && ref.Version != nil:
		return clikit.Usage(fmt.Sprintf("A version number belongs to one document, and an issue has several: name the document, as in %s/spec@v%d.", ref.Issue, *ref.Version))
	}
	if x.DryRun() {
		fields := []checkField{{"ref", given}}
		if root {
			fields = append(fields, checkField{"root", true})
		}
		if terms {
			fields = append(fields, checkField{"terms", true})
		}
		return checkDryRun(x, fields...)
	}
	if !issue {
		return checkDocument(ctx, x, ref, terms)
	}
	key, err := docref.ResolveIssue(ctx, x, ref, "", "resolve-issue")
	if err != nil {
		return err
	}
	switch {
	case root:
		return checkRoot(ctx, x, key)
	case terms:
		return checkIssueTerms(ctx, x, key)
	}
	return checkIssue(ctx, x, key)
}

func checkLegionIssue(ctx context.Context, x dispatchcli.Exec) (string, error) {
	given := x.Getenv("LEGION_ISSUE")
	if given == "" {
		_, _ = x.Step(ctx, "read-caller", dispatchcli.StepInput{}, nil)
		return "", clikit.Usage("dispatch artifact check needs REF, such as DSP-1 or DSP-1/spec@v3, or LEGION_ISSUE naming the issue.")
	}
	if checkBareNumber.MatchString(given) {
		repo, found := x.CwdRepo(ctx)
		if !found {
			return "", clikit.Usage("REF is missing, and LEGION_ISSUE " + given + " needs a GitHub repository in the working directory.")
		}
		return repo + "#" + given, nil
	}
	if ref, err := docref.Parse(given); err == nil && ref.Kind == docref.Issue && ref.Version == nil {
		return given, nil
	}
	return "", clikit.Usage("LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number")
}

func checkDocument(ctx context.Context, x dispatchcli.Exec, ref docref.Ref, terms bool) error {
	if ref.Version == nil {
		return clikit.Usage("name the version of the document: REF@vN")
	}
	t, err := docref.ResolveRef(ctx, x, ref, "", checkSteps)
	if err != nil {
		return err
	}
	form, err := checkRead(ctx, x, t.ID, ref.Version)
	if err != nil {
		var remote *dispatchclient.Error
		if errors.As(err, &remote) && remote.Problem.Status == 403 {
			return nil
		}
		return err
	}
	owner := checkField{"issue", t.Issue}
	if t.Issue == "" {
		owner = checkField{"project", t.Project}
	}
	if terms {
		if err := checkPrint(x, checkTermLines(form), owner, checkField{"artifact", form.ArtifactID}, checkField{"version", form.Version},
			checkField{"root", form.Root}, checkField{"terms", checkList(form.Terms)}, checkField{"unread", checkList(form.Unread)}); err != nil {
			return err
		}
		return dispatchcli.ExitCode(checkFindingsExit)
	}
	if err := checkPrint(x, checkDocumentLines(form), append([]checkField{owner}, checkSummary(form)...)...); err != nil {
		return err
	}
	return checkExit(form.FindingsTotal)
}

func checkExit(findings int) error {
	if findings < 0 {
		return dispatchcli.ExitCode(checkFindingsExit)
	}
	return nil
}
