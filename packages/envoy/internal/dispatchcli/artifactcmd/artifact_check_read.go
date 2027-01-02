package artifactcmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
)

func checkRead(ctx context.Context, x dispatchcli.Exec, id string, version *int) (documents.SpecFormRead, error) {
	var form documents.SpecFormRead
	in := dispatchcli.StepInput{Path: map[string]string{"id": id}, Query: documents.SpecFormQuery{Version: version}.Values()}
	if _, err := x.Step(ctx, "read-spec-form", in, &form); err != nil {
		return documents.SpecFormRead{}, err
	}
	return form, nil
}

func checkLatest(ctx context.Context, x dispatchcli.Exec, id string) (documents.SpecFormRead, bool, error) {
	form, err := checkRead(ctx, x, id, nil)
	var remote *dispatchclient.Error
	if errors.As(err, &remote) && remote.Problem.Status == http.StatusConflict && remote.Problem.Code == "NO_VERSION" {
		return documents.SpecFormRead{}, false, nil
	}
	return form, err == nil, err
}

func checkPlays(a documents.ArtifactAddress) bool {
	return a.Kind == "doc" && a.IssueKey != nil && (a.Primary || a.Role == "verification" || a.Role == "" && a.Slug == "verification-md")
}

func checkIssueDocuments(ctx context.Context, x dispatchcli.Exec, key string) ([]documents.ArtifactAddress, error) {
	var answer issues.IssueArtifacts[documents.ArtifactAddress]
	if _, err := x.Step(ctx, "read-issue", dispatchcli.StepInput{Path: map[string]string{"key": key}}, &answer); err != nil {
		return nil, err
	}
	var covered []documents.ArtifactAddress
	for _, a := range answer.Artifacts {
		if checkPlays(a) {
			covered = append(covered, a)
		}
	}
	return covered, nil
}

func checkIssue(ctx context.Context, x dispatchcli.Exec, key string) error {
	covered, err := checkIssueDocuments(ctx, x, key)
	if err != nil {
		return err
	}
	lines := []string{}
	entries := []json.RawMessage{}
	findings := 0
	for _, a := range covered {
		form, found, err := checkLatest(ctx, x, a.ID)
		if err != nil {
			return err
		}
		if !found {
			lines = append(lines, checkNoVersionLine(a.Name))
			continue
		}
		lines = append(lines, form.Name+" version "+strconv.Itoa(form.Version)+":")
		lines = append(lines, checkDocumentLines(form)...)
		entry, err := checkObject(checkSummary(form)...)
		if err != nil {
			return err
		}
		entries = append(entries, entry)
		findings += form.FindingsTotal
	}
	if len(covered) == 0 {
		lines = []string{key + " has no spec and no Verification document, so Dispatch read no document."}
	}
	if err := checkPrint(x, lines, checkField{"issue", key}, checkField{"documents", entries}); err != nil {
		return err
	}
	return checkExit(findings)
}

func checkIssueTerms(ctx context.Context, x dispatchcli.Exec, key string) error {
	covered, err := checkIssueDocuments(ctx, x, key)
	if err != nil {
		return err
	}
	lines := []string{}
	for _, a := range covered {
		form, found, err := checkLatest(ctx, x, a.ID)
		if err != nil {
			return err
		}
		if !found {
			lines = append(lines, checkNoVersionLine(a.Name))
			continue
		}
		return checkPrint(x, append(lines, checkTermLines(form)...), checkField{"issue", key}, checkField{"artifact", form.ArtifactID},
			checkField{"root", form.Root}, checkField{"terms", checkList(form.Terms)}, checkField{"unread", checkList(form.Unread)})
	}
	if len(covered) == 0 {
		lines = []string{key + " has no spec and no Verification document, so Dispatch read no list of terms."}
	}
	return checkPrint(x, lines, checkField{"issue", key}, checkField{"terms", []documents.SpecFormTerm{}}, checkField{"unread", []documents.SpecFormUnread{}})
}

type checkWalk struct {
	x         dispatchcli.Exec
	seen      map[string]bool
	lines     []string
	documents int
	findings  int
}

