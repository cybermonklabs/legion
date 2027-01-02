package projectcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

const readsIssueHelp = "An issue key such as DSP-1, or owner/repo#N for a tracked GitHub issue or linked pull request"

type readsInput struct {
	name  string
	value any
}

func readsDryRun(x dispatchcli.Exec, inputs ...readsInput) error {
	var b bytes.Buffer
	b.WriteString("{")
	n := 0
	for _, input := range inputs {
		if input.value == nil {
			continue
		}
		name, err := readsJSON(input.name, "")
		if err != nil {
			return err
		}
		value, err := readsJSON(input.value, "  ")
		if err != nil {
			return err
		}
		if n > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n  ")
		b.Write(name)
		b.WriteString(": ")
		b.Write(value)
		n++
	}
	if n > 0 {
		b.WriteString("\n")
	}
	b.WriteString("}")
	return x.Print(clikit.Composite, b.Bytes(), b.String()+"\n")
}

func readsJSON(v any, prefix string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent(prefix, "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

func readsIssueRef(x dispatchcli.Exec, value string) (docref.Ref, error) {
	if strings.TrimSpace(value) == "" {
		value = x.Getenv("LEGION_ISSUE")
	}
	if strings.TrimSpace(value) == "" {
		return docref.Ref{}, clikit.Usage("--issue is required. Give an issue key such as DSP-1, or owner/repo#N for a tracked GitHub issue or linked pull request.")
	}
	ref, err := docref.Parse(strings.TrimSpace(value))
	if err != nil || ref.Kind != docref.Issue {
		return docref.Ref{}, clikit.Usage(fmt.Sprintf("--issue %q names no issue. Give an issue key such as DSP-1, or owner/repo#N for a tracked GitHub issue or linked pull request.", value))
	}
	return ref, nil
}

func readsIssueName(ref docref.Ref) string {
	if ref.External != "" {
		return ref.External
	}
	return ref.Issue
}

func readsIssueKey(ctx context.Context, x dispatchcli.Exec, ref docref.Ref) (string, error) {
	if ref.External == "" {
		return ref.Issue, nil
	}
	keys, err := issueKeysFor(ctx, x, ref.External)
	if err != nil {
		return "", err
	}
	switch {
	case len(keys) == 0:
		return "", clikit.Failure(clikit.Problem{Code: "ISSUE_NOT_FOUND", Status: 404, Applied: clikit.AppliedNo,
			Detail: fmt.Sprintf("No Dispatch issue is linked to %s.", ref.External)})
	case len(keys) > 1:
		return "", clikit.Failure(clikit.Problem{Code: "AMBIGUOUS_ISSUE_REF", Status: 400, Applied: clikit.AppliedNo,
			Detail: fmt.Sprintf("The external issue reference %q is linked to several Dispatch issues: %s.", ref.External, strings.Join(keys, ", "))})
	}
	return keys[0], nil
}

func issueKeysFor(ctx context.Context, x dispatchcli.Exec, ref string) ([]string, error) {
	var page dispatchwire.Page[issues.IssueAddress]
	if _, err := x.Step(ctx, "resolve-issue", dispatchcli.StepInput{Query: issues.IssueRefQuery{Ref: ref}.Values()}, &page); err != nil {
		return nil, err
	}
	var keys []string
	for _, item := range page.Items {
		if item.Key != "" {
			keys = append(keys, item.Key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

func readsRefusal(err error) (dispatchwire.Problem, bool) {
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) {
		return dispatchwire.Problem{}, false
	}
	return remote.Problem, true
}

func readsJSString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func readsUnitEscape(r rune) string {
	var b strings.Builder
	if r > 0xFFFF {
		high, low := utf16.EncodeRune(r)
		fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		return b.String()
	}
	fmt.Fprintf(&b, `\u%04x`, r)
	return b.String()
}

func readsPrintableJSON(quoted string) string {
	var b strings.Builder
	for _, r := range quoted {
		if r >= 0x7f && r <= 0x9f || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			b.WriteString(readsUnitEscape(r))
			continue
		}
		b.WriteRune(r)
	}
	return strings.ReplaceAll(b.String(), "##[", `##\u005b`)
}

func readsJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func readsUnits(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

func readsTextHead(text string, length int) string {
	flat := strings.Join(strings.FieldsFunc(text, readsJSSpace), " ")
	if readsUnits(flat) <= length {
		return flat
	}
	n := 0
	for i, r := range flat {
		w := utf16.RuneLen(r)
		if n+w > length {
			return flat[:i] + "…"
		}
		n += w
	}
	return flat
}

func readsLocaleLess(a, b string) bool {
	class := func(r rune) (int, rune) {
		switch {
		case unicode.IsDigit(r):
			return 1, r
		case unicode.IsLetter(r):
			return 2, unicode.ToLower(r)
		}
		return 0, r
	}
	ra, rb := []rune(a), []rune(b)
	for i := 0; i < len(ra) && i < len(rb); i++ {
		ca, ka := class(ra[i])
		cb, kb := class(rb[i])
		if ca != cb {
			return ca < cb
		}
		if ka != kb {
			return ka < kb
		}
	}
	if len(ra) != len(rb) {
		return len(ra) < len(rb)
	}
	for i := range ra {
		if ra[i] != rb[i] {
			return unicode.IsLower(ra[i]) && !unicode.IsLower(rb[i])
		}
	}
	return false
}

func readsFirstUnits(s string, units int) string {
	n := 0
	for i, r := range s {
		w := utf16.RuneLen(r)
		if r == utf8.RuneError {
			w = 1
		}
		if n+w > units {
			return s[:i]
		}
		n += w
	}
	return s
}
