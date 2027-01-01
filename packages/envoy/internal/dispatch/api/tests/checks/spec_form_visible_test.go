//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
)

func TestTheRequestJudgesTheWordsAndTheAddressesOfALink(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	requireFormRows(t, tree, []formRow{
		{name: "a stop in the address of a link", spec: apitest.FormRequirement("dot", "Dispatch opens [the record](https://example.com/Web.Config)."),
			reads: specform.KindStatement},
		{name: "a stop in another address", spec: apitest.FormRequirement("type", "Dispatch reads [the type](https://learn.example.com/api/System.String)."),
			reads: specform.KindStatement},
		{name: "a number sign in an address", spec: apitest.FormRequirement("guide", "Dispatch follows [the guide](https://example.com/guide#12)."),
			reads: specform.KindStatement},
		{name: "a name of a person split by a link", spec: apitest.FormRequirement("name", "Dispatch asks [Ada](https://example.com/ada) Lovelace."),
			want: []string{"statement name person"}},
		{name: "a name of a person in two links", spec: apitest.FormRequirement("links", "Dispatch asks [Ada](https://example.com/ada) [Lovelace](https://example.com/lovelace)."),
			want: []string{"statement links person"}},
		{name: "the title of an image", spec: apitest.FormRequirement("image-title", "Dispatch shows ![the record](https://example.com/record.png \"Ada Lovelace\")."),
			want: []string{"statement image-title person"}},
		{name: "the title of a link", spec: apitest.FormRequirement("link-title", "Dispatch shows [the record](https://example.com/record \"Ada Lovelace\")."),
			want: []string{"statement link-title person"}},
		{name: "a footnote that links to an issue",
			spec: apitest.FormRequirement("footnote", "Dispatch stores each record.[^note]") + "\n[^note]: See [the issue](dispatch://ACME-12).\n",
			want: []string{"statement footnote dispatch-link"}},
		{name: "a footnote that two statements refer to, which names a person",
			spec: apitest.FormRequirement("first", "Dispatch stores each record.[^note]") + "\n" + apitest.FormRequirement("second", "Dispatch shows each record.[^note]") +
				"\n[^note]: Ada Lovelace wrote it.\n",
			want: []string{"statement first person"}},
		{name: "a broken footnote that a component's name refers to first",
			spec: "## Records[^note] (component `record`)\n\n" + apitest.FormRequirement("later", "Dispatch keeps each record.[^note]") +
				"\n[^note]: Dispatch keeps it; it waits.\n",
			want: []string{"statement later ste100-semicolon"}},
		{name: "a path of a document of a project", spec: apitest.FormRequirement("path", "Dispatch keeps [the terms](/projects/ACME/documents/terms-md)."),
			want: []string{"statement path dispatch-link"}},
		{name: "a path with no / of a document of a project", spec: apitest.FormRequirement("bare", "Dispatch keeps [the terms](projects/ACME/documents/terms-md)."),
			want: []string{"statement bare dispatch-link"}},
		{name: "a path from ./ of a document of a project", spec: apitest.FormRequirement("dot", "Dispatch keeps [the terms](./projects/ACME/documents/terms-md)."),
			want: []string{"statement dot dispatch-link"}},
		{name: "a path from ../../ of a document of a project", spec: apitest.FormRequirement("up", "Dispatch keeps [the terms](../../projects/ACME/documents/terms-md)."),
			want: []string{"statement up dispatch-link"}},
		{name: "a path with no / of an artifact of an agent", spec: apitest.FormRequirement("agent", "Dispatch keeps [the notes](agents/s-1/artifacts/notes-md)."),
			want: []string{"statement agent dispatch-link"}},
		{name: "the control: a path of a page that is no record", spec: apitest.FormRequirement("page", "Dispatch keeps [the guide](/docs/guide)."),
			reads: specform.KindStatement},
		{name: "the control: a path with no / of a page that is no record", spec: apitest.FormRequirement("bare-page", "Dispatch keeps [the guide](docs/guide)."),
			reads: specform.KindStatement},
		{name: "a mail link whose words are a reference", spec: apitest.FormRequirement("mail", "Dispatch keeps [dispatch://ACME-12](mailto:dispatch://ACME-12)xyz."),
			want: []string{"statement mail dispatch-link"}},
		{name: "the control: the address of a link to an issue", spec: apitest.FormRequirement("issue", "Dispatch keeps [the issue](dispatch://ACME-12)."),
			want: []string{"statement issue dispatch-link"}},
	})
}

