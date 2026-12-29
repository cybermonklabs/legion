package changeplan

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
)

const (
	markGate = "mark"
	markPick = "mark_operation"
)

// markChoices are the records the bar writes beside the work rather than in it. The planner
// picks one of them, or asks.
var markChoices = map[string]string{
	"priority_open":   "`request` asks to open a new priority, a line of work that issues are ranked under",
	"priority_update": "`request` asks to change a priority's title, description or owner, or to close a priority",
	"result_retract":  "`request` asks to retract, withdraw or take back a check result",
	"interrupt":       "`request` asks to stop, interrupt or halt the turn an agent is taking",
	"decision_agree":  "`request` asks to agree with a decision of an issue's document, or to take that agreement back",
	"inbox_mark":      "`request` asks to mark the person's own Inbox, or a thread of it, read or unread",
	"unsubscribe":     "`request` asks to take an agent's session off an issue or a document it follows",
	"message_edit":    "`request` asks to correct the words of a message already sent",
	"message_delete":  "`request` asks to delete a message already sent",
	"message_reply":   "`request` asks to answer a message an agent sent",
	"message_again":   "`request` asks to send a message to its agent again",
	"other_record":    "`request` asks to record a check result, a deploy, a handoff, a lens or a definition of words",
}

var (
	markIdentifier = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	markSlug       = regexp.MustCompile(`\b[a-z][a-z0-9]*(?:-[a-z0-9]+)+\b`)
)

// markChanges plans one record beside the work. It answers done when it planned a change or
// asked the person a question. It never guesses: where the typed judgment is unsure, or the
// request leaves out a value the route needs, it asks instead.
func (p *planner) markChanges(asked intent) (*agentwire.PlanProposal, bool, error) {
	if !asked.fields[markGate] {
		return nil, false, nil
	}
	if asked.create || len(asked.actions) != 0 || len(asked.fields) > 1 {
		p.gone = append(p.gone, "the part of the request that changes issues, which goes in a plan of its own")
		if err := p.source.Note(p.ctx, "Left out: a record beside the work is planned on its own"); err != nil {
			return nil, true, err
		}
	}
	picked, err := p.decide(map[string]any{"people": p.people}, map[string]agentloop.Question{
		markPick: choice(markChoices, "Which one of these does `request` ask for?"),
	})
	if err != nil {
		return nil, true, err
	}
	operation := picked.pick(markPick)
	if _, known := markChoices[operation]; !known || picked[markPick].Confidence <= likely {
		return nil, true, ask("I can open or change a priority, retract a check result, stop an agent's turn, " +
			"agree with a decision, mark your Inbox, take an agent off what it follows, and correct, delete, " +
			"answer or send a message again. Which of those should I do?")
	}
	tool, arguments, summary, err := p.markChange(operation)
	if err != nil {
		return nil, true, err
	}
	if err := p.change(tool, arguments); err != nil {
		return nil, true, err
	}
	return &agentwire.PlanProposal{Summary: summary, Changes: p.changes}, true, nil
}

func (p *planner) markChange(operation string) (string, map[string]any, string, error) {
	switch operation {
	case "priority_open":
		return p.priorityOpenChange()
	case "priority_update":
		return p.priorityUpdateChange()
	case "result_retract":
		identifier, err := p.markNamed("Which check result should I retract? Give its identifier.")
		if err != nil {
			return "", nil, "", err
		}
		reason := markQuoted(p.said)
		if reason == "" {
			return "", nil, "", ask("Why is the result retracted? A retraction says why in one line.")
		}
		return "dispatch_result", map[string]any{"retract": identifier, "reason": reason},
			fmt.Sprintf("Retract the check result %s.", identifier), nil
	case "interrupt":
		session, err := p.markNamed("Which agent's turn should I stop? Give its session.")
		if err != nil {
			return "", nil, "", err
		}
		turn := markTurn(p.said)
		if turn == "" {
			return "", nil, "", ask("Which turn should I stop? Give the turn the agent's conversation shows.")
		}
		return "dispatch_interrupt", map[string]any{"session": session, "turn": turn},
			fmt.Sprintf("Stop the turn %s of the agent %s.", turn, session), nil
	case "decision_agree":
		return p.decisionAgreeChange()
	case "inbox_mark":
		return p.inboxMarkChange()
	case "unsubscribe":
		return p.unsubscribeChange()
	case "message_edit", "message_delete", "message_reply", "message_again":
		return p.messageChange(operation)
	}
	return "", nil, "", ask("I can record a check result, a deploy, a handoff, a lens or a definition of words. " +
		"Which one, and on which issue? A result needs its check, its verdict and its commit.")
}

