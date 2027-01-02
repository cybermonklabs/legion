package artifactcmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func checkCounted(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(count) + " " + noun + "s"
}

func checkTextCounts(texts map[string]int) string {
	return fmt.Sprintf("%s, %s, %s and %s", checkCounted(texts["statement"], "statement"), checkCounted(texts["claim"], "claim"),
		checkCounted(texts["purpose"], "purpose"), checkCounted(texts["definition"], "definition"))
}

func checkReadLine(form documents.SpecFormRead) string {
	read := 0
	for _, count := range form.Texts {
		read += count
	}
	if read == 0 {
		return fmt.Sprintf("Dispatch found no text of The Spec in %s version %d, so it decided nothing about its form.", form.Name, form.Version)
	}
	return "Dispatch read the form of " + checkTextCounts(form.Texts) + ": no text breaks it."
}

func checkUnreadLines(form documents.SpecFormRead) []string {
	lines := make([]string, 0, len(form.Unread))
	for _, u := range form.Unread {
		lines = append(lines, u.Line)
	}
	return lines
}

func checkScopeLine(form documents.SpecFormRead) string {
	switch form.Scope {
	case "no_root":
		return "This server names no root of The Spec, so Dispatch refuses no approval request for its form."
	case "outside":
		return form.Name + " is not under a root of The Spec, so Dispatch refuses no approval request of it for its form."
	case "not_spec":
		return form.Name + " is not the spec or the Verification document of its issue, so Dispatch refuses no approval request of it for its form."
	case "root":
		return form.Name + " belongs to a root of The Spec, so Dispatch refuses no approval request of it for its form."
	}
	return form.Name + " has the scope " + form.Scope + ", so Dispatch refuses no approval request of it for its form."
}

func checkDocumentLines(form documents.SpecFormRead) []string {
	var lines []string
	switch {
	case !form.InScope && form.FindingsTotal == 0:
		lines = []string{checkScopeLine(form), checkReadLine(form)}
	case !form.InScope:
		lines = append([]string{checkScopeLine(form), "The findings below are for you to read."}, form.FindingLines...)
	case form.FindingsTotal == 0:
		lines = []string{checkReadLine(form)}
	default:
		lines = append(lines, form.FindingLines...)
	}
	return append(lines, checkUnreadLines(form)...)
}

func checkNoVersionLine(name string) string {
	return name + " has no version yet, so Dispatch read no text in it."
}

func checkTermLines(form documents.SpecFormRead) []string {
	if form.Root == nil {
		if form.Scope == "no_root" {
			return []string{"This server names no root of The Spec, so it holds no list of terms."}
		}
		return []string{form.Name + " is not under a root of The Spec, so it has no list of terms."}
	}
	lines := checkUnreadLines(form)
	if len(form.Terms) == 0 {
		return append(lines, "The list of terms of "+*form.Root+" holds no term.")
	}
	lines = append(lines, "The list of terms of "+*form.Root+" holds "+checkCounted(len(form.Terms), "term")+":")
	for _, t := range form.Terms {
		lines = append(lines, fmt.Sprintf("%s: %s (%s version %d of %s)", t.Term, t.Definition, t.Document, t.Version, t.Issue))
	}
	return lines
}

func checkSummary(form documents.SpecFormRead) []checkField {
	return []checkField{
		{"artifact", form.ArtifactID}, {"version", form.Version}, {"scope", form.Scope},
		{"refuses_approval", form.RefusesApproval}, {"findings_total", form.FindingsTotal}, {"findings", checkList(form.Findings)},
	}
}

func checkList[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}

type checkField struct {
	name  string
	value any
}

func checkObject(fields ...checkField) (json.RawMessage, error) {
	var b bytes.Buffer
	b.WriteString("{")
	seen := map[string]bool{}
	for _, f := range fields {
		if f.value == nil || seen[f.name] {
			continue
		}
		seen[f.name] = true
		name, err := checkEncode(f.name)
		if err != nil {
			return nil, err
		}
		value, err := checkEncode(f.value)
		if err != nil {
			return nil, err
		}
		if b.Len() > 1 {
			b.WriteString(",")
		}
		b.Write(name)
		b.WriteString(":")
		b.Write(value)
	}
	b.WriteString("}")
	return b.Bytes(), nil
}

func checkEncode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, clikit.Failure(clikit.Problem{Code: "INVALID_OUTPUT", Detail: err.Error()})
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

func checkPrint(x dispatchcli.Exec, lines []string, fields ...checkField) error {
	body, err := checkObject(fields...)
	if err != nil {
		return err
	}
	return x.Print(clikit.Composite, body, strings.Join(lines, "\n"))
}

func checkDryRun(x dispatchcli.Exec, fields ...checkField) error {
	body, err := checkObject(fields...)
	if err != nil {
		return err
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, body, "", "  "); err != nil {
		return clikit.Failure(clikit.Problem{Code: "INVALID_OUTPUT", Detail: err.Error()})
	}
	return x.Print(clikit.Composite, indented.Bytes(), indented.String())
}

func checkExamples(commands ...string) []clikit.Example {
	examples := make([]clikit.Example, 0, len(commands))
	for _, command := range commands {
		examples = append(examples, clikit.Example{Command: command, Class: "fake"})
	}
	return examples
}