func TestTheRequestReadsAnAddressAgainstThePageOfItsDocument(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	requireFormRows(t, tree, []formRow{
		{name: "a document of the issue, from its spec", spec: apitest.FormRequirement("notes", "Dispatch keeps [the notes](artifacts/notes-md)."),
			want: []string{"statement notes dispatch-link"}},
		{name: "the Verification document of the issue, from its spec", spec: apitest.FormRequirement("checks", "Dispatch keeps [the checks](artifacts/verification-md)."),
			want: []string{"statement checks dispatch-link"}},
		{name: "the decisions of the issue, from its spec", spec: apitest.FormRequirement("decisions", "Dispatch keeps [the decisions](decisions)."),
			want: []string{"statement decisions dispatch-link"}},
		{name: "a block of the spec, from the spec", spec: apitest.FormRequirement("block", "Dispatch keeps [the part](#b-x1)."),
			want: []string{"statement block dispatch-link"}},
		{name: "a document of the issue by its name alone, from the spec's Artifacts page", spec: apitest.FormRequirement("slug-notes", "Dispatch keeps [the notes](notes-md)."),
			want: []string{"statement slug-notes dispatch-link"}},
		{name: "the terms of the issue by their name alone, from the spec's Artifacts page", spec: apitest.FormRequirement("slug", "Dispatch keeps [the terms](terms-md)."),
			want: []string{"statement slug dispatch-link"}},
		{name: "the Verification document by its name alone, from the spec's Artifacts page", spec: apitest.FormRequirement("slug-checks", "Dispatch keeps [the checks](verification-md)."),
			want: []string{"statement slug-checks dispatch-link"}},
		{name: "the decisions up one folder, from the spec's Artifacts page", spec: apitest.FormRequirement("up-decisions", "Dispatch keeps [the decisions](../decisions)."),
			want: []string{"statement up-decisions dispatch-link"}},
		{name: "the spec up one folder, from the spec's Artifacts page", spec: apitest.FormRequirement("up-spec", "Dispatch keeps [the spec](../spec)."),
			want: []string{"statement up-spec dispatch-link"}},
		{name: "a document of the issue by the singular artifact path, from its spec", spec: apitest.FormRequirement("singular", "Dispatch keeps [the notes](artifact/notes-md)."),
			want: []string{"statement singular dispatch-link"}},
		{name: "the Verification tab of the issue, from its spec", spec: apitest.FormRequirement("tab", "Dispatch keeps [the checks](verification)."),
			want: []string{"statement tab dispatch-link"}},
		{name: "the Activity tab up one folder, from the spec's Artifacts page", spec: apitest.FormRequirement("up-tab", "Dispatch keeps [the events](../activity)."),
			want: []string{"statement up-tab dispatch-link"}},
		{name: "the control: a page that is no record from any page", spec: apitest.FormRequirement("guide", "Dispatch keeps [the guide](docs/guide)."),
			reads: specform.KindStatement},
		{name: "the control: a path up to a page that is no record from any page", spec: apitest.FormRequirement("up-guide", "Dispatch keeps [the guide](../docs/guide)."),
			reads: specform.KindStatement},
	})
	for _, test := range []struct {
		name, address string
		refused       bool
	}{
		{"another document of the issue, by its name alone", "terms-md", true},
		{"a document of the issue, by the path of its Artifacts route", "artifacts/notes-md", true},
		{"the terms of the issue, by the path of their Artifacts route", "artifacts/terms-md", true},
		{"the control: a page that is no record from any page", "docs/guide", false},
	} {
		t.Run("from a Verification document: "+test.name, func(t *testing.T) {
			issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, test.name, "# Spec\n\n"+apitest.FormRequirement("spec", "Dispatch keeps each check."))
			checks := testserver.UploadFormDocument(t, tree.Handler, issue.Key, "verification.md",
				"# Verification\n\n"+apitest.FormRequirement("verified", "Dispatch keeps [the terms]("+test.address+")."))
			response := apitest.RequestFormApproval(t, tree.Handler, checks.ID, nil)
			if !test.refused {
				testserver.RequireFormRequestOpened(t, response)
				return
			}
			var got []string
			for _, finding := range apitest.DecodeBody[core.SpecFormErrorForTest](t, response).Findings {
				got = append(got, fmt.Sprintf("%s %s %s %s", finding.Document, finding.Kind, finding.Node, finding.Rule))
			}
			if want := []string{"verification.md statement verified dispatch-link"}; response.Code != http.StatusConflict || strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("status=%d, the refusal names %q, want 409 naming %q: %s", response.Code, got, want, response.Body.String())
			}
		})
	}
}

