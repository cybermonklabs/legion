def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,'w').write(s.replace(a,b))
sub('refs/decision_nodes.go',"""	o.blocks.queueBlockRefs(batch)
	return nil
}

type QuestionCitations struct {""","""	o.blocks.queueBlockRefs(batch)
	return nil
}

// Blocks is each block whose question states a tie.
func (o OpenedAskTies) Blocks() []string {
	blocks := map[string]struct{}{}
	for _, pair := range o.blocks.pairs {
		blocks[pair.blockID] = struct{}{}
	}
	return slices.Sorted(maps.Keys(blocks))
}

// QueueStamp gives the ties of block the event that batch appended last.
func (o OpenedAskTies) QueueStamp(batch *store.WriteBatch, block string) {
	pairs := slices.DeleteFunc(slices.Clone(o.blocks.pairs), func(pair blockPair) bool { return pair.blockID != block })
	store.QueueAsOwner(batch, store.OwnerWritesTextReferences, func(batch *store.WriteBatch) {
		queueNamedTextLinksStamp(batch, graphstore.KindArtifact, o.blocks.artifactID, pairs)
	})
}

type QuestionCitations struct {""")
sub('asks/event.go',"""	facts    []*graphstore.Uncaused
	index    writequeue.Step
""","""	facts    []*graphstore.Uncaused
	links    []func(*store.WriteBatch)
	index    writequeue.Step
""")
sub('asks/event.go',"""	e.facts = append(e.facts, facts)
}
""","""	e.facts = append(e.facts, facts)
}

// Stamps adds a step that gives links their event, which is the event that the batch appended last.
func (e *Event) Stamps(links func(*store.WriteBatch)) {
	e.links = append(e.links, links)
}
""")
sub('asks/event.go',"""		graphstore.QueueCaused(b, *facts, graphstore.LatestEvent)
	}
	if e.index != nil {""","""		graphstore.QueueCaused(b, *facts, graphstore.LatestEvent)
	}
	for _, links := range e.links {
		links(b)
	}
	if e.index != nil {""")
sub('docs/ask_blocks.go',"""		opening.Causes(stated[ask])
	}
""","""		opening.Causes(stated[ask])
	}
	for _, block := range ties.Blocks() {
		opening, found := r.openings[r.opened[block]]
		if !found {
			return fmt.Errorf("settlement opened ask %s and appended no ask.opened for it", r.opened[block])
		}
		opening.Stamps(func(b *store.WriteBatch) { ties.QueueStamp(b, block) })
	}
""")
