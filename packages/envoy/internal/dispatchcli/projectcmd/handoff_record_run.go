package projectcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

const handoffBodyMax = 262144

var handoffPhase = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

const (
	handoffPhaseRule = "phase is not a handoff phase: a lowercase letter, then up to 31 lowercase letters, digits or hyphens, such as implement"
	handoffBodyRule  = `body is not one JSON object: a handoff body is a JSON object such as {"head":"<the commit your phase ended at>","note":"<one paragraph for the next role>"}`
)

func runHandoffRecord(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	flags := x.Command().Flags()
	issue, _ := flags.GetString("issue")
	phase, _ := flags.GetString("phase")
	inline, _ := flags.GetString("body")
	file, _ := flags.GetString("body-file")
	ref, err := readsIssueRef(x, issue)
	if err != nil {
		return err
	}
	if !handoffPhase.MatchString(phase) {
		return clikit.Usage(handoffPhaseRule)
	}
	body, err := x.ReadText("body", inline, file)
	if err != nil {
		return err
	}
	if len(body) > handoffBodyMax {
		return clikit.Usage(fmt.Sprintf("The handoff body is %s bytes, and a handoff body holds at most %s bytes.", limitCount(int64(len(body))), limitCount(handoffBodyMax)))
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &object) != nil || object == nil {
		return clikit.Usage(handoffBodyRule)
	}
	identity, err := x.Session(ctx)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return readsDryRun(x, readsInput{"issue", readsIssueName(ref)}, readsInput{"phase", phase}, readsInput{"body", body})
	}
	if identity.Session == "" {
		return clikit.Failure(clikit.Problem{Code: "NO_SESSION", Applied: clikit.AppliedNo,
			Detail: "dispatch handoff record records a handoff for a session, and this call acts for no session. Run it in an agent session, or set DISPATCH_SESSION_ID to the session's UUID."})
	}
	key, err := readsIssueKey(ctx, x, ref)
	if err != nil {
		return err
	}
	request := legion.HandoffWrite[issues.Actor]{Actor: actor, Phase: phase, Body: body}
	var recorded legion.HandoffSummary[issues.Actor]
	answer, err := x.Step(ctx, "create-handoff", dispatchcli.StepInput{Path: map[string]string{"key": key}, Body: request}, &recorded)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Recorded the %s handoff of %s, version %d (id %s)", recorded.Phase, recorded.IssueKey, recorded.Version, recorded.ID)
	return x.Print(clikit.Resource, answer.Body, recipients.Append(text, answer.Body)+"\n")
}