func TestTheRequestTakesAProcedureOfOneInstructionInTwentyWords(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	procedure := testserver.FormFault{Node: "run-merge", Kind: specform.KindProcedure}
	requireFormRows(t, tree, []formRow{{name: "a procedure of one instruction in 20 words",
		spec: strings.TrimPrefix(procedure.Document(twentyWords), "# Spec\n\n"), reads: specform.KindProcedure}})
}

func TestTheRequestReadsAPartOfTermsInItsContainer(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	requireFormRows(t, tree, []formRow{
		{name: "a heading in a block quote in the part",
			spec: "## Terms\n\n- **lease**: One record of a claim.\n\n> ## Example\n>\n> A note.\n\n- **bad**: Dispatch performs a validation of each upload.\n",
			want: []string{"definition bad ste100-nominalization"}},
		{name: "the part in a block quote, then a paragraph",
			spec:  "> ## Terms\n>\n> - **lease**: One record of a claim.\n\nDispatch stores each record.\n",
			reads: specform.KindDefinition},
		{name: "the part in a callout, then a paragraph",
			spec:  ":::callout{#terms-note title=\"Terms\"}\n## Terms\n\n- **lease**: One record of a claim.\n:::\n\nDispatch stores each record.\n",
			reads: specform.KindDefinition},
	})
}

func TestTheRequestJudgesNoOtherProse(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	const control = ":::requirement{#control}\nDispatch stores each comment.\n:::\n\n"
	requireFormRows(t, tree, []formRow{
		{name: "an ordinary paragraph with a link to an issue", spec: control + "See [the issue](dispatch://ACME-12).\n", reads: specform.KindStatement},
		{name: "an ordinary heading with the name of a person", spec: control + "## Ada Lovelace\n", reads: specform.KindStatement},
		{name: "the title of a callout with the name of a person",
			spec: control + ":::callout{#note title=\"Ada Lovelace\"}\nDispatch stores each record.\n:::\n", reads: specform.KindStatement},
	})
}

