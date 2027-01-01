package graphstore

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AppendSourceLocks adds the complete split write, including retractions and generated run facts.
// The caller acquires the combined inputs before its transaction's earliest graph or item write.
func (write Uncaused) AppendSourceLocks(inputs *store.GraphSourceLockInputs, run string) error {
	inputs.Append(write.SourceLocks)
	return appendSourceLocks(inputs, write.Nodes, len(write.Tuples), func(index int) Tuple {
		return write.Tuples[index].Tuple
	}, run, write.changes)
}

func appendSourceLocks(inputs *store.GraphSourceLockInputs, nodes []Node, count int, tuple func(int) Tuple, run string, changes []runChange) error {
	for index := range nodes {
		node := &nodes[index]
		project, _, err := scopeColumns(&node.Project, node.Parties)
		if err != nil {
			return fmt.Errorf("lock the sources of node %s/%s: %w", node.Type.Kind(), node.ID, err)
		}
		inputs.NodeKinds = append(inputs.NodeKinds, node.Type.Kind())
		inputs.NodeIDs = append(inputs.NodeIDs, node.ID)
		inputs.NodeProjects = append(inputs.NodeProjects, project)
		appendSourceTuple(inputs, node.Type.Kind(), node.ID, AttributeVisibility, KindValue, node.Visibility)
		appendSourceTuple(inputs, node.Type.Kind(), node.ID, AttributeState, KindValue, node.State)
		if node.Project != "" {
			appendSourceTuple(inputs, node.Type.Kind(), node.ID, AttributeProject, KindValue, node.Project)
		} else if len(node.Parties) != 0 {
			appendSourceTuple(inputs, node.Type.Kind(), node.ID, AttributeParties, KindValue, "")
		}
		if run != "" && node.Changed {
			appendSourceTuple(inputs, node.Type.Kind(), node.ID, TupleChangedByRun, KindInteraction, run)
		}
	}
	for index := range count {
		held := tuple(index)
		appendSourceTuple(inputs, held.FromKind, held.FromID, held.Name(), held.ToKind, held.ToID)
		if run != "" && held.Changes {
			appendSourceTuple(inputs, held.FromKind, held.FromID, TupleChangedByRun, KindInteraction, run)
		}
	}
	if run != "" {
		for _, changed := range changes {
			appendSourceTuple(inputs, changed.kind, changed.id, TupleChangedByRun, KindInteraction, run)
		}
	}
	return nil
}

func appendSourceTuple(inputs *store.GraphSourceLockInputs, fromKind, fromID, kind, toKind, toID string) {
	inputs.TupleFromKinds = append(inputs.TupleFromKinds, fromKind)
	inputs.TupleFromIDs = append(inputs.TupleFromIDs, fromID)
	inputs.TupleKinds = append(inputs.TupleKinds, kind)
	inputs.TupleToKinds = append(inputs.TupleToKinds, toKind)
	inputs.TupleToIDs = append(inputs.TupleToIDs, toID)
}

func queueSourceLocks(b *store.WriteBatch, nodes []Node, count int, tuple func(int) Tuple, changes []runChange, extra store.GraphSourceLockInputs) bool {
	var inputs store.GraphSourceLockInputs
	inputs.Append(extra)
	if err := appendSourceLocks(&inputs, nodes, count, tuple, b.Run(), changes); err != nil {
		queueRefusal(b, err)
		return false
	}
	if len(inputs.NodeKinds)+len(inputs.TupleFromKinds)+len(inputs.RefFromKinds)+len(inputs.DocumentIDs)+
		len(inputs.AskIDs)+len(inputs.CommentIDs)+len(inputs.MessageIDs) != 0 {
		store.QueueGraphSourceLocks(b, inputs)
	}
	return true
}
