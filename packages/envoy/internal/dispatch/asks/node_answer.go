package asks

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var ErrNodeAnswerUnreadable = errors.New("the node holds an answer that does not parse")

func IsAnswerKind(kind string) bool {
	switch kind {
	case graphstore.TupleAnswerState, graphstore.TupleAnswer, graphstore.TupleSelected,
		graphstore.TupleAnsweredAt, graphstore.TupleAnswerAct, graphstore.TupleAnsweredBy, graphstore.TupleResolution:
		return true
	}
	return false
}

type NodeFact struct {
	Kind   string `json:"kind"`
	ToKind string `json:"to_kind"`
	ToID   string `json:"to_id"`
}

func readNodeAnswer(encoded []byte) (NodeAnswer, error) {
	if encoded == nil {
		return NodeAnswer{}, nil
	}
	var facts []NodeFact
	if err := json.Unmarshal(encoded, &facts); err != nil {
		return NodeAnswer{}, fmt.Errorf("the node's answer: %w", err)
	}
	node := NodeAnswer{Named: true}
	for _, fact := range facts {
		if err := node.Read(fact.Kind, fact.ToID); err != nil {
			return NodeAnswer{}, err
		}
	}
	return node, nil
}

func ReadAnswer(askID, state string, answer, nodeAnswer []byte) (Ask, error) {
	ask := Ask{ID: askID, State: state}
	if len(answer) > 0 {
		ask.Answer = new(model.AskAnswer)
		if err := json.Unmarshal(answer, ask.Answer); err != nil {
			return Ask{}, fmt.Errorf("decode the answer of ask %s: %w", askID, err)
		}
	}
	node, err := readNodeAnswer(nodeAnswer)
	if err != nil {
		return Ask{}, fmt.Errorf("read ask %s: %w", askID, err)
	}
	node.ApplyTo(&ask)
	return ask, nil
}