func TestTheRequestJudgesTheTextThatThePageShows(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	requireFormRows(t, tree, []formRow{
		{name: "one part of a name in code font", spec: apitest.FormRequirement("code-one", "Dispatch asks `Ada` Lovelace."),
			want: []string{"statement code-one person"}},
		{name: "both parts of a name in code font", spec: apitest.FormRequirement("code-both", "Dispatch asks `Ada` `Lovelace`."),
			want: []string{"statement code-both person"}},
		{name: "the middle of a name in code font", spec: apitest.FormRequirement("code-middle", "Dispatch asks A`da Love`lace."),
			want: []string{"statement code-middle person"}},
		{name: "the address of a record split by code font", spec: apitest.FormRequirement("code-record", "Dispatch keeps `dispatch://AC`ME-12."),
			want: []string{"statement code-record dispatch-link"}},
		{name: "a name wholly in code font", spec: apitest.FormRequirement("code-name", "Dispatch asks `Ada Lovelace`."),
			want: []string{"statement code-name person"}},
		{name: "a definition wholly in its footnote", spec: "## Terms\n\n- **lease**: [^a]\n\n[^a]: One record of a claim.\n",
			reads: specform.KindDefinition},
		{name: "an address in a sentence", spec: apitest.FormRequirement("url", "Dispatch opens https://example.com/Web.Config."),
			reads: specform.KindStatement},
		{name: "an address at the end of a sentence", spec: apitest.FormRequirement("url-end", "Dispatch opens https://example.com/Web.Config. Dispatch shows it."),
			reads: specform.KindStatement},
		{name: "an address in brackets", spec: apitest.FormRequirement("url-brackets", "Dispatch opens the record (https://example.com/Web.Config)."),
			reads: specform.KindStatement},
		{name: "an address with a query string", spec: apitest.FormRequirement("url-query", "Dispatch opens https://example.com/Web.Config?view=Raw.Text."),
			reads: specform.KindStatement},
		{name: "the address of a pull request whose host is in capitals", spec: apitest.FormRequirement("pr", "Dispatch shows [the change](https://GITHUB.COM/acme/repo/pull/12)."),
			want: []string{"statement pr pull-request"}},
		{name: "the control: a host that ends in github.com", spec: apitest.FormRequirement("other-host", "Dispatch shows [the change](https://notgithub.com/acme/repo/pull/12)."),
			reads: specform.KindStatement},
	})
}

