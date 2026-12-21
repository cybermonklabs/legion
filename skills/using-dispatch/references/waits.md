# Keep waits visible

A wait on a person's answer or approval needs an open ask.
Check your open asks before reporting that wait.
A question buried in prose, a thread reply or a resolved ask is not an open ask.
Keep an existing open ask current instead of repeating it in a message.
Resolve your ask when it becomes unnecessary, unless the person asked to keep it open.

CI, a runtime and another agent use their own wait protocols, not asks.
A pending broker request already uses the broker's approval protocol.
Do not create a duplicate Dispatch ask for it.

A wait on another issue goes in a `blocked_by` link, which holds the dependent's start until that issue is `done`.
No agent removes a link to end the wait.
For code the work builds on, a branch stacked on the other issue's unmerged branch can replace the link where your deployment's instructions allow it.
Add a link with `dispatch issue blocker add --issue <KEY> --blocked-by <KEY>`, and remove one with `dispatch issue blocker remove`.
Each changes only the links it names and keeps every other link, so read no list first.
To move a wait to another issue, add the new link first, then remove the old one, so the issue always has a blocker.

A wait that only another change's deploy needs, where the same deployment workflows apply both changes, is the one exception: it takes no `blocked_by` link and holds no start, merge or acceptance.
The dependent starts at once and merges when its own work is done.
A wait on any other deploy, such as another project's release or a vendor's deploy of its own service, keeps its usual route.
A data dependency inside the existing credential authority boundary orders the two deploys:

- Keep a reviewed scoped provider or secret-store read with its real preview, missing-value handling and secret marking, one mechanism in preview and update, and only the credential-preview skips the code has now (such as a helper whose preview makes no credential call).
  No publication stack or broader producer-state or key access replaces it.
  A future or unlisted read keeps the same boundary, and a common state store or a plain output grants no access.

- The read checks the actual resource property the dependent needs, never a literal or a code marker.
  While that property is stale, preview still reads it, and only the update refuses it until the producer applies.
  Supply no fake value and no missing-resource fallback.

- A separately reviewed stack reference inside that boundary is permitted, never required.
  Read it with a required getter such as `GetStringOutput`: an absent output is unknown at preview and refused at update.
  The producer exports the resource's actual property, because outputs can change even when an update fails.

- For a new producer read through such a reference, code waits keep their rules.
  The deployment initializes the producer's empty stack, as an authorized identity with its declared secrets provider, before every dependent preview those rules permit, stacked work included.
  That preview has only reviewed reads and no stack write, declares every resource and supplies no fake value.
  Report missing initialization as a defect of the deployment workflow, and add no hold: the red preview is its symptom.

- A real scoped read whose preview fails because the resource is absent keeps the read and its failure.
  Add no unknown value, read skip, omitted resource, broader access, CI waiver, link, park, scheduled wait, merge or acceptance hold, or defect-closure gate.
  Record and investigate the actual program or workflow defect.
  Ordinary CI and merge rules decide the dependent's merge: a preview that turns green once the producer deploys can let it merge, but proves no preview independence and closes no defect.
  Only an authorized repair whose real preview passes while the resource is still absent closes it.
  Research the concrete path before you escalate a design, scope, authority or check choice; a hypothetical case supplies none.

- Two changes of one program need no read where one update orders them: the second builds on the first's code by the rules for code, and Pulumi orders the update by an input, or `dependsOn` where no input shows the order.
  Where the second needs the first applied in an earlier, successful update, report that as a defect of the deployment workflow, and add no hold.

A reported defect's fix is its own delivery: ordinary CI, not the fix, decides the dependent's merge, and the dependent's acceptance does not wait on it.
