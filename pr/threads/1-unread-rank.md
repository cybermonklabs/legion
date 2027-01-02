Fixed in @@HEAD@@. One order is in force at a time, and only a newer one takes its place, in one transaction.

- An issue whose rank Dispatch left unread no longer stops the line. `record.StartOrder` puts it behind the nearest earlier issue of the order in force that is still in the list, or first if there is none. Without a place in that order, it goes last. Every other issue goes by the ranks of the answer.
- An answer that gives neither an order nor ranks, a 5xx, a closed connection or a missing route leaves the order in force. `legion state` says why there is no newer one.

`TestAFreedSlotIsGivenWhateverDispatchAnswersOfTheOrder` frees a slot under seven answers and checks which issue takes it. It fails when such a read takes the order out of force.