// If this test fails because it is brittle, delete it.
func TestTheRequestReadsEachFormOfANameAsAWholeWord(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	requireFormRows(t, tree, []formRow{
		{name: "a colour of six digits and letters", spec: apitest.FormRequirement("colour", "Dispatch stores the color `#12abcd`."),
			reads: specform.KindStatement},
		{name: "the scope of a package", spec: apitest.FormRequirement("npm", "Dispatch installs `@types/node`."),
			reads: specform.KindStatement},
		{name: "the SSH address of a repository", spec: apitest.FormRequirement("ssh", "Legion clones `git@github.com:owner/repo.git` for each run."),
			reads: specform.KindStatement},
		{name: "the SSH address of a repository in words", spec: apitest.FormRequirement("ssh-words", "Legion clones git@github.com:owner/repo.git for each run."),
			reads: specform.KindStatement},
		{name: "the URL form of an SSH address", spec: apitest.FormRequirement("ssh-url", "Legion clones `ssh://git@github.com/acme/widgets.git` for each run."),
			reads: specform.KindStatement},
		{name: "the URL form of an SSH address in words", spec: apitest.FormRequirement("ssh-url-words", "Legion clones ssh://git@github.com/acme/widgets.git for each run."),
			reads: specform.KindStatement},
		{name: "the URL form of an SSH address of a package", spec: apitest.FormRequirement("git-ssh", "Legion installs `git+ssh://git@github.com/acme/widgets.git` for each run."),
			reads: specform.KindStatement},
		{name: "a path whose first part starts with a stop", spec: apitest.FormRequirement("dot-path", "Dispatch reads `.github/workflows#12` for each run."),
			reads: specform.KindStatement},
		{name: "a path whose first part starts with a dash", spec: apitest.FormRequirement("dash-path", "Dispatch reads -acme/widgets#12 for each run."),
			reads: specform.KindStatement},
		{name: "the control: a pull request by its repository", spec: apitest.FormRequirement("repo", "Dispatch reads acme/widgets#12 for each run."),
			want: []string{"statement repo pull-request"}},
		{name: "the control: an email address in brackets, then a colon", spec: apitest.FormRequirement("mail-brackets", "Dispatch mails the owner (ada@example.com:) each day."),
			want: []string{"statement mail-brackets person"}},
		{name: "the control: an email address after mailto:", spec: apitest.FormRequirement("mailto", "Dispatch mails mailto:ada@example.com each day."),
			want: []string{"statement mailto person"}},
		{name: "the control: the number of a pull request", spec: apitest.FormRequirement("number", "Legion merges each change, as `#12` says."),
			want: []string{"statement number pull-request"}},
		{name: "the control: a handle", spec: apitest.FormRequirement("handle", "Dispatch asks `@legion` about each change."),
			want: []string{"statement handle person"}},
		{name: "an email address with a letter of another script", spec: apitest.FormRequirement("accent-mail", "Dispatch sends each summary to `josé.garcia@example.com`."),
			want: []string{"statement accent-mail person"}},
		{name: "a handle with a letter of another script", spec: apitest.FormRequirement("accent-handle", "Dispatch asks @josé about each change."),
			want: []string{"statement accent-handle person"}},
		{name: "the control: an email address and then a colon", spec: apitest.FormRequirement("mail-colon", "Dispatch mails one person: ada@example.com: she approves each change."),
			want: []string{"statement mail-colon person"}},
		{name: "a name of a person joined to a digit", spec: apitest.FormRequirement("name-digit", "Dispatch asks Ada Lovelace2 about each change."),
			reads: specform.KindStatement},
		{name: "the control: a name of a person", spec: apitest.FormRequirement("name", "Dispatch asks Ada Lovelace about each change."),
			want: []string{"statement name person"}},
		{name: "an scp address before a path in double quotes", spec: apitest.FormRequirement("scp-double", "Legion runs `scp report.txt deploy@build.example.com:\"/srv/my reports/\"` each day."),
			reads: specform.KindStatement},
		{name: "an scp address before a path in single quotes", spec: apitest.FormRequirement("scp-single", "Legion runs `scp report.txt deploy@build.example.com:'/srv/my reports/'` each day."),
			reads: specform.KindStatement},
		{name: "an rsync address before a path from a variable", spec: apitest.FormRequirement("rsync-home", "Legion runs `rsync -a dist/ deploy@build.example.com:$HOME/app/` each day."),
			reads: specform.KindStatement},
		{name: "an scp address before a pattern", spec: apitest.FormRequirement("scp-glob", "Legion runs `scp deploy@build.example.com:*.log logs/` each day."),
			reads: specform.KindStatement},
		{name: "an rsync address before a module", spec: apitest.FormRequirement("rsync-module", "Legion reads `ops@backup.example.com::backups` before each run."),
			reads: specform.KindStatement},
		{name: "the control: an email address, then a colon and a word", spec: apitest.FormRequirement("mail-please", "Dispatch mails ada@example.com: please read each change."),
			want: []string{"statement mail-please person"}},
		{name: "an email address in straight quotes, then a colon", spec: apitest.FormRequirement("mail-quoted", "The field reads \"ada@example.com:\" each day."),
			want: []string{"statement mail-quoted person"}},
		{name: "the stated limit: a copy to the remote home folder", spec: apitest.FormRequirement("scp-home", "Legion runs `scp report.txt deploy@build.example.com:` each day."),
			want: []string{"statement scp-home person"}},
		{name: "the limit's other form: a path after the colon", spec: apitest.FormRequirement("scp-home-path", "Legion runs `scp report.txt deploy@build.example.com:~/` each day."),
			reads: specform.KindStatement},
		{name: "an autolink of a record that a word joins", spec: apitest.FormRequirement("record-glued", "Dispatch stores each comment, as <dispatch://ACME-1>xyz shows."),
			want: []string{"statement record-glued dispatch-link"}},
		{name: "a link of a record whose words are its address, that a word joins", spec: apitest.FormRequirement("record-words-glued",
			"Dispatch stores each comment, as [dispatch://ACME-1](dispatch://ACME-1)xyz shows."), want: []string{"statement record-words-glued dispatch-link"}},
		{name: "an autolink of a pull request that a word joins", spec: apitest.FormRequirement("pull-glued", "Dispatch stores each comment, as <https://github.com/acme/widgets/pull/12>x shows."),
			want: []string{"statement pull-glued pull-request"}},
		{name: "the control: an autolink of a record", spec: apitest.FormRequirement("record-autolink", "Dispatch stores each comment, as <dispatch://ACME-1> shows."),
			want: []string{"statement record-autolink dispatch-link"}},
	})
	const id = "12345678-1234-1234-1234-123456789abc"
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A bare id", "# Spec\n\n"+apitest.FormRequirement("id", "Dispatch stores the value `"+id+"`."))
	response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
	const line = `- statement id in spec.md version 1: it names a record of Dispatch by its id: "` + id + `".`
	if body := response.Body.String(); response.Code != http.StatusConflict || !strings.Contains(body, strings.ReplaceAll(line, `"`, `\"`)) {
		t.Errorf("a bare id: status=%d body=%s, want 409 with the line %q", response.Code, body, line)
	}
}