func (p *planner) priorityOpenChange() (string, map[string]any, string, error) {
	identifier := markSlug.FindString(p.said)
	title := markQuoted(p.said)
	if title == "" {
		if said := namedPhrase.FindStringSubmatch(p.said); said != nil {
			title = strings.TrimSpace(said[1])
		}
	}
	if identifier == "" || title == "" {
		return "", nil, "", ask(`Which identifier should the priority take, and what is it called, such as merge-queue called "The merge queue"?`)
	}
	return "dispatch_priority", map[string]any{"priority": identifier, "title": title},
		fmt.Sprintf("Open the priority %s, called %s.", identifier, title), nil
}

func (p *planner) priorityUpdateChange() (string, map[string]any, string, error) {
	identifier := markSlug.FindString(p.said)
	if identifier == "" {
		return "", nil, "", ask("Which priority do you mean? Give its identifier.")
	}
	found, err := p.decide(map[string]any{"people": p.people}, map[string]agentloop.Question{
		"close": noul("Does `request` ask to close, end or stop the priority %s, rather than to change what it says?", identifier),
		"owner": noul("Does `request` ask to change who owns the priority %s?", identifier),
		"title": noul("Does `request` ask to change the title or the description of the priority %s?", identifier),
	})
	if err != nil {
		return "", nil, "", err
	}
	arguments := map[string]any{"priority": identifier}
	if found.yes("close") {
		arguments["remove"] = true
		return "dispatch_priority_update", arguments, fmt.Sprintf("Close the priority %s.", identifier), nil
	}
	said := []string(nil)
	if found.yes("owner") {
		owner, err := p.settingPerson("Which person does `request` ask to give the priority to?")
		if err != nil {
			return "", nil, "", err
		}
		arguments["owner"], said = owner, append(said, "its owner is "+owner)
	}
	if found.yes("title") {
		title := markQuoted(p.said)
		if title == "" {
			return "", nil, "", ask("What should the priority %s say? Give its title in quotation marks.", identifier)
		}
		arguments["title"], said = title, append(said, "it is called "+title)
	}
	if len(said) == 0 {
		return "", nil, "", ask("What should change about the priority %s: its title, its owner, or is it closed?", identifier)
	}
	return "dispatch_priority_update", arguments,
		fmt.Sprintf("On the priority %s, %s.", identifier, strings.Join(said, ", and ")), nil
}

func (p *planner) decisionAgreeChange() (string, map[string]any, string, error) {
	issue, err := p.markIssue()
	if err != nil {
		return "", nil, "", err
	}
	block := markQuoted(p.said)
	if block == "" {
		block = markSlug.FindString(p.said)
	}
	if block == "" {
		return "", nil, "", ask("Which decision of %s do you mean? Give the decision's heading.", issue)
	}
	found, err := p.decide(map[string]any{}, map[string]agentloop.Question{
		"remove": noul("Does `request` ask to take agreement with the decision back, rather than to agree with it?"),
	})
	if err != nil {
		return "", nil, "", err
	}
	arguments := map[string]any{"issue": issue, "decision": block}
	if found.yes("remove") {
		arguments["remove"] = true
		return "dispatch_decision_agree", arguments,
			fmt.Sprintf("Take back agreement with the decision %s of %s.", block, issue), nil
	}
	return "dispatch_decision_agree", arguments,
		fmt.Sprintf("Agree with the decision %s of %s.", block, issue), nil
}

