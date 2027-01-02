package corecmd

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

type readTarget struct {
	raw     string
	owner   string
	scope   string
	slug    string
	kind    string
	version int
	doc     docref.Ref
}

type readOptions struct {
	asOf               string
	direction          string
	output             string
	blocks             bool
	events, offset     int
	allEvents, history bool
	view               string
}

var (
	readIssueKey = regexp.MustCompile("^" + keyshape.IssueKeyShape + "$")
	readPhase    = regexp.MustCompile("^[a-z][a-z0-9-]{0,31}$")
)

func runRead(ctx context.Context, x dispatchcli.Exec, args []string) error {
	if len(args) != 1 {
		return clikit.Usage("Give one REF, such as DSP-1 or DSP-1/spec.")
	}
	target, err := parseReadTarget(args[0])
	if err != nil {
		return err
	}
	flags := x.Command().Flags()
	var options readOptions
	options.asOf, _ = flags.GetString("as-of")
	options.direction, _ = flags.GetString("references")
	options.blocks, _ = flags.GetBool("blocks")
	options.events, _ = flags.GetInt("events")
	options.allEvents, _ = flags.GetBool("all-events")
	options.offset, _ = flags.GetInt("offset")
	options.history, _ = flags.GetBool("history")
	options.view, _ = flags.GetString("view")
	if options.allEvents && flags.Changed("events") {
		return clikit.Usage("--events and --all-events both say how many events the read lists: name one, --events N for the last N or --all-events for every one")
	}
	if options.events < 1 {
		return clikit.Usage("--events takes an integer of 1 or more.")
	}
	if (flags.Changed("events") || options.allEvents) && target.kind != "issue" && target.kind != "log" {
		return clikit.Usage("Use --events or --all-events with an issue or its /log reference.")
	}
	if options.offset < 0 || flags.Changed("offset") && options.direction == "" {
		return clikit.Usage("Use --offset with --references and give a nonnegative number.")
	}
	if options.view != "" && (target.kind != "issue" || options.view != "plan" && options.view != "conversation") {
		return clikit.Usage("Use --view plan or --view conversation with an issue.")
	}
	if options.history && target.kind != "comment" && target.kind != "message" {
		return clikit.Usage("Use --history with a comment or message reference.")
	}
	options.output, _ = flags.GetString("output")
	if options.direction != "" && options.direction != "in" && options.direction != "out" {
		return clikit.Usage("--references takes in or out.")
	}
	switch target.kind {
	case "issue", "log", "children", "comments":
		return runReadIssue(ctx, x, target, options)
	case "ask", "comment", "message":
		return runReadPost(ctx, x, target, options)
	case "handoff":
		return readHandoff(ctx, x, target, options)
	default:
		return readDocument(ctx, x, target, options)
	}
}

func parseReadTarget(raw string) (readTarget, error) {
	ref := strings.TrimPrefix(raw, "dispatch://")
	key := strings.ToUpper(ref)
	if readIssueKey.MatchString(key) {
		return readTarget{raw: raw, owner: key, scope: "issue", kind: "issue", doc: docref.Ref{Kind: docref.Issue, Issue: key}}, nil
	}
	parts := strings.Split(ref, "/")
	if len(parts) >= 2 && readIssueKey.MatchString(strings.ToUpper(parts[0])) {
		k := strings.ToUpper(parts[0])
		switch parts[1] {
		case "log", "children", "comments":
			if len(parts) == 2 {
				return readTarget{raw: raw, owner: k, scope: "issue", kind: parts[1], doc: docref.Ref{Kind: docref.Issue, Issue: k}}, nil
			}
		case "ask", "comment", "message":
			if len(parts) == 3 && parts[2] != "" && !strings.ContainsAny(parts[2], "?#") {
				return readTarget{raw: raw, owner: k, scope: "issue", kind: parts[1], slug: parts[2]}, nil
			}
		}
	}
	if len(parts) == 2 && parts[0] == "comment" && parts[1] != "" && !strings.ContainsAny(parts[1], "?#") {
		return readTarget{raw: raw, kind: "comment", slug: parts[1]}, nil
	}
	if len(parts) == 3 && readIssueKey.MatchString(strings.ToUpper(parts[0])) && parts[1] == "handoff" {
		phase, suffix, found := strings.Cut(parts[2], "@v")
		version := 0
		if found {
			number, err := strconv.ParseUint(suffix, 10, 31)
			if err != nil || number == 0 || strconv.FormatUint(number, 10) != suffix {
				return readTarget{}, clikit.Usage(fmt.Sprintf("%q must pin a positive @vN version.", raw))
			}
			version = int(number)
		}
		if !readPhase.MatchString(phase) {
			return readTarget{}, clikit.Usage(fmt.Sprintf("%q names an invalid handoff phase.", raw))
		}
		return readTarget{raw: raw, owner: strings.ToUpper(parts[0]), scope: "issue", kind: "handoff", slug: phase, version: version}, nil
	}
	doc, err := docref.Parse(raw)
	if err != nil {
		return readTarget{}, err
	}
	target := readTarget{raw: raw, doc: doc, kind: "artifact", slug: doc.Slug, version: readValue(doc.Version)}
	switch {
	case doc.Kind == docref.Issue:
		target.owner, target.scope, target.kind = doc.Issue, "issue", "issue"
	case doc.Issue != "":
		target.owner, target.scope = doc.Issue, "issue"
	case doc.Project != "":
		target.owner, target.scope = doc.Project, "project"
	case doc.Session != "":
		target.owner, target.scope = doc.Session, "agent"
	default:
		target.scope, target.slug = "id", doc.ID
	}
	return target, nil
}

func readFailure(code, detail string) error {
	return clikit.Failure(clikit.Problem{Code: code, Detail: detail, Applied: clikit.AppliedNo})
}
