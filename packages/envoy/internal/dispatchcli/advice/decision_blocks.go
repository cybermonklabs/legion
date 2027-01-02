package advice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
)

// OpenBlockAskTheHuman is the remedy line of a refusal that an open ask block stops.
const OpenBlockAskTheHuman = "Tell the human which block is open and ask them to answer it or to waive it."

// OpenBlockWaived tells the caller how to close a block that the human waives.
const OpenBlockWaived = "If they waive it, close the block with dispatch ask resolve ID (--kind resolved, their words as the --reason)"

// OpenAskBlocks is the code of both refusals: the call would leave a person's question unanswered.
const OpenAskBlocks = "OPEN_ASK_BLOCKS"

// DecisionDocument is the live document whose ask blocks a refusal reads: its artifact ID and name,
// the key of the issue that holds it (empty for a project document), and its review state and the
// latest version that review counts.
type DecisionDocument struct {
	ID            string
	Name          string
	Issue         string
	ApprovalState string
	LatestVersion int
}

// BlockEdit is one operation of an edit as the removal check reads it: the op, the block it names
// and the type that a retype gives.
type BlockEdit struct {
	Op    string
	Block string
	Type  string
}

// OpenBlockRefusal names the refused call, what it would have done, and the remedy line.
type OpenBlockRefusal struct {
	Call   string
	Effect string
	Remedy string
}

type typedBlock struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	From int    `json:"from"`
	To   int    `json:"to"`
}

type blockAsk struct {
	ID            string  `json:"id"`
	BlockID       *string `json:"block_id"`
	BlockArtifact *struct {
		ID string `json:"id"`
	} `json:"block_artifact"`
	Question string `json:"question"`
	State    string `json:"state"`
}

// RefuseRemovingOpenDecisionBlocks refuses an edit whose delete or retype would remove an ask block
// whose ask is still open, before the edit is sent. path is the Go command, such as "artifact edit".
// It reads nothing when no operation removes a block.
func RefuseRemovingOpenDecisionBlocks(ctx context.Context, x dispatchcli.Exec, path string, doc DecisionDocument, ops []BlockEdit) error {
	var removing []BlockEdit
	for _, op := range ops {
		if op.Block != "" && (op.Op == "delete" || op.Op == "retype" && op.Type != "ask") {
			removing = append(removing, op)
		}
	}
	if len(removing) == 0 {
		return nil
	}
	blocks, err := readBlocks(ctx, x, "read-artifact-blocks", doc.ID, 0)
	if err != nil {
		return err
	}
	removed := map[string]bool{}
	for _, op := range removing {
		target, ok := blockNamed(blocks, op.Block)
		if !ok {
			continue
		}
		for _, block := range blocks {
			if block.Type == "ask" && (block.ID == target.ID || op.Op == "delete" && block.From >= target.From && block.To <= target.To) {
				removed[block.ID] = true
			}
		}
	}
	if len(removed) == 0 {
		return nil
	}
	asks, err := blockAsks(ctx, x, doc, "open")
	if err != nil {
		return err
	}
	var open []blockAsk
	for _, ask := range asks {
		if removed[*ask.BlockID] {
			open = append(open, ask)
		}
	}
	if len(open) == 0 {
		return nil
	}
	what, question := "an ask block whose ask is", "question"
	if len(open) != 1 {
		what, question = strconv.Itoa(len(open))+" ask blocks whose asks are", "questions"
	}
	lines := []string{fmt.Sprintf("dispatch %s was not called: it would remove %s still open, and the human's %s would leave their Inbox unanswered.", path, what, question)}
	for _, ask := range open {
		lines = append(lines, fmt.Sprintf("- %s (block %s, ask %s)", quoted(ask.Question), *ask.BlockID, ask.ID))
	}
	lines = append(lines, "An answered ask block stays in its document (an agent's removal or retype of one is refused 409 ANSWERED_ASK_KEPT); only a resolved one may be removed. "+
		"While an ask is open, reword its block with replace, relocate it with move, or change its question, options, urgency or multiple with dispatch ask update ID if you asked it; each keeps it.")
	return refused(lines)
}

// RefuseOpenDecisionBlocks refuses refusal.Call while an ask block of the document's latest version
// is open, judged by the live asks: an ask that is open, a block that the latest version does not
// hold yet, or a copied block whose ask is not settled. A document with no settled version, or one
// already approved, is never refused.
func RefuseOpenDecisionBlocks(ctx context.Context, x dispatchcli.Exec, doc DecisionDocument, refusal OpenBlockRefusal) error {
	latest := doc.LatestVersion
	if latest < 1 || doc.ApprovalState == "approved" {
		return nil
	}
	live, err := readBlocks(ctx, x, "read-artifact-blocks", doc.ID, 0)
	if err != nil {
		return err
	}
	blocks := askBlocksOf(live)
	if len(blocks) == 0 {
		return nil
	}
	documentAsks, err := blockAsks(ctx, x, doc, "")
	if err != nil {
		return err
	}
	stored, err := readBlocks(ctx, x, "read-artifact-version", doc.ID, latest)
	if err != nil {
		return err
	}
	held := map[string]bool{}
	for _, block := range askBlocksOf(stored) {
		held[block.ID] = true
	}
	asks := map[string]blockAsk{}
	for _, ask := range documentAsks {
		asks[*ask.BlockID] = ask
	}
	var textAsks []documents.TextAsk
	textRead := false
	var open []string
	for _, block := range blocks {
		ask, named := asks[block.ID], "block "+block.ID
		if ask.ID != "" {
			named = fmt.Sprintf("%s (block %s, ask %s)", quoted(ask.Question), block.ID, ask.ID)
		}
		switch {
		case !held[block.ID]:
			open = append(open, fmt.Sprintf("%s, which version %d does not hold yet", named, latest))
		case ask.ID != "":
			if ask.State == "open" {
				open = append(open, named)
			}
		default:
			if !textRead {
				if textAsks, err = readTextAsks(ctx, x, doc.ID); err != nil {
					return err
				}
				textRead = true
			}
			var copies []documents.TextAsk
			for _, copy := range textAsks {
				if copy.BlockID == block.ID {
					copies = append(copies, copy)
				}
			}
			if !settled(copies) {
				open = append(open, openCopy(named, copies))
			}
		}
	}
	if len(open) == 0 {
		return nil
	}
	count := "1 open ask block"
	if len(open) != 1 {
		count = strconv.Itoa(len(open)) + " open ask blocks"
	}
	lines := []string{fmt.Sprintf("%s was not called: %s (version %d) has %s. %s", refusal.Call, doc.Name, latest, count, refusal.Effect)}
	for _, line := range open {
		lines = append(lines, "- "+line)
	}
	return refused(append(lines, refusal.Remedy))
}

