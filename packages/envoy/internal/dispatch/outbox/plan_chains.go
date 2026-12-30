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
// The owner's topic family holds back every key. Each session that follows the owner receives on
// that family beside its own agent subject, and its relay hands it both in stream order, so a later
// event that reached such a session's own subject before an earlier event reached the topic family
// would reach that session first; the outbox cannot know which sessions follow the owner, so an
// earlier event's topic send that has not gone, and that NATS has not refused for good, comes
// before each later send of the owner to any key. An earlier event that is not due, with the topic
// family neither reached nor refused for good, holds the owner's later events back from every key,
// behind its nextAttempt. A topic send of an earlier event that this batch makes is what each
// later send of the owner to another key waits for (chainSend.after): the batch's chains start at
// once, so the later send would otherwise go while the topic send is in flight, and sendChains
// makes it only once the topic send reached the topic family or was refused for good, and holds
// it back, with the rest of its chain, when the topic send failed or was held back itself. A topic
// send NATS refused for good is never sent again, so no later send can overtake it. The hold is
// one-sided: a session key reaches its one session, which takes the owner's events in order from
// the topic family as well, so a session key that stalls holds back that key alone and the owner's
// topic family goes on (TestABackedOffEventHoldsBackOnlyItsDestination,
// TestASessionTakesAnOwnersEventsInOrderThroughAFailedTopicPublish,
// TestASendToASessionIsHeldBackBehindAFailedTopicSendOfItsBatch,
// TestASendToASessionGoesOnPastARefusedTopicSendOfItsBatch). A delivery intent the intent pass
// relays runs on none of these chains, and waits behind the same earlier events by the copy rule
// (relayIntentLane).
//
// The other hold wider than a destination is an event whose recipient read failed
// (batchEvent.incomplete): its list ends at the read, so it may be bound for any session the read
// would name. Every later event of its owner is held back from each session key - an agent
// subject, or a role route's key - that the incomplete event neither names in its list nor already
// reached or had refused (batchEvent.delivered: its published_destinations and its
// refused_destinations), behind a blocker that falls due when the incomplete event is tried again:
// the event itself when it is due, whose back-off or release its outcome carries, and its
// nextAttempt when it is not. A key the list names and the event has not reached chains as any
// other, and a key the event already reached or had refused holds nothing back: such a
// destination counts by the subject it recorded, a published one in its old form (recordedSet), not
// by its key now, so a role route reached names its role topic and not the agent subject of whoever
// holds the role in this batch, a session the failed read may yet name. The owner's topic comes before every read (eventDestinations), so the
// owner's topic family is never held this way, and the two holds add up: a later event is held
// back from a session key by either. So a recipient read that fails holds back, until the retry of
// the event that asked it, its owner's later session copies on the keys that event could still
// owe; and every event, its reads answered or not, holds back the destinations it has neither
// reached nor had refused, and every key while one of them is the owner's topic family.
//
// A copy that waits on a mention still being sent (sendState waiting) is on its session's chain
// and holds the rest of it back, as a failed send does: nothing else may deliver the comment to
// that session, so a later event let past it would overtake the comment there. Its event settles
// blocked for mentionPendingDelay, so the held events are read again beside it. A role route whose
// copy is on the role's kept lane while the role's live holder was not given it (errKeptCopiesAhead)
// waits the same way on that holder's chain, a direct copy of its own event behind it included.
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
		// after is the owner's last topic send of an earlier event: the event's sends to every
		// other key wait for it (chainSend.after). Taken before the event's own sends join the
		// chain, since the copies of one event have no order among themselves.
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
			key := dest.key()
			if !event.due {
				if _, ok := blocked[event.owner][key]; !ok {
					blocked[event.owner][key] = blocker{until: event.nextAttempt}
				}
				continue
			}
			held := len(event.held)
			if by, ok := blocked[event.owner][key]; ok {
				event.held = append(event.held, by)
			}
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
			if key != ownerTopicKey {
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
				hold.named[dest.key()] = struct{}{}
			}
			for key := range event.delivered {
				hold.named[recordedKeyLane(key)] = struct{}{}
			}
			unknown[event.owner] = append(unknown[event.owner], hold)
		}
	}
	return chains
}
