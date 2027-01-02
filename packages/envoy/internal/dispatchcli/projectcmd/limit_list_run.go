package projectcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type limitSet struct {
	BlockUnits           int64 `json:"block_units"`
	ItemBlocks           int64 `json:"item_blocks"`
	AskUnits             int64 `json:"ask_units"`
	AskQuestionUnits     int64 `json:"ask_question_units"`
	ApprovalSummaryUnits int64 `json:"approval_summary_units"`
	AskOptions           int64 `json:"ask_options"`
	EventBodyUnits       int64 `json:"event_body_units"`
	RequestBytes         int64 `json:"request_bytes"`
	DocumentBytes        int64 `json:"document_bytes"`
	HandoffBytes         int64 `json:"handoff_bytes"`
}

func runLimitList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	if x.DryRun() {
		return readsDryRun(x)
	}
	var schema struct {
		Limits json.RawMessage `json:"limits"`
	}
	if _, err := x.Step(ctx, "read-schema", dispatchcli.StepInput{}, &schema); err != nil {
		return err
	}
	var limits limitSet
	if len(schema.Limits) == 0 || string(schema.Limits) == "null" || json.Unmarshal(schema.Limits, &limits) != nil {
		return invalidAnswer("the limits")
	}
	return x.Print(clikit.Resource, schema.Limits, formatLimits(limits))
}

func formatLimits(l limitSet) string {
	lines := []string{
		fmt.Sprintf("One block of a body - a paragraph, list, quote, table or code block: %s characters (UTF-16 units).", limitCount(l.BlockUnits)),
		fmt.Sprintf("Blocks in one body: %s.", limitCount(l.ItemBlocks)),
		fmt.Sprintf("An ask's question and its options together: %s characters (UTF-16 units).", limitCount(l.AskUnits)),
		fmt.Sprintf("An ask question when opened through the API: %s characters (UTF-16 units).", limitCount(l.AskQuestionUnits)),
		fmt.Sprintf("An approval request's summary: %s characters (UTF-16 units).", limitCount(l.ApprovalSummaryUnits)),
		fmt.Sprintf("Options on one ask: %s.", limitCount(l.AskOptions)),
		fmt.Sprintf("The body an event carries whole: %s characters (UTF-16 units); a longer body reaches a reader cut, and the item itself holds the rest.", limitCount(l.EventBodyUnits)),
		fmt.Sprintf("One request: %s bytes.", limitCount(l.RequestBytes)),
		fmt.Sprintf("One markdown document: %s bytes.", limitCount(l.DocumentBytes)),
		fmt.Sprintf("One handoff body: %s bytes.", limitCount(l.HandoffBytes)),
		"Dispatch holds every write to these bounds and refuses a longer text, naming the block or the field that passed one.",
	}
	return strings.Join(lines, "\n") + "\n"
}

func limitCount(n int64) string {
	digits := strconv.FormatInt(n, 10)
	sign := ""
	if strings.HasPrefix(digits, "-") {
		sign, digits = "-", digits[1:]
	}
	var b strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	return sign + b.String()
}
