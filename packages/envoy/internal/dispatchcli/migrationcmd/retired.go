package migrationcmd

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type retiredCommand struct {
	name   string
	path   string
	method string
	body   string
	rule   string
}

const (
	retiredIssue = "/api/v2/issues/DSP-1"
	retiredSpec  = "dispatch://DSP-1/spec"
	retiredLens  = "dispatch://lens/01234567-0000-4000-8000-000000000001"
	moveRule     = "Only a person or the node's author can move a node into or out of proposed or settled."
	goneRule     = "Only a person can move a lens, finding, risk or constraint to gone; its author can mark it overtaken instead."
)

func nodePath(address string) string {
	return retiredIssue + "/nodes/" + url.QueryEscape(address)
}

var retiredCommands = []retiredCommand{
	{name: "lens", method: "POST", path: retiredIssue + "/lenses", body: `{"on":"dispatch://DSP-1/spec","kind":"trade-off","findings":["A second region doubles the cost of the write path."]}`},
	{name: "lenses", path: "/api/v2/lenses?on=" + url.QueryEscape(retiredSpec)},
	{name: "finding", method: "POST", path: nodePath(retiredLens) + "/findings", body: `{"text":"A second region doubles the cost of the write path."}`},
	{name: "risk", method: "POST", path: retiredIssue + "/risks", body: `{"lens":"dispatch://lens/01234567-0000-4000-8000-000000000001","heading":"The migration locks the table for minutes.","early_warning":"Writes queue behind the lock.","prevention":"Build the index concurrently."}`},
	{name: "constraint", method: "POST", path: retiredIssue + "/constraints", body: `{"standard":"RFC 9110","reference":"section 9.2.2, idempotent methods"}`},
	{name: "constraints", path: retiredIssue + "/constraints"},
	{name: "pointer", method: "POST", path: nodePath(retiredLens) + "/pointers", body: `{"kind":"has_kind","action":"retarget","from":"trade-off","to":"botec"}`},
	{name: "state", method: "PUT", path: nodePath(retiredSpec+"#b-r-cache") + "/state", body: `{"state":"proposed"}`, rule: moveRule + " " + goneRule},
	{name: "settle", method: "PUT", path: nodePath(retiredSpec+"#b-r-cache") + "/state", body: `{"state":"settled"}`, rule: moveRule},
	{name: "proposed", path: retiredIssue + "/nodes?state=proposed"},
	{name: "premortem-convert", method: "POST", path: "/api/v1/issues/DSP-1/artifacts/premortem-md/premortem-convert", body: `{"prevented_by":[{"risk":1,"checks":["dispatch://DSP-1/artifact/verification-md#b-k1"],"reason":"k1 fails a slice that ships nothing a user sees."}],"dry_run":false}`},
}

var shellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(value string) string {
	if shellWord.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func flagWithValue(flag, value string) []string {
	if strings.HasPrefix(value, "--") {
		return []string{flag + "=" + shellQuote(value)}
	}
	return []string{flag, shellQuote(value)}
}

func jsonString(value string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range value {
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&out, `\u%04x`, r)
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

func retiredCall(command retiredCommand, session string) string {
	words := append([]string{"dispatch", "api"}, flagWithValue("--path", command.path)...)
	if command.method == "" {
		return strings.Join(words, " ")
	}
	body := command.body
	if session != "" {
		body = strings.TrimSuffix(body, "}") + `,"actor":{"kind":"session","id":` + jsonString(session) + "}}"
	}
	words = append(words, flagWithValue("--method", command.method)...)
	words = append(words, flagWithValue("--body", body)...)
	return strings.Join(words, " ")
}

func sessionFirst(command retiredCommand, session string, sessionErr error) string {
	again := fmt.Sprintf("run `dispatch %s` again", command.name)
	switch {
	case sessionErr != nil:
		sentence := strings.TrimPrefix(sessionErr.Error(), "dispatch: ")
		if !strings.HasSuffix(sentence, ".") {
			sentence += "."
		}
		return fmt.Sprintf("`dispatch api` is refused here too: %s Set that right first, and %s. ", sentence, again)
	case session != "" || command.method == "":
		return ""
	default:
		return fmt.Sprintf("If you call with a token and not with your own sign-in, first set DISPATCH_SESSION_ID to the id of your session and %s: the call then names that session. ", again)
	}
}

func retiredLine(command retiredCommand, identity dispatchcli.Identity, sessionErr error) string {
	session := ""
	if sessionErr == nil && strings.TrimSpace(identity.Session) != "" {
		session = identity.Session
	}
	rule := ""
	if command.rule != "" {
		rule = command.rule + " "
	}
	return fmt.Sprintf("dispatch %s was not called: this command is gone. %s%sWith your own values in it, this call does the job: %s", command.name, rule, sessionFirst(command, session, sessionErr), retiredCall(command, session))
}

func runRetired(command retiredCommand) dispatchcli.Run {
	return func(ctx context.Context, x dispatchcli.Exec, _ []string) error {
		identity, err := x.Session(ctx)
		return clikit.Usage(retiredLine(command, identity, err))
	}
}
