s=open('pr-later.v7.md').read()
def r(o,n):
    global s
    assert s.count(o)==1,(s.count(o),o[:110]); s=s.replace(o,n)
r('''- Several saves can share one event. An event is stored only if its revision is above the last published one. The keys do not decide, because an order can go away and come back.
- A save that cannot move the order, such as a step from in progress to testing or a new priority, raises no revision and sends no event. A project whose order''','''- Several saves can share one event. An event is stored only if the rows that asked for it still wait, and if its revision is above the last published one. The keys do not decide, because an order can go away and come back.
- The publisher looks at the waiting rows at each commit's notice and every 5 s besides, so a lost notice does not hold an order back. It ends the read of an order after 5 s and tries again after 1 s, so a read that hangs does not silence its project.
- A save that cannot move the order, such as a step from in progress to testing or a new priority, raises no revision and sends no event. The same holds for a list of blockers that the issue already has. A new parent always sends an event, and so does a place on the board that gives the issue another rank, also where the order stays as it was. A project whose order''')
r('''- `GET /api/v2/projects/{key}/rank-order` still gives the order at the moment of the read.
''','''- **A switch of a project's visibility (#22141)** still tells each project that is linked to it to read its issues and its order again. `delivery_rank_order_wakes` holds three kinds of row since then, and the publisher does all of them. In one turn of a project it first finds the linked projects of a switch, then sends the event of an owed reread, then reads and sends the order. An order that was read before a reread is not sent after it: the daemon would take it, and nothing later would correct it. So an order is stored only if its revision is above the last order's and not below the last reread's.
- `GET /api/v2/projects/{key}/rank-order` still gives the order at the moment of the read.
''')
r('''**Not proven:**
''','''**Limits:**
- No event comes while NATS cannot be reached, because no process has the publisher hold then. The rows wait, and the next holder publishes them.
- The publisher works on at most four projects at once.
- While a server of the version before this one still runs, it can take a project's rows and send nothing, where the order is the one of the last event. The newest event is right then, but it names an older revision.

**Not proven:**
''')
r('''  Nothing tests this, because no writer can reach the state. `a68a72a165` guards it instead: the write compares the two reads, and where a project was not locked it ends in `WRITE_CONFLICT` (503, `Retry-After: 1`) with nothing stored, as when its locks keep changing. Dispatch does not repeat such a write itself; its caller sends it again.
''','''  One race is left: another write can commit a blocker link between the opening's lock and the second read, and so add a project that the opening did not lock. The write is taken then: it stages that project too and writes a warning to the log. This is safe, because the commit raises that project's revision in the same transaction, and the publisher reads the order after it. No test holds this.
''')
r('''- `TestTheOrderOfAProjectWaitsForItsRevisionWithoutTheProject` is gone: the publisher no longer locks the project's revision.
''','''- `TestTheOrderOfAProjectWaitsForItsRevisionWithoutTheProject` is now `TestTheOrderOfAProjectWaitsForTheProjectsRowWithoutTheProject`: the publisher no longer locks the project's revision, and it waits for the row in `projects` without the project's lock.
- `TestACreateDoesNotDeadlockWithABoardMoveThatPublishesItsProjectsOrder` is gone: a board move stores no event of the order any more, so that circle of locks cannot form. `TestRankWritersCoexistWithBothOwnerLockOrders` holds the locks that a create and a board move still share.
- `TestNoWriteMovesTheOrderAtTheSameRevision…` is the inventory of the writes that can move an order: each listed write, and 50 writes drawn from the fixed seed 10403, with planned delivery off and on. INVENTORY_RED
- New, each red without the rule that it names: `TestALateOrderIsNotPublishedOnceAnEarlierServerTookItsRows`, `TestAnOrderWhoseNoticeWasLostIsPublishedAtTheNextLook`, `TestAReadOfAnOrderThatNeverReturnsEndsAndIsTriedAgain`, `TestAnOrderReadBeforeARereadIsNotPublishedAfterIt`, `TestAStateWriteStagesOnlyForItsStepsThatMoveAnOrder`, `TestAWriteThatFeedsTwoControllersTakesTheirProjectsInTheOrderOfTheKeys`, and six rows of `TestAWriteStagesOnlyAProjectWhoseOrderHoldsAnIssueThatItAffects`.
- `TestAProjectWhoseRereadIsBeingTakenIsOwedAnotherByASwitch` is new beside the tests of #22141, because up to four projects now run at once. Those tests keep what they assert; only the function that starts the publisher has another name.
''')
r('The publisher compares revisions, so an order of the old server and one of the new server do not go backwards.','The publisher compares revisions, and it stores nothing where the old server took the rows, so the newest event never names an order that is gone.')
open('pr-later.v8.md','w').write(s)