// If this test fails because it is brittle, delete it.
func TestALineUnderTermsIsRefused(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	const moveOut = "Move a line that defines no term, such as an example or a note, out from under the heading Terms."
	const decision = "Put a decision block above the heading Terms, and after the answer, write the chosen definition under the heading."
	for _, test := range []struct{ name, spec, node string }{
		{"a line of prose", "## Terms\n\nEach term has one definition.\n\n- **lease**: One record of a claim.\n", `"Each term has one definition."`},
		{"an example below a term", "## Terms\n\n- **lease**: One record of a claim.\n  - For example, one lease of a work unit.\n",
			`"For example, one lease of a work unit."`},
	} {
		issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, test.name, "# Spec\n\n"+test.spec)
		response := apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
		body := apitest.DecodeBody[map[string]any](t, response)
		message, _ := body["error"].(string)
		if response.Code != http.StatusConflict || !strings.Contains(message, "- line "+test.node+" in spec.md version 1:") ||
			!strings.Contains(message, moveOut) || !strings.Contains(message, decision) {
			t.Errorf("%s: status=%d error=%q, want 409 naming the line %s and where the other lines go", test.name, response.Code, message, test.node)
		}
	}
}

func TestABrowserEditCanStoreAVersionThatDispatchCannotRead(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentSocket: true, DocumentClock: clocktest.New(time.Now())})
	tree := testserver.SeedSpecFormTree(t, handler, database, deps)
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A spec that a browser edits", "# Spec\n\n"+
		apitest.FormRequirement("clean", "Dispatch shows each record.")+"\n- Lead.\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  Gone.\n  :::\n")
	peer := apitest.ConnectBrowserPeer(t, deps.Docs.(*docs.Service), issue.PrimaryArtifactID)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type != "callout" {
				return true
			}
			node.Children = []*pmdoc.Node{{Type: "footnote_definition", Attrs: pmdoc.Attrs{
				BlockID: pmdoc.Some("moved"), Core: pmdoc.FootnoteAttrs{Label: pmdoc.Some("n")},
			}, Children: node.Children}}
			return false
		})
		return nil
	})
	peer.Barrier(t)
	peer.CloseAndWait(t)
	if _, err := pmdoc.ParseRendering(apitest.VersionText(t, database, issue.PrimaryArtifactID, 2)); err == nil {
		t.Fatal("the browser edit stored a version 2 that the parser reads; the test needs one that it refuses")
	}
	const finding = "- document spec.md in spec.md version 2: Dispatch cannot read this version ("
	const newVersion = "so it cannot judge its texts. Write a new version of the document."
	for _, test := range []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"the request", apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)},
		{"the person's approval", apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", "")},
	} {
		body := apitest.DecodeBody[map[string]any](t, test.response)
		message, _ := body["error"].(string)
		if test.response.Code != http.StatusConflict || body["code"] != "SPEC_FORM" || !strings.Contains(message, finding) || !strings.Contains(message, newVersion) {
			t.Errorf("%s: status=%d body=%s, want 409 SPEC_FORM with %q and %q", test.name, test.response.Code, test.response.Body.String(), finding, newVersion)
		}
	}
	read := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/spec-form", nil, "alice")
	if body := apitest.DecodeBody[map[string]any](t, read); read.Code != http.StatusOK || body["version"] != float64(2) || body["refuses_approval"] != true ||
		!strings.Contains(read.Body.String(), `"rule":"unreadable"`) {
		t.Errorf("the read route: status=%d body=%s, want 200 for version 2, refuses_approval and the rule unreadable", read.Code, read.Body.String())
	}
}

func unreadLine(document string, version int, issue string) string {
	return fmt.Sprintf("Dispatch cannot read %s version %d of %s, an approved document under the root, so no rule compared its texts.", document, version, issue)
}

