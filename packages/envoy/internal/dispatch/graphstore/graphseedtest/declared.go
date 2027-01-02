package graphseedtest

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Type is the node type that graphstore declares with kind and supertag.
func Type(kind, supertag string) graphstore.NodeType {
	declared, ok := graphstore.DeclaredType(kind, supertag)
	if !ok {
		panic(fmt.Sprintf("graphstore declares no node type %q of kind %q", supertag, kind))
	}
	return declared
}

// Link is the kind of link that name gives, which graphstore may not declare.
func Link(name string) graphstore.LinkKind { return graphstore.SchemaLink(name) }

// Named is tuple under name, which is an attribute where the tuple states a value and a kind of
// link where it reaches a node.
func Named(name string, tuple graphstore.Tuple) graphstore.Tuple {
	tuple.Kind, tuple.Attribute = graphstore.LinkKind{}, ""
	if tuple.ToKind == graphstore.KindValue {
		tuple.Attribute = name
	} else {
		tuple.Kind = Link(name)
	}
	return tuple
}

// MessageNode is the node of message id in project, or between parties where no project owns it.
func MessageNode(id, project string, parties []string, who model.Actor, at time.Time) graphstore.Node {
	node := graphstore.AskNode(id, project, parties, who, at)
	node.Type = graphstore.TypeMessage
	return node
}
