package corecmd

import (
	"fmt"
	"strings"
	"time"
)

func formatDocumentLines(out documentReadOutput, retired, blocks bool) string {
	var text strings.Builder
	if out.Token != nil {
		fmt.Fprintf(&text, "Document token: %s\n", *out.Token)
	}
	if out.DeleteCount != nil {
		fmt.Fprintf(&text, "Delete count: %d\n", *out.DeleteCount)
	}
	if out.SHA256 != "" {
		fmt.Fprintf(&text, "Content: sha256:%s\n", out.SHA256)
	}
	formatDocumentApproval(&text, out.Approval, "Approval")
	for _, ask := range out.Asks {
		switch ask.State {
		case "answered":
			fmt.Fprintf(&text, "Ask %q answered by %s at %s: %s\n", ask.BlockID, ask.AnsweredBy, ask.AnsweredAt, readValue(ask.Answer))
		case "resolved":
			fmt.Fprintf(&text, "Ask %q resolved.\n", ask.BlockID)
		}
	}
	if retired {
		text.WriteString("Retired: Dispatch retired this document. Its saved versions stay readable.\n")
	}
	if len(out.OpenThreads) > 0 {
		text.WriteString("Open anchored threads:\n")
		for _, thread := range out.OpenThreads {
			fmt.Fprintln(&text, thread)
		}
	}
	if blocks {
		if out.Version == nil {
			text.WriteString("Document version: none yet\n")
		} else {
			fmt.Fprintf(&text, "Document version: %d\n", *out.Version)
		}
	}
	for _, reference := range out.References {
		fmt.Fprintln(&text, reference)
	}
	fmt.Fprintf(&text, "Versions: %d\nLinks: %d\nReferenced by: %d\n", out.Versions, out.Links, out.ReferencedBy)
	fmt.Fprintln(&text, formatReadNode(out.Node))
	return text.String()
}

func formatDocumentApproval(text *strings.Builder, approval *artifactApproval, label string) {
	if approval == nil {
		return
	}
	switch approval.State {
	case "awaiting":
		by := "unknown"
		if approval.RequestedBy != nil {
			by = approval.RequestedBy.ID
		}
		waiting := ""
		if approval.WaitingOn != "" {
			waiting = ", waiting on " + approval.WaitingOn
		}
		fmt.Fprintf(text, "%s: awaiting%s (requested by %s, ask %s)\n", label, waiting, by, readValue(approval.AskID))
	case "approved", "stale", "changes_requested":
		by := "unknown"
		if approval.By != nil {
			by = approval.By.ID
		}
		if approval.State == "changes_requested" {
			fmt.Fprintf(text, "%s: changes requested on v%d by %s: %s\n", label, readValue(approval.Version), by, readValue(approval.Reason))
			return
		}
		fmt.Fprintf(text, "%s: approved v%d by %s", label, readValue(approval.Version), by)
		if approval.State == "stale" {
			fmt.Fprintf(text, ", changed since (now v%d)", approval.LatestVersion)
		}
		text.WriteByte('\n')
	}
}

func formatReadNode(node readNode) string {
	fact := func(who string, at *time.Time) string {
		if who == "" {
			who = "nobody recorded"
		}
		if at != nil {
			who += " at " + at.Format(time.RFC3339Nano)
		}
		return who
	}
	line := fmt.Sprintf("Node: %s %s · made by %s · changed by %s", node.Kind, node.Ref, fact(node.MadeBy, node.MadeAt), fact(strings.Join(node.ChangedBy, ", "), node.ChangedAt))
	if node.Parent != "" {
		line += " · part of " + node.Parent
	}
	return line
}