func (p *planner) inboxMarkChange() (string, map[string]any, string, error) {
	found, err := p.decide(map[string]any{}, map[string]agentloop.Question{
		"arm": choice(map[string]string{
			"read":   "`request` asks to mark the Inbox, or a thread of it, read",
			"unread": "`request` asks to mark it unread again",
		}, "What does `request` ask of the Inbox?"),
		"one": noul("Does `request` ask about one thread of the Inbox rather than the whole Inbox?"),
	})
	if err != nil {
		return "", nil, "", err
	}
	arm := found.pick("arm")
	if arm == "" || found["arm"].Confidence <= likely {
		return "", nil, "", ask("Should I mark it read or unread?")
	}
	arguments := map[string]any{"arm": arm}
	if !found.yes("one") {
		return "dispatch_inbox_mark", arguments, fmt.Sprintf("Mark the whole Inbox %s.", arm), nil
	}
	if p.request.Issue == "" {
		return "", nil, "", ask("Which thread of the Inbox do you mean?")
	}
	arguments["kind"], arguments["item"] = "issue", p.request.Issue
	return "dispatch_inbox_mark", arguments, fmt.Sprintf("Mark %s %s in the Inbox.", p.request.Issue, arm), nil
}

func (p *planner) unsubscribeChange() (string, map[string]any, string, error) {
	session, err := p.markNamed("Which agent's session should stop following it? Give its session.")
	if err != nil {
		return "", nil, "", err
	}
	issue, err := p.markIssue()
	if err != nil {
		return "", nil, "", err
	}
	return "dispatch_unsubscribe", map[string]any{"session": session, "issue": issue},
		fmt.Sprintf("Take the session %s off %s.", session, issue), nil
}

func (p *planner) messageChange(operation string) (string, map[string]any, string, error) {
	message, err := p.markNamed("Which message do you mean? Give its identifier.")
	if err != nil {
		return "", nil, "", err
	}
	switch operation {
	case "message_delete":
		return "dispatch_delete_message", map[string]any{"message": message},
			fmt.Sprintf("Delete the message %s.", message), nil
	case "message_again":
		found, err := p.decide(map[string]any{}, map[string]agentloop.Question{
			"delivery": choice(map[string]string{
				"btw":   "`request` asks that the agent reads it at its own pace",
				"aside": "`request` asks that the agent reads it next",
				"steer": "`request` asks that the agent stops for it",
			}, "How does `request` ask that the message reaches the agent?"),
		})
		if err != nil {
			return "", nil, "", err
		}
		delivery := found.pick("delivery")
		if delivery == "" || found["delivery"].Confidence <= likely {
			return "", nil, "", ask("Should the agent read it at its own pace, read it next, or stop for it?")
		}
		return "dispatch_message_delivery", map[string]any{"message": message, "delivery": delivery},
			fmt.Sprintf("Send the message %s to its agent again.", message), nil
	}
	body := markQuoted(p.said)
	if body == "" {
		return "", nil, "", ask("What should the message say? Give the words in quotation marks.")
	}
	if operation == "message_reply" {
		return "", nil, "", ask("Which delivery of the message %s does the answer belong to? Give its attempt.", message)
	}
	return "dispatch_edit_message", map[string]any{"message": message, "body": body},
		fmt.Sprintf("Correct the words of the message %s.", message), nil
}

// markIssue is the issue a mark row stands on: the one the request names, else the issue of
// the page the person writes from. It asks where neither names one.
func (p *planner) markIssue() (string, error) {
	named := issueKeys(p.request.Words)
	switch {
	case len(named) == 1:
		return named[0], nil
	case len(named) == 0 && p.request.Issue != "":
		return p.request.Issue, nil
	case len(named) == 0:
		return "", ask("Which issue do you mean?")
	default:
		return "", ask("Which issue do you mean, %s?", joined(slices.Compact(named)))
	}
}

// markNamed is the identifier the request gives for a record of its own, such as a message, a
// check result or an agent's session. It asks where the request gives none, and where it gives
// more than one, so the row never acts on a record the person did not name.
func (p *planner) markNamed(question string) (string, error) {
	found := slices.Compact(markIdentifier.FindAllString(p.said, -1))
	if len(found) != 1 {
		return "", ask("%s", question)
	}
	return found[0], nil
}

func markQuoted(said string) string {
	if quoted := quotedPhrase.FindStringSubmatch(said); quoted != nil {
		return strings.TrimSpace(quoted[1])
	}
	return ""
}

func markTurn(said string) string {
	turn := regexp.MustCompile(`(?i)\bturn\s+#?([0-9a-zA-Z-]+)`).FindStringSubmatch(said)
	if turn == nil {
		return ""
	}
	return turn[1]
}
