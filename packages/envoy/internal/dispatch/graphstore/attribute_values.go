package graphstore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

var ErrInvalidAttributeValue = errors.New("a node's state or visibility is none of the values it takes")

type InvalidAttributeValueError struct {
	Attribute string
	Value     string
}

func (e *InvalidAttributeValueError) Error() string {
	return fmt.Sprintf("the node %s %q is none of %s", e.Attribute, e.Value, strings.Join(attributeValues(e.Attribute), ", "))
}

func (e *InvalidAttributeValueError) Unwrap() error { return ErrInvalidAttributeValue }

func attributeValues(attribute string) []string {
	switch attribute {
	case AttributeState:
		return nodeStates[:]
	case AttributeVisibility:
		return visibilities[:]
	}
	return nil
}

func CheckAttributeValue(attribute, value string) error {
	values := attributeValues(attribute)
	if values == nil || slices.Contains(values, value) {
		return nil
	}
	return &InvalidAttributeValueError{Attribute: attribute, Value: value}
}

var errClaimOfAValue = errors.New("graphstore: a claim points at a node; a tuple states a value")

func checkBaseValues(nodes []Node, tuples []Tuple, claims []Claim) error {
	for index := range nodes {
		node := &nodes[index]
		if node.Type == (NodeType{}) {
			return fmt.Errorf("the node %s has no declared type", node.ID)
		}
		if err := CheckAttributeValue(AttributeState, node.State); err != nil {
			return err
		}
		if err := CheckAttributeValue(AttributeVisibility, node.Visibility); err != nil {
			return err
		}
		if err := CheckVisibilityAdmitted(node.Type.Kind(), node.ID, node.Visibility); err != nil {
			return err
		}
	}
	for index := range tuples {
		if err := checkTuple(&tuples[index]); err != nil {
			return err
		}
	}
	for index := range claims {
		claim := &claims[index]
		if claim.ToKind == KindValue {
			return fmt.Errorf("%w: %s of %s %s", errClaimOfAValue, claim.Kind, claim.FromKind, claim.FromID)
		}
		if claim.ToID == "" {
			continue
		}
		if err := checkLink(claim.Kind, claim.FromKind, claim.FromID, claim.ToKind, claim.ToID); err != nil {
			return err
		}
	}
	return nil
}

func checkHeldValues(held []UncausedTuple) error {
	for index := range held {
		if err := checkTuple(&held[index].Tuple); err != nil {
			return err
		}
	}
	return nil
}

func checkTuple(tuple *Tuple) error {
	if err := tuple.checkName(); err != nil || tuple.ToKind != KindValue {
		return err
	}
	return CheckAttributeValue(tuple.Attribute, tuple.ToID)
}