func unreadOf(t *testing.T, form map[string]any) []string {
	t.Helper()
	listed, _ := form["unread"].([]any)
	var lines []string
	for _, each := range listed {
		item, _ := each.(map[string]any)
		line, _ := item["line"].(string)
		lines = append(lines, line)
	}
	return lines
}

func containsLine(lines []string, prefix string) bool {
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

// If this test fails because it is brittle, delete it.
func TestAnApprovedVersionThatDispatchCannotReadStopsNoOtherJudgment(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	apitest.SeedPeople(t, tree.Database, "dispatch.admin@example.com")
	components := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "The components",
		"# Components\n\n## Dispatch (component `dispatch`)\n\nThe server keeps each issue and each document.\n")
	if response := apitest.ReviewFormDocument(t, tree.Handler, components.PrimaryArtifactID, "approved", ""); response.Code != http.StatusCreated {
		t.Fatalf("approve the components: status=%d body=%s", response.Code, response.Body.String())
	}
	clean := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A clean spec", "# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record."))
	admin := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "Uses a component name",
		"# Spec\n\n"+apitest.FormRequirement("reach-owner", "Each issue reaches Dispatch Admin before its owner starts work."))
	testserver.RequireFormRequestOpened(t, apitest.RequestFormApproval(t, tree.Handler, admin.PrimaryArtifactID, nil))

	apitest.StoreUnreadableVersion(t, tree.Database, components.PrimaryArtifactID, 1)
	line := unreadLine("spec.md", 1, components.Key)

	requested := apitest.RequestFormApproval(t, tree.Handler, clean.PrimaryArtifactID, nil)
	if requested.Code != http.StatusCreated {
		t.Fatalf("the request of a clean spec: status=%d body=%s, want 201", requested.Code, requested.Body.String())
	}
	answer := apitest.DecodeBody[map[string]any](t, requested)
	form, _ := answer["spec_form"].(map[string]any)
	if !containsLine(unreadOf(t, form), line) {
		t.Errorf("the request's spec_form names %q, want the line %q: %s", unreadOf(t, form), line, requested.Body.String())
	}
	if counted, ok := form["terms"].(float64); !ok || counted != 0 {
		t.Errorf("the request's spec_form counts %v terms: %s, want 0, since no approved document under the root defines a term", form["terms"], requested.Body.String())
	}
	read := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+clean.PrimaryArtifactID+"/spec-form", nil, "alice")
	if body := apitest.DecodeBody[map[string]any](t, read); read.Code != http.StatusOK || !containsLine(unreadOf(t, body), line) || body["refuses_approval"] != false {
		t.Errorf("the read route: status=%d body=%s, want 200 naming %q and refusing nothing", read.Code, read.Body.String(), line)
	}
	gate := core.SpecFormCarryBreaksFormFuncForTest(tree.Deps.SpecForm)
	tx, err := tree.Database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	breaks, err := gate(context.Background(), tx, nil, model.AskApprovalDocument{ArtifactID: clean.PrimaryArtifactID, Name: "spec.md", Version: 1})
	_ = tx.Rollback(context.Background())
	if breaks || err != nil {
		t.Errorf("the carry's gate of the clean spec = %v, %v; want false and no error", breaks, err)
	}
	if approved := apitest.ReviewFormDocument(t, tree.Handler, clean.PrimaryArtifactID, "approved", ""); approved.Code != http.StatusCreated {
		t.Errorf("the person's approval of the clean spec: status=%d body=%s, want 201", approved.Code, approved.Body.String())
	}

	refused := apitest.RequestFormApproval(t, tree.Handler, admin.PrimaryArtifactID, nil)
	if refused.Code != http.StatusConflict {
		t.Fatalf("the request that names Dispatch Admin: status=%d body=%s, want 409", refused.Code, refused.Body.String())
	}
	refusal := apitest.DecodeBody[map[string]any](t, refused)
	message, _ := refusal["error"].(string)
	if !strings.Contains(message, `statement reach-owner in spec.md version 1: it names a person: "Dispatch Admin".`) || !strings.Contains(message, "\n"+line) {
		t.Errorf("the refusal's words are %q, want the person finding and the line %q", message, line)
	}
}

