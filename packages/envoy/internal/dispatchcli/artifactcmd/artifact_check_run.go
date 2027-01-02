package artifactcmd

import (
	"context"
	"fmt"
	"regexp"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

var (
	checkSteps      = docref.Steps{Artifact: "read-removed-artifact"}
	checkBareNumber = regexp.MustCompile(`^[1-9][0-9]*$`)
)

func checkRun(ctx context.Context, x dispatchcli.Exec, args []string) error {
	flags := x.Command().Flags()
	terms, _ := flags.GetBool("terms")
	if flags.Changed("root") {
		root, _ := flags.GetString("root")
		return checkRootRun(ctx, x, args, root, terms)
	}
	var given string
	if len(args) == 1 {
		given = args[0]
	} else {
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
		return clikit.Usage(fmt.Sprintf("%q names a file of an agent, which no root of The Spec covers. Give a document of an issue or a project.", given))
	case issue && ref.Version != nil:
		return clikit.Usage(fmt.Sprintf("A version number belongs to one document, and an issue has several: name the document, as in %s/spec@v%d.", ref.Issue, *ref.Version))
	}
	if x.DryRun() {
		fields := []checkField{{"ref", given}}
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
	if terms {
		return checkIssueTerms(ctx, x, key)
	}
	return checkIssue(ctx, x, key)
}

func checkRootRun(ctx context.Context, x dispatchcli.Exec, args []string, root string, terms bool) error {
	const form = "dispatch artifact check --root KEY"
	switch {
	case terms:
		return clikit.Usage("--root walks every issue under one root, and --terms lists the terms of one document: give one of them, as in " + form + ".")
	case len(args) == 1:
		return clikit.Usage(fmt.Sprintf("--root walks every issue under the root that it names, so it takes no REF %q: %s.", args[0], form))
	case root == "":
		return clikit.Usage("--root needs the issue KEY of the root: " + form + ".")
	}
	ref, err := docref.Parse(root)
	if err != nil || ref.Kind != docref.Issue || ref.Version != nil {
		return clikit.Usage(fmt.Sprintf("--root takes the issue KEY of the root, not %q: %s.", root, form))
	}
	if x.DryRun() {
		return checkDryRun(x, checkField{"root", root})
	}
	key, err := docref.ResolveIssue(ctx, x, ref, "", "resolve-issue")
	if err != nil {
		return err
	}
	return checkRoot(ctx, x, key)
}

func checkLegionIssue(ctx context.Context, x dispatchcli.Exec) (string, error) {
	given := x.Getenv("LEGION_ISSUE")
	if given == "" {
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
	t, err := docref.ResolveRef(ctx, x, ref, "", checkSteps)
	if err != nil {
		return err
	}
	form, err := checkRead(ctx, x, t.ID, ref.Version)
	if err != nil {
		return err
	}
	owner := checkField{"issue", t.Issue}
	if t.Issue == "" {
		owner = checkField{"project", t.Project}
	}
	if terms {
		return checkPrint(x, checkTermLines(form), owner, checkField{"artifact", form.ArtifactID}, checkField{"version", form.Version},
			checkField{"root", form.Root}, checkField{"terms", checkList(form.Terms)}, checkField{"unread", checkList(form.Unread)})
	}
	if err := checkPrint(x, checkDocumentLines(form), append([]checkField{owner}, checkSummary(form)...)...); err != nil {
		return err
	}
	return checkExit(form.FindingsTotal)
}

func checkExit(findings int) error {
	if findings > 0 {
		return dispatchcli.ExitCode(checkFindingsExit)
	}
	return nil
}
