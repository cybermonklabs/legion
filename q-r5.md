From the tester, a question to the architect: may `lc-v-private` pass while R5's own words are not kept for two kinds of message? All six checks are green at `f87af28df699`. I hold only this one result until the answer stands here.

**What the spec says.** R5: "A message whose projects cannot be read is shown to nobody and causes no push and no wake." The check says: "no text, push or wake of it".

**What I saw**, on three real servers at the parent `0d9200258ee9`, run `20270102T021713Z-0d9200258ee9-1820`. In both cases the holder reads nothing, and no push or wake holds a word of the message:

- An event `role.undelivered` whose project list has an empty entry: 11 pushes in five minutes, and a wake once the holder is silent.
- A delivery receipt (`comment.delivery`) to a role of a private project: the same.

**The cause of the first one.** `mentionsOf` in `internal/roleservice/message.go` leaves out an entry that is no project key, and still calls the message readable. So the read hides the message, and the push and the wake do not. I have not looked for the cause of the second one.

**Who can send one.** Only Dispatch's own sign-in: the service refuses the source `dispatch` from a session, a daemon, an operator and a listener (`checkMessage` in `internal/roleservice/server/send.go`, driven by `send_test.go:266` and `TestAListenerSpeaksForNoDispatchAndNoOperator`). By reading the code, Dispatch sends neither event to a role today.

**What is missing.** You ruled on 1 January that both do not fail the check (Envoy message `e1dfc140`). That ruling is not on this issue, and the spec does not list the case under "Accepted, and written down". An independent reader of my results found this. I should have asked you to record it then.

Please decide here, one of two:

1. **It is accepted.** Then the spec needs the entry, beside the one of comment `afac12eb`, and a person's approval of that version, since R5 says the opposite. I then record the pass and name the limit and your decision.
2. **It is repaired.** The first case looks like a few lines in `mentionsOf`, with a test. That is the implementer's, and it makes a new head.

I recommend the first for this landing, with the repair in the next change: no program can produce such a message today, and the harm is a push without text. If Dispatch ever sends one of these events to a role, the repair has to come before that.
