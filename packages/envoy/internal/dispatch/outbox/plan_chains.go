package outbox

// planChains orders each owner's sends. An owner's events are walked in id order, and each
// destination an event has not reached yet goes on its owner's chain for that destination's key -
// unless an earlier event of the owner that is not due has that key unreached or the owner's topic
// family neither reached nor refused for good (below), or an earlier event whose list is incomplete
// may still owe that key (below), in which case the event is held back from it (batchEvent.held).
// Every destination key of every owner is a chain of its own, and a chain's sends reach their
// destination in order (sendChains): one at a time, but for a run of plain publishes, which goes as
// one fast batch the stream stores in order and never past a missing message - the listener
// sends of its intents one at a time too, while up to chainRelayWindow of those intents relay side by
// side, each one's work before and after its send overlapping the sends beside it - so the order
// holds per (owner, destination key): event N+1 of an owner reaches a destination only after every
// earlier unpublished event of that owner bound for it has. A destination that stalls - its send
// failed, its event is waiting out a back-off with that destination unreached, or its copy waits on
// a mention - holds back that destination's later events of that owner, and nothing else unless it
// is the owner's topic family.
//
// A copy that waits on a mention still being sent (sendState waiting) is on its session's chain
// and holds the rest of it back, as a failed send does: nothing else may deliver the comment to
// that session, so a later event let past it would overtake the comment there. Its event settles
// blocked for mentionPendingDelay, so the held events are read again beside it.
//
// A routine send (routineOutboxKey) has a chain of its own beside the deliberate sends to the same
// session, so that routine debt never holds deliberate mail back. The other way, the order still
// holds: a routine send of event N+1 waits for the last send of an earlier event of the owner on
// the deliberate key of its session (chainSend.afterDeliberate), as a send waits for the owner's
// topic send (chainSend.after), and an earlier event that is not due with that key unreached holds
// it back, so a routine copy never reaches a session before the owner's earlier deliberate
// mention or message does.
//
// A role route that counts as reached with nothing to send (roleForward.skip) goes on no chain: a
// due event's is reached at once, and a not-due event's holds nothing back, since nothing of it is
// delivered to anyone. A role route that stays pending (roleForward.err) goes on its key's chain
// like any send, fails when its turn comes, and holds the rest of that chain back.
//
// An event with no owner has no destination and forms no chain; an event that cannot be read has
// none either, and holds nothing back.
func planChains(events []*batchEvent) []*chain {
	type unknownSessions struct {
		named map[string]struct{}
		by    blocker
	}
	var chains []*chain
	byOwner := map[string]map[string]*chain{}
	blocked := map[string]map[string]blocker{}
	unknown := map[string][]unknownSessions{}
	for _, event := range events {
		if event.failure != nil || event.owner == "" {
			continue
		}
		if byOwner[event.owner] == nil {
			byOwner[event.owner] = map[string]*chain{}
			blocked[event.owner] = map[string]blocker{}
		}
		var after *chainSend
		if topic := byOwner[event.owner][ownerTopicKey]; topic != nil {
			after = topic.sends[len(topic.sends)-1]
		}
		for _, dest := range event.destinationsOf {
			if event.delivered.has(dest.subject) {
				continue
			}
			if dest.forward != nil && dest.forward.skip != "" {
				if event.due {
					event.sends = append(event.sends, &chainSend{event: event, dest: dest, state: reached})
				}
				continue
			}
			key := dest.orderKey(event)
			if !event.due {
				if _, ok := blocked[event.owner][key]; !ok {
					blocked[event.owner][key] = blocker{until: event.nextAttempt}
				}
				continue
			}
			deliberate := deliberateDestination(event, dest)
			held := len(event.held)
			if by, ok := blocked[event.owner][key]; ok {
				event.held = append(event.held, by)
			}
			if !deliberate {
				if key != ownerTopicKey {
					if by, ok := blocked[event.owner][ownerTopicKey]; ok {
						event.held = append(event.held, by)
					}
				}
				if deliberateKey, routine := deliberateOutboxKey(key); routine {
					if by, ok := blocked[event.owner][deliberateKey]; ok {
						event.held = append(event.held, by)
					}
				}
				for _, earlier := range unknown[event.owner] {
					if _, ok := earlier.named[key]; !ok {
						event.held = append(event.held, earlier.by)
					}
				}
			}
			if len(event.held) > held {
				continue
			}
			chained := dest.chainKey(event)
			keyed := byOwner[event.owner][chained]
			if keyed == nil {
				keyed = &chain{owner: event.owner}
				byOwner[event.owner][chained] = keyed
				chains = append(chains, keyed)
			}
			send := &chainSend{event: event, dest: dest}
			if key != ownerTopicKey && !deliberate {
				send.after = after
				if deliberateKey, routine := deliberateOutboxKey(key); routine {
					send.afterDeliberate = lastSendBefore(byOwner[event.owner][deliberateKey], event)
				}
			}
			keyed.sends = append(keyed.sends, send)
			event.sends = append(event.sends, send)
		}
		if event.incomplete {
			hold := unknownSessions{named: make(map[string]struct{}, len(event.destinationsOf)+len(event.delivered)), by: blocker{event: event}}
			if !event.due {
				hold.by = blocker{until: event.nextAttempt}
			}
			for _, dest := range event.destinationsOf {
				if event.delivered.has(dest.subject) {
					continue
				}
				hold.named[dest.orderKey(event)] = struct{}{}
			}
			for key := range event.delivered {
				lane := recordedKeyLane(key)
				hold.named[lane] = struct{}{}
				if lane != ownerTopicKey {
					hold.named[routineOutboxKey(lane)] = struct{}{}
				}
			}
			unknown[event.owner] = append(unknown[event.owner], hold)
		}
	}
	return chains
}

// lastSendBefore is the last send of c that is not event's own, nil where c is nil or has none: the
// copies of one event have no order among themselves (blocker).
func lastSendBefore(c *chain, event *batchEvent) *chainSend {
	if c == nil {
		return nil
	}
	for index := len(c.sends) - 1; index >= 0; index-- {
		if send := c.sends[index]; send.event != event {
			return send
		}
	}
	return nil
}
