package asks

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

func ReadAnswer(askID, state string, nodeAnswer []byte) (Ask, error) {
	ask := Ask{ID: askID, State: state}
	node, err := readNodeAnswer(nodeAnswer)
	if err != nil {
		return Ask{}, fmt.Errorf("read ask %s: %w", askID, err)
	}
	node.ApplyTo(&ask)
	return ask, nil
}
