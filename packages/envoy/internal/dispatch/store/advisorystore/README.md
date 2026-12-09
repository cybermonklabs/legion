# Dispatch advisory locks

`Order` in `order.go` publishes the lock classes in the order below.
Each registry row appears once, along with the created classes from `recorder.go`.
The graph checks recorded acquisitions against this order, except for the exempt edges of `KnownCycles`.
A ` (created)` class marks a key created by the transaction, which no other transaction can hold yet.
The `owner-lock-gate` row remains for in-flight `owner_lock` bodies from the previous release.

<!-- advisory lock order -->
- `lens-kind`

- `project-issue-dependencies`

- `deployment-issue-dependencies`

- `person-marks`

- `machine-login-approvals`

- `access-group-name`

- `group-owner`

- `project-artifacts`

- `agent-artifacts`

- `pull-request-link-read`

- `owner-lock-gate`

- `owner-lock/artifact`

- `owner-lock/issue`

- `owner-lock/project`

- `spec-terms`

- `conditional-edit-queue`

- `project-copies`

- `decision-step`

- `decision-restore`

- `document-room`

- `document-room (created)`

- `issue-rank`

- `owner-lock/issue (created)`

- `owner-lock/artifact (created)`

- `priority-rank`

- `slack-channels`

- `session-owner`

- `test-hook`

- `dashboard-assets`

- `deploy-program`

- `delivery-session-groups`

- `delivery-change-log`

- `legion-observations`

- `search-items`

- `merge-window-post-budget`

- `search-coverage-counts`

- `files-backfill`

- `duty-lease`

- `process-registry`

- `build-announce`

- `repo-rename`

- `priority-members`

- `migration`
<!-- end of advisory lock order -->

`TestTheStoreNoteStatesThePublishedOrder` reads this README and compares every class, in order, with `Order`.
`TestTheOrderPlacesEveryRowOnce` checks that `Order` contains each registry row and each expected created class exactly once.
`.github/scripts/dispatch-lock-order.sh` records the concurrent write tests' lock acquisitions, then runs the registry tests against those records.
