# GitHub facts

Every GitHub fact Legion acts on comes from one place, and every request Legion makes to GitHub leaves through one place.

- The delivery log holds every webhook delivery GitHub sends, raw and signed, before the listener answers GitHub.

- The facts store folds that log into the current state of each GitHub object, versioned by GitHub's own fields, so a late or repeated delivery cannot move it back.
  Each change it applies is signed and published on the change feed.

- The reconciler fills each gap the store can see, such as a version gap, an object silent past its expected end or a repository whose newest change is ahead of the store, with the fewest GitHub reads the gap needs.
  No timer rescans or rebuilds what the store holds.

- The gateway is the one exit to GitHub for every service and agent:
  one token per installation, immutable answers kept, identical requests merged, calls paced under GitHub's limits, and the budget counted from GitHub's own answers.

Dispatch, the Legion daemons and the listener read facts from the store's API and the change feed.
Agents keep `gh`, which reaches GitHub through the secrets broker's airlock and the gateway.
No reader asks GitHub again whether a fact it was sent is true: the signature says who wrote it.
A fact the store does not hold reads as unread, never as a success.

The deployment's own repository declares where each component runs and its settings.