func refused(lines []string) error {
	return clikit.Failure(clikit.Problem{Code: OpenAskBlocks, Detail: strings.Join(lines, "\n"), Applied: clikit.AppliedNo})
}

func readBlocks(ctx context.Context, x dispatchcli.Exec, step, id string, version int) ([]typedBlock, error) {
	query := url.Values{"include": {"blocks"}}
	if version > 0 {
		query.Set("version", strconv.Itoa(version))
	}
	var answer struct {
		Blocks []typedBlock `json:"blocks"`
	}
	if _, err := x.Step(ctx, step, dispatchcli.StepInput{Path: map[string]string{"id": id}, Query: query}, &answer); err != nil {
		return nil, err
	}
	return answer.Blocks, nil
}

func readTextAsks(ctx context.Context, x dispatchcli.Exec, id string) ([]documents.TextAsk, error) {
	var answer struct {
		Asks []documents.TextAsk `json:"asks"`
	}
	in := dispatchcli.StepInput{Path: map[string]string{"id": id}, Query: url.Values{"include": {"text"}}}
	if _, err := x.Step(ctx, "read-artifact-text", in, &answer); err != nil {
		return nil, err
	}
	return answer.Asks, nil
}

func blockAsks(ctx context.Context, x dispatchcli.Exec, doc DecisionDocument, state string) ([]blockAsk, error) {
	step, path := "list-issue-ask", map[string]string{"key": doc.Issue}
	if doc.Issue == "" {
		step, path = "list-artifact-ask", map[string]string{"id": doc.ID}
	}
	rows, err := wholelist.Read(ctx, func(ctx context.Context, limit, offset int) (wholelist.Page[blockAsk], error) {
		query := url.Values{"limit": {strconv.Itoa(limit)}}
		if state != "" {
			query.Set("state", state)
		}
		if offset > 0 {
			query.Set("offset", strconv.Itoa(offset))
		}
		var page wholelist.Page[blockAsk]
		_, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path, Query: query}, &page)
		return page, err
	}, func(ask blockAsk) string { return ask.ID }, wholelist.KeptChanging)
	if err != nil {
		return nil, err
	}
	var held []blockAsk
	for _, ask := range rows {
		if ask.BlockID != nil && ask.BlockArtifact != nil && ask.BlockArtifact.ID == doc.ID {
			held = append(held, ask)
		}
	}
	return held, nil
}

func blockNamed(blocks []typedBlock, id string) (typedBlock, bool) {
	for _, block := range blocks {
		if block.ID == id {
			return block, true
		}
	}
	return typedBlock{}, false
}

func askBlocksOf(blocks []typedBlock) []typedBlock {
	var asks []typedBlock
	for _, block := range blocks {
		if block.Type == "ask" {
			asks = append(asks, block)
		}
	}
	return asks
}

func settled(copies []documents.TextAsk) bool {
	for _, copy := range copies {
		if copy.State == "" || copy.State == "open" {
			return false
		}
	}
	return len(copies) > 0
}

var (
	issueDocument   = regexp.MustCompile(`^dispatch://([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)/artifact/([^/@]+)$`)
	projectDocument = regexp.MustCompile(`^dispatch://([A-Z][A-Z0-9]{1,9})/artifact/([^/@]+)$`)
)

func openCopy(named string, copies []documents.TextAsk) string {
	var source, document string
	for _, copy := range copies {
		if source == "" {
			source = copy.CopiedFrom
		}
		if document == "" {
			document = copy.CopiedFromDocument
		}
	}
	if source == "" || document == "" {
		return named + ", whose ask Dispatch has not opened yet"
	}
	ref, where := document+"/ask/"+source, document
	if m := issueDocument.FindStringSubmatch(document); m != nil {
		ref, where = "dispatch://"+m[1]+"/ask/"+source, m[1]+" "+m[2]
	} else if m := projectDocument.FindStringSubmatch(document); m != nil {
		where = m[1] + "/" + m[2]
	}
	return fmt.Sprintf("%s, a copy of ask %s, which is open on %s: answer it there", named, ref, where)
}

func quoted(text string) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(text); err != nil {
		return strconv.Quote(text)
	}
	return strings.TrimSuffix(out.String(), "\n")
}
