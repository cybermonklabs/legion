package changeplan

import (
	"fmt"

	"github.com/sjawhar/envoy/agentloop"
)

func (p *planner) threadChange(operation string, act recordAct, row Record) (string, map[string]any, string, error) {
	switch operation {
	case "thread_resolve":
		return act.tool, map[string]any{"comment": row.ID}, fmt.Sprintf("Resolve the comment %q.", shortly(row.Name)), nil
	case "thread_reopen":
		return act.tool, map[string]any{"comment": row.ID}, fmt.Sprintf("Reopen the comment %q.", shortly(row.Name)), nil
	case "suggestion_accept":
		return act.tool, map[string]any{"comment": row.ID}, fmt.Sprintf("Accept the suggestion %q.", shortly(row.Name)), nil
	case "suggestion_reject":
		return act.tool, map[string]any{"comment": row.ID}, fmt.Sprintf("Reject the suggestion %q.", shortly(row.Name)), nil
	case "comment_delete":
		return act.tool, map[string]any{"comment": row.ID}, fmt.Sprintf("Delete the comment %q.", shortly(row.Name)), nil
	case "comment_edit":
		body, err := p.recordWords("the comment", "the comment "+shortly(row.Name))
		if err != nil {
			return "", nil, "", err
		}
		return act.tool, map[string]any{"comment": row.ID, "body": body},
			fmt.Sprintf("Correct the comment %q to read: %s", shortly(row.Name), body), nil
	case "comment_deliver":
		return p.commentDelivery(act, row)
	case "ask_reword":
		question, err := p.recordWords("the question", "the question "+shortly(row.Name))
		if err != nil {
			return "", nil, "", err
		}
		return act.tool, map[string]any{"ask": row.ID, "question": question},
			fmt.Sprintf("Reword the question %q to read: %s", shortly(row.Name), question), nil
	case "ask_resolve":
		return p.askResolution(act, row)
	default:
		reason, err := p.recordWords("why the approval is declined", "the question "+shortly(row.Name))
		if err != nil {
			return "", nil, "", err
		}
		return act.tool, map[string]any{"ask": row.ID, "reason": reason},
			fmt.Sprintf("Decline the approval %q asks for: %s", shortly(row.Name), reason), nil
	}
}

func (p *planner) commentDelivery(act recordAct, row Record) (string, map[string]any, string, error) {
	found, err := p.decide(map[string]any{}, map[string]agentloop.Question{
		"delivery": choice(map[string]string{
			"btw":   "`request` asks to leave the comment for the agent to read when it next reads its issue",
			"aside": "`request` asks to put the comment to the agent beside the work it runs now",
			"steer": "`request` asks to steer the agent with the comment, so that it reads it before it goes on",
		}, "How does `request` ask to send the comment %q to its agent?", shortly(row.Name)),
	})
	if err != nil {
		return "", nil, "", err
	}
	delivery := found.pick("delivery")
	if delivery == "" || found["delivery"].Confidence <= likely {
		return "", nil, "", ask("Should the comment steer the agent now, go beside its work, or wait for it to read its issue?")
	}
	return act.tool, map[string]any{"comment": row.ID, "delivery": delivery},
		fmt.Sprintf("Send the comment %q to its agent again, as %s.", shortly(row.Name), delivery), nil
}

func (p *planner) askResolution(act recordAct, row Record) (string, map[string]any, string, error) {
	found, err := p.decide(map[string]any{}, map[string]agentloop.Question{
		"resolution": choice(map[string]string{
			"retracted": "`request` takes the question back, because it no longer needs an answer",
			"resolved":  "`request` closes the question because what it asks about is settled another way",
		}, "How does `request` ask to close the question %q?", shortly(row.Name)),
	})
	if err != nil {
		return "", nil, "", err
	}
	kind := found.pick("resolution")
	if (kind != "retracted" && kind != "resolved") || found["resolution"].Confidence <= likely {
		return "", nil, "", ask("Should the question %q be retracted, or closed as settled?", shortly(row.Name))
	}
	reason, err := p.recordWords("why the question closes", "the question "+shortly(row.Name))
	if err != nil {
		return "", nil, "", err
	}
	return act.tool, map[string]any{"ask": row.ID, "kind": kind, "reason": reason},
		fmt.Sprintf("Close the question %q as %s: %s", shortly(row.Name), kind, reason), nil
}