func TestTheV2ApprovalRequestAnswersTheSpecFormTheOldOneAnswers(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	covered := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "A clean spec", "# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record."))
	outside := apitest.CreateFormIssue(t, tree.Handler, tree.Outside, "A spec of other work", "# Spec\n\n"+apitest.FormRequirement("other", "Dispatch keeps each record."))
	formOf := func(version, document string, status int) (string, bool) {
		t.Helper()
		path := "/api/" + version + "/artifacts/" + document + "/approval-requests"
		response := apitest.SessionRequest(t, tree.Handler, http.MethodPost, path, map[string]any{"actor": apitest.SessionActor()})
		if response.Code != status {
			t.Fatalf("POST %s: %d %s, want %d", path, response.Code, response.Body.String(), status)
		}
		form, held := apitest.DecodeBody[map[string]json.RawMessage](t, response)["spec_form"]
		return string(form), held
	}
	opened, held := formOf("v2", covered.PrimaryArtifactID, http.StatusCreated)
	if !held || !strings.Contains(opened, `"root":"ACME-1"`) || !strings.Contains(opened, `"statement":1`) {
		t.Fatalf("the request that opens the ask on /api/v2 answers the spec_form %s, want the form under ACME-1 with one statement", opened)
	}
	for _, version := range []string{"v1", "v2"} {
		if again, held := formOf(version, covered.PrimaryArtifactID, http.StatusOK); !held || again != opened {
			t.Errorf("the request again on /api/%s answers the spec_form %s, want %s", version, again, opened)
		}
	}
	if form, held := formOf("v2", outside.PrimaryArtifactID, http.StatusCreated); held {
		t.Errorf("the request for a document under no root answers the spec_form %s, want no member", form)
	}
}

func TestAVersionThatTheJudgmentNamesAndDispatchCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	tree := testserver.NewSpecFormTree(t, testserver.TestServerOptions{SpecRoots: "ACME-1", DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateFormIssue(t, tree.Handler, tree.Root, "An unreadable spec", "# Spec\n\n"+apitest.FormRequirement("clean", "Dispatch shows each record."))
	apitest.StoreUnreadableVersion(t, tree.Database, issue.PrimaryArtifactID, 1)
	for _, test := range []struct {
		name     string
		response func() *httptest.ResponseRecorder
	}{
		{"the request", func() *httptest.ResponseRecorder {
			return apitest.RequestFormApproval(t, tree.Handler, issue.PrimaryArtifactID, nil)
		}},
		{"the person's approval", func() *httptest.ResponseRecorder {
			return apitest.ReviewFormDocument(t, tree.Handler, issue.PrimaryArtifactID, "approved", "")
		}},
	} {
		response := test.response()
		body := apitest.DecodeBody[map[string]any](t, response)
		if response.Code != http.StatusConflict || body["code"] != "SPEC_FORM" {
			t.Errorf("%s: status=%d body=%s, want 409 SPEC_FORM", test.name, response.Code, response.Body.String())
		}
	}
	read := apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/spec-form", nil, "alice")
	if body := apitest.DecodeBody[map[string]any](t, read); read.Code != http.StatusOK || body["refuses_approval"] != true || !strings.Contains(read.Body.String(), `"rule":"unreadable"`) {
		t.Errorf("the read route: status=%d body=%s, want 200, refuses_approval and the rule unreadable", read.Code, read.Body.String())
	}
	gate := core.SpecFormCarryBreaksFormFuncForTest(tree.Deps.SpecForm)
	tx, err := tree.Database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	breaks, err := gate(context.Background(), tx, nil, model.AskApprovalDocument{ArtifactID: issue.PrimaryArtifactID, Name: "spec.md", Version: 1})
	_ = tx.Rollback(context.Background())
	if !breaks || err != nil {
		t.Errorf("the carry's gate of the unreadable version = %v, %v; want a break and no error", breaks, err)
	}
}
