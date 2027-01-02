package conversationnodes

import (
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Address is the address of the requirement, check or supersession kind/id.
func Address(kind, id string) string { return "dispatch://" + kind + "/" + id }

// PostAddress is the address of the ask or comment kind/id of issue.
func PostAddress(issue, kind, id string) string { return "dispatch://" + issue + "/" + kind + "/" + id }

func parseNodeAddress(address string) (nodeKey, bool) {
	rest, ok := strings.CutPrefix(address, "dispatch://")
	if !ok {
		return nodeKey{}, false
	}
	kind, id, ok := strings.Cut(rest, "/")
	if !ok || !graphstore.IsConversationKind(kind) || uuid.Validate(id) != nil || strings.ToLower(id) != id {
		return nodeKey{}, false
	}
	return nodeKey{kind: kind, id: id}, true
}

const madeByOp = "op:"

func (b *batch) madeAddress(field, address, kind string) (string, error) {
	number, ok := strings.CutPrefix(address, madeByOp)
	if !ok {
		return address, nil
	}
	n, err := strconv.Atoi(number)
	switch {
	case err != nil || n < 1 || strconv.Itoa(n) != number:
		return "", refuse(apicode.NodeOperationInput,
			"%s names %q: op:N names a node an earlier create of this write made, N its number counting from 1", field, address)
	case n > b.current:
		return "", refuse(apicode.NodeOperationInput,
			"%s names %q, which is this op or a later one: op:N names only a node an earlier create of this write made", field, address)
	case b.ops[n-1].Op != OpCreate:
		return "", refuse(apicode.NodeOperationInput, "%s names %q, but op %d is a %s and makes no node", field, address, n, b.ops[n-1].Op)
	}
	made := b.made[n-1]
	if kind != "" && made.kind != kind {
		return "", refuse(apicode.NodeOperationInput, "%s names %q, the %s op %d made, and takes only a %s", field, address, made.kind, n, kind)
	}
	return Address(made.kind, made.id), nil
}

func (b *batch) parseSource(key nodeKey, address string) (nodeKey, error) {
	if address == "" {
		return nodeKey{}, refuse(apicode.NodeOperationInput, "the %s needs under, the address of its source", key.kind)
	}
	if node, ok := b.treeNode(address); ok {
		return node, nil
	}
	return nodeKey{}, needsSource(key, address)
}

func needsSource(key nodeKey, address string) error {
	return &Refusal{Code: apicode.NodeNeedsSource, Detail: (&graphstore.ConversationLinkError{
		Kind: key.kind, ID: key.id, Link: graphstore.TuplePartOf, ToKind: "address", ToID: address,
	}).Error()}
}

func (b *batch) treeNode(address string) (nodeKey, bool) {
	node, ok := treeNodeOf(b.issue, address)
	return node.asStored(), ok
}

func (n nodeKey) asStored() nodeKey {
	switch n.kind {
	case graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage:
		if uuid.Validate(n.id) == nil {
			n.id = uuid.MustParse(n.id).String()
		}
	}
	return n
}

func treeNodeOf(issue, address string) (nodeKey, bool) {
	if node, ok := parseNodeAddress(address); ok {
		return node, node.kind != graphstore.KindSupersession
	}
	ref, ok := text.ParseRef(address, text.Origins{})
	if !ok || ref.Block != "" || ref.Document != "" {
		return nodeKey{}, false
	}
	kind := graphstore.PostKind(ref.Kind)
	switch kind {
	case graphstore.KindAsk, graphstore.KindComment:
		id, ok := access.CanonicalID(ref.ID)
		return nodeKey{kind: kind, id: id}, ok && ref.IssueKey == issue
	case graphstore.KindConstraint:
	default:
		return nodeKey{}, false
	}
	return nodeKey{kind: kind, id: ref.ID}, true
}