func checkRoot(ctx context.Context, x dispatchcli.Exec, given string) error {
	var root issues.IssueAddress
	in := dispatchcli.StepInput{Path: map[string]string{"key": given}, Query: issues.IssueReadV2Query{Exclude: []string{"artifacts"}}.Values()}
	if _, err := x.Step(ctx, "read-root-issue", in, &root); err != nil {
		return err
	}
	key := cmp.Or(root.Key, given)
	w := &checkWalk{x: x, seen: map[string]bool{key: true}}
	if err := w.walk(ctx, key, 0); err != nil {
		return err
	}
	found := len(w.seen) - 1
	lines := []string{"Dispatch found no issue under " + key + ", so it read no document."}
	if found > 0 {
		lines = append(w.lines, fmt.Sprintf("Dispatch read %s and %s under %s.", checkCounted(found, "issue"), checkCounted(w.documents, "document"), key))
	}
	return checkPrint(x, lines, checkField{"root", key}, checkField{"issues", found}, checkField{"documents", w.documents}, checkField{"findings", w.findings})
}

func (w *checkWalk) walk(ctx context.Context, parent string, depth int) error {
	indent := strings.Repeat("  ", depth)
	children, err := checkChildren(ctx, w.x, parent)
	if err != nil {
		return err
	}
	children = nil
	for _, child := range children {
		if w.seen[child.Key] {
			continue
		}
		w.seen[child.Key] = true
		artifacts, err := checkChildArtifacts(ctx, w.x, child.Key)
		if err != nil {
			return err
		}
		totals := map[string]int{}
		covered, findings := 0, 0
		var rows []string
		for _, a := range artifacts {
			if !checkPlays(a) {
				continue
			}
			covered++
			form, found, err := checkLatest(ctx, w.x, a.ID)
			if err != nil {
				return err
			}
			if !found {
				rows = append(rows, indent+"  "+checkNoVersionLine(a.Name))
				continue
			}
			w.documents++
			findings += form.FindingsTotal
			for kind, count := range form.Texts {
				totals[kind] += count
			}
			rows = append(rows, fmt.Sprintf("%s  %s version %d (scope %s): %s, with %s.", indent, form.Name, form.Version, form.Scope,
				checkTextCounts(form.Texts), checkCounted(form.FindingsTotal, "finding")))
		}
		w.findings += findings
		line := fmt.Sprintf("%s%s [%s] %s", indent, child.Key, child.Status, child.Title)
		if covered == 0 {
			line += ": no spec and no Verification document."
		} else {
			line += fmt.Sprintf(": %s, with %s.", checkTextCounts(totals), checkCounted(findings, "finding"))
		}
		w.lines = append(append(w.lines, line), rows...)
		if err := w.walk(ctx, child.Key, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func checkChildren(ctx context.Context, x dispatchcli.Exec, parent string) ([]issues.IssueChild, error) {
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[issues.IssueChild], error) {
		var page dispatchwire.Page[issues.IssueChild]
		query := issues.IssueChildrenV2Query{Parent: parent, PageQuery: dispatchwire.PageQuery{Limit: limit, Offset: offset}}.Values()
		if _, err := x.Step(ctx, "list-child-issue", dispatchcli.StepInput{Query: query}, &page); err != nil {
			return wholelist.Page[issues.IssueChild]{}, err
		}
		return wholelist.Page[issues.IssueChild]{Items: page.Items, Total: &page.Total}, nil
	}
	return wholelist.Read(ctx, read, func(c issues.IssueChild) string { return c.Key }, wholelist.KeptChanging)
}

func checkChildArtifacts(ctx context.Context, x dispatchcli.Exec, key string) ([]documents.ArtifactAddress, error) {
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[documents.ArtifactAddress], error) {
		var page dispatchwire.Page[documents.ArtifactAddress]
		in := dispatchcli.StepInput{
			Path:  map[string]string{"key": key},
			Query: documents.ArtifactListV2Query{PageQuery: dispatchwire.PageQuery{Limit: limit, Offset: offset}}.Values(),
		}
		if _, err := x.Step(ctx, "list-child-artifact", in, &page); err != nil {
			return wholelist.Page[documents.ArtifactAddress]{}, err
		}
		return wholelist.Page[documents.ArtifactAddress]{Items: page.Items, Total: &page.Total}, nil
	}
	return wholelist.Read(ctx, read, func(a documents.ArtifactAddress) string { return a.ID }, wholelist.KeptChanging)
}
