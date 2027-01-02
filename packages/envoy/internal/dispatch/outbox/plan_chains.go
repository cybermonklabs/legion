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
// A failed or backed-off owner topic holds ordinary sends of later events because sessions
// may follow that topic and receive both copies. When the topic is due, chainSend.after makes
// ordinary sends wait for the earlier topic's acknowledgement. Deliberate sends keep order
// on their own destination key. Routine and deliberate copies on a session subject have
// different keys, including role and intent routes to the same session. The publisher records
// pending debt using the same class. The separate intent pass uses this rule (relayIntentLane).
//
// An incomplete recipient read also holds later ordinary copies for sessions the event has
// neither named nor reached. The retry still discovers and sends those recipients. An explicit
// destination already discovered by an incomplete event keeps its own chain regardless of that
// retry. A destination already reached or refused counts by its recorded subject (recordedSet).
// A completed role forward records the role topic. A later session copy may still be held if
// the failed read could name that session directly.
//
// A copy that waits on a mention still being sent (sendState waiting) is on its session's chain
// and holds the rest of it back, as a failed send does: nothing else may deliver the comment to
// that session, so a later event let past it would overtake the comment there. Its event settles
// blocked for mentionPendingDelay, so the held events are read again beside it.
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
		// Take the owner's last topic send before this event joins the chain. The ordinary
		// copies of this event wait on earlier events, with no order among its own copies.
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
				for _, earlier := range unknown[event.owner] {
					if _, ok := earlier.named[key]; !ok {
						event.held = append(event.held, earlier.by)
					}
				}
			}
			if len(event.held) > held {
				continue
			}
			keyed := byOwner[event.owner][key]
			if keyed == nil {
				keyed = &chain{owner: event.owner}
				byOwner[event.owner][key] = keyed
				chains = append(chains, keyed)
			}
			send := &chainSend{event: event, dest: dest}
			if key != ownerTopicKey && !deliberate {
				send.after = after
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
				hold.named[recordedKeyLane(key)] = struct{}{}
			}
			unknown[event.owner] = append(unknown[event.owner], hold)
		}
	}
	return chains
}
