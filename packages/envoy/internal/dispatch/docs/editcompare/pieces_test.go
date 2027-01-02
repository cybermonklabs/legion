//go:build testhooks

package editcompare

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type sentRequest struct {
	Op         string `json:"op"`
	BlockCount int    `json:"blockCount"`
	Given      []struct {
		Is string `json:"is"`
	} `json:"given"`
	size int
}

func (r sentRequest) whole() bool {
	return len(r.Given) == r.BlockCount && !slices.ContainsFunc(r.Given, func(given struct {
		Is string `json:"is"`
	}) bool {
		return given.Is != "block"
	})
}

type sentRequests struct {
	wantsWhole bool
	sent       []sentRequest
}

type sentRequestsKey struct{}

type requestCounter struct{ editorcode.Caller }

func (c requestCounter) Call(ctx context.Context, request []byte) (string, error) {
	sent := sentRequest{size: len(request)}
	if err := json.Unmarshal(request, &sent); err != nil {
		return "", err
	}
	counted, counts := ctx.Value(sentRequestsKey{}).(*sentRequests)
	if !counts || sent.Op != "edit document" {
		return c.Caller.Call(ctx, request)
	}
	counted.sent = append(counted.sent, sent)
	if counted.wantsWhole && !sent.whole() {
		return `{"is":"missing","needs":[{"is":"document"}]}`, nil
	}
	return c.Caller.Call(ctx, request)
}

const blocksBehind = 12

func (e edit) withMoreBlocks() (edit, error) {
	tree, err := e.tree()
	if err != nil {
		return e, err
	}
	for index := range blocksBehind {
		more := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: fmt.Sprintf("Filling %d.", index)}}}
		more.SetID(fmt.Sprintf("filling%d", index))
		tree.Children = append(tree.Children, more)
	}
	e.Document, err = pmdoc.NodeJSONForTest(tree)
	return e, err
}

type answeredInPieces struct {
	asked    edit
	accepted bool
	calls    int
	whole    bool
	differs  difference
	err      error
}

func (e edit) inPieces(ctx context.Context, codec doctext.Codec, text textCopy) (made answeredInPieces) {
	if made.asked, made.err = e.withMoreBlocks(); made.err != nil {
		return made
	}
	answers := [2]side{}
	requests := [2]sentRequests{{wantsWhole: true}, {}}
	for index := range answers {
		answers[index].text = text
		answers[index].answer, made.err = made.asked.answeredBy(context.WithValue(ctx, sentRequestsKey{}, &requests[index]), codec)
		if made.err != nil {
			return made
		}
	}
	made.differs = judge(made.asked, answers[0], answers[1])
	made.accepted = answers[1].answer.Refusal == ""
	sent := requests[1].sent
	made.calls, made.whole = len(sent), len(sent) > 0 && sent[len(sent)-1].whole()
	return made
}

func TestAPieceAnswersAsTheWhole(t *testing.T) {
	t.Parallel()
	asked := runOfEnvironment(t)
	if os.Getenv("EDITS_COUNT") == "" {
		asked.count = 100
	}
	second := asked.secondSide(t)
	if second.engine == nil {
		t.Skip("the rules in Go read the whole document")
	}
	asked.kinds = slices.DeleteFunc(asked.shapes(), func(shape string) bool { return !second.rules(operationOf(shape)) })
	texts, codec := editorTexts(t, asked), editorcode.New(requestCounter{second.engine}, pmdoc.ServedSchema)
	results := make([]answeredInPieces, asked.count)
	inParallel(len(results), func(index int) {
		made, err := asked.generated(t.Context(), texts, index)
		if err != nil {
			results[index] = answeredInPieces{asked: made, err: err}
			return
		}
		results[index] = made.inPieces(t.Context(), codec, second.text)
	})
	type counts struct{ edits, accepted, inPieces, inOneCall int }
	counted := map[string]*counts{}
	differing := 0
	for _, made := range results {
		if made.err != nil {
			t.Errorf("%v\n%s", made.err, made.asked.line())
			continue
		}
		for _, change := range made.asked.changes() {
			if counted[change.Op] == nil {
				counted[change.Op] = &counts{}
			}
			by := counted[change.Op]
			by.edits++
			if made.accepted {
				by.accepted++
			}
			if !made.whole {
				by.inPieces++
			}
			if made.calls == 1 {
				by.inOneCall++
			}
		}
		if made.differs.kind != sameAnswer {
			if differing++; differing <= 12 {
				t.Errorf("%s: %s\n%s", made.differs.kind, made.differs.detail, made.asked.line())
			}
		}
	}
	var table strings.Builder
	columns := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(columns, "operation\tchanges\taccepted\twithout the whole document\tin one call")
	for _, operation := range slices.Sorted(maps.Keys(counted)) {
		by := counted[operation]
		_, _ = fmt.Fprintf(columns, "%s\t%d\t%d\t%d\t%d\n", operation, by.edits, by.accepted, by.inPieces, by.inOneCall)
		if asked.count >= 50*len(asked.operations()) && by.inPieces < 20 {
			t.Errorf("%d changes with a %s were answered without the whole document, want at least 20", by.inPieces, operation)
		}
	}
	_ = columns.Flush()
	t.Logf("%d edits of the seed %d, %d of them with another answer from the whole document:\n%s", len(results), asked.seed, differing, table.String())
}
