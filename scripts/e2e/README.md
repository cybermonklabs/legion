# Live proofs

Each script and shared helper owns one document in [`docs/`](docs/).
A new script or helper gets a document of its own there and adds no entry here, so that two changes which add different proofs touch no common line.
The entries below are the documents this index named when it stopped growing, kept so that a link to an entry's anchor still lands; [`docs/`](docs/) holds every document, these and the ones added since.

## The layout command

`bun scripts/semantic-line-breaks.ts scripts/e2e/README.md $(find scripts/e2e/docs -type f -name '*.md')` checks the layout of this index and of every document, untracked ones among them, and `--write` fixes it.
The older command that [the overview](docs/overview.md) names, `bun scripts/semantic-line-breaks.ts scripts/e2e/README.md`, checks only this index, now that each document is a file of its own.
`bun test scripts/semantic-line-breaks.guides.test.ts` checks the index and every document as well.
`bun test --timeout=60000 scripts/frozen-indexes.test.ts` refuses a new entry here, and checks that every link of the index, and every link of a document that names a file under `scripts/e2e/`, lands.

## [Overview](docs/overview.md)

## [On a GitHub-hosted runner](docs/github-hosted-runner.md)

## [stage1-skeleton.sh](docs/stage1-skeleton.md)

### [How it fails](docs/stage1-skeleton.md#how-it-fails)

### [In CI](docs/stage1-skeleton.md#in-ci)

## [pane-environment-tmux.sh](docs/pane-environment-tmux.md)

## [pane-user-sudo.sh](docs/pane-user-sudo.md)

## [pane-user-hostile.sh](docs/pane-user-hostile.md)

## [leak-guard-image-job.sh](docs/leak-guard-image-job.md)

## [pack-memory-job.sh](docs/pack-memory-job.md)

## [daemon-go-job.sh](docs/daemon-go-job.md)

## [review-clone-refs-job.sh](docs/review-clone-refs-job.md)

## [dispatch-spec-job.sh](docs/dispatch-spec-job.md)

## [repository-cache-burst-job.sh](docs/repository-cache-burst-job.md)

## [claude-backend-tmux.sh](docs/claude-backend-tmux.md)

## [role-profile-tmux.sh](docs/role-profile-tmux.md)

## [dispatch-live-stop.sh](docs/dispatch-live-stop.md)

### [Real Claude browser checks](docs/dispatch-live-stop.md#real-claude-browser-checks)

## [envoy-session-states.sh](docs/envoy-session-states.md)

## [clean-session-stop-tmux.sh](docs/clean-session-stop-tmux.md)

## [dispatch-session-settings.sh](docs/dispatch-session-settings.md)

## [live-conversation.ts](docs/live-conversation.md)

### [Focused Claude Code attachment proof](docs/live-conversation.md#focused-claude-code-attachment-proof)

### [Native file and directory mentions](docs/live-conversation.md#native-file-and-directory-mentions)

### [Claude Code live view Stop](docs/live-conversation.md#claude-code-live-view-stop)

### [Claude Code commands from Dispatch](docs/live-conversation.md#claude-code-commands-from-dispatch)

### [Event rows older than the replay](docs/live-conversation.md#event-rows-older-than-the-replay)

### [A row the runtime copies onto a new branch](docs/live-conversation.md#a-row-the-runtime-copies-onto-a-new-branch)

### [A row's sender from its delivery](docs/live-conversation.md#a-rows-sender-from-its-delivery)

### [The order of a person's Send](docs/live-conversation.md#the-order-of-a-persons-send)

### [Codex rows older than the replay](docs/live-conversation.md#codex-rows-older-than-the-replay)

### [An older Codex host](docs/live-conversation.md#an-older-codex-host)

## [lib/live-conversation-codex.ts](docs/lib/live-conversation-codex.md)

## [lib/live-conversation-sender-origin.ts](docs/lib/live-conversation-sender-origin.md)

## [lib/live-conversation-send-order.ts](docs/lib/live-conversation-send-order.md)

## [multi-repo-acceptance.sh](docs/multi-repo-acceptance.md)

## [burstable-kind.sh](docs/burstable-kind.md)

## [controller-sweep-kind.sh](docs/controller-sweep-kind.md)

## [share-volumes-kind.sh](docs/share-volumes-kind.md)

## [shared-clone-kind.sh](docs/shared-clone-kind.md)

## [shared-review-kind.sh](docs/shared-review-kind.md)

## [sandbox-patch-answers-kind.sh](docs/sandbox-patch-answers-kind.md)

## [gateway-class-kind.sh](docs/gateway-class-kind.md)

## [cache-remake-kind.sh](docs/cache-remake-kind.md)

## [issue-pod-start-kind.sh](docs/issue-pod-start-kind.md)

### [issue-pod-start-small-kind.sh](docs/issue-pod-start-small-kind.md#issue-pod-start-small-kindsh)

## [role-profile-kind.sh](docs/role-profile-kind.md)

## [claude-plugin-layout-kind.sh](docs/claude-plugin-layout-kind.md)

## [automatic-upgrade-kind.sh](docs/automatic-upgrade-kind.md)

## [tar-pin.sh](docs/tar-pin.md)

## [prepush-strace-experiment.sh](docs/prepush-strace-experiment.md)

## [prepush-strace-control.sh](docs/prepush-strace-control.md)

## [dispatch-claimant-delivery.sh](docs/dispatch-claimant-delivery.md)

## [dispatch-served-addresses.sh](docs/dispatch-served-addresses.md)

## [dispatch-openapi-document.sh](docs/dispatch-openapi-document.md)

## [dispatch-two-builds.sh](docs/dispatch-two-builds.md)

## [dispatch-search-two-builds.sh](docs/dispatch-search-two-builds.md)

## [dispatch-historical-search-two-builds.sh](docs/dispatch-historical-search-two-builds.md)

## [dispatch-cosine-retirement-two-releases.sh](docs/dispatch-cosine-retirement-two-releases.md)

## [dispatch-doc-links.sh](docs/dispatch-doc-links.md)

## [dispatch-task-form-rows.sh](docs/dispatch-task-form-rows.md)

## [dispatch-witness-classes.sh](docs/dispatch-witness-classes.md)

## [hnsw-freeze-scenarios.sh](docs/hnsw-freeze-scenarios.md)

## [hnsw-freeze-seed.sh](docs/hnsw-freeze-seed.md)

## [whole-text-input-production.sh](docs/whole-text-input-production.md)

## [version-line-feeds-reads.sh](docs/version-line-feeds-reads.md)

## [leading-mark-reads.sh](docs/leading-mark-reads.md)

## [dispatch-browser-timing/drive.sh](docs/dispatch-browser-timing.md)

## [hook-prompt-two-builds.sh](docs/hook-prompt-two-builds.md)

## [dispatch-github-verified.sh](docs/dispatch-github-verified.md)

## [verification-results.sh](docs/verification-results.md)

## [check-states-publish.sh](docs/check-states-publish.md)

## [check-states.sh](docs/check-states.md)

## [results-many-heads.sh](docs/results-many-heads.md)

## [typed-block-parity.sh](docs/typed-block-parity.md)

## [child-adoption.sh](docs/child-adoption.md)

## [sub-architect.sh](docs/sub-architect.md)

## [retro-after-close.sh](docs/retro-after-close.md)

## [conflict-no-takeover.sh](docs/conflict-no-takeover.md)

## [conflict-accepting.sh and conflict-retro.sh](docs/conflict-accepting.md)

## [conflict-retro.sh](docs/conflict-retro.md)

## [conflict-merger.sh](docs/conflict-merger.md)

## [behind-entry-fence.sh](docs/behind-entry-fence.md)

## [merge-wait-readable.sh](docs/merge-wait-readable.md)

## [phase-entry-converge.sh](docs/phase-entry-converge.md)

## [provider-error-retry.sh](docs/provider-error-retry.md)

## [claim-compaction.sh](docs/claim-compaction.md)

## [role-prompt-rule.sh](docs/role-prompt-rule.md)

## [codegraph-text.sh](docs/codegraph-text.md)

## [late-completion.sh](docs/late-completion.md)

The default runs same-tree panes; explicit server and plugin refs use the separate-process tmux proof.

### [Two-tree build and launch helper](docs/lib/two-tree-completion.md)

### [Required pairing receipts](docs/lib/two-tree-required-pairings.md)

### [Release-owned fixture seed](docs/lib/two-tree-seed.md)

## [completion-rollback.sh](docs/completion-rollback.md)

## [role-holders-real-sessions.sh](docs/role-holders-real-sessions.md)

## [busy-relaunch-delivery.sh](docs/busy-relaunch-delivery.md)

## [live-rig-smoke.sh](docs/live-rig-smoke.md)

## [first-message-receipt.sh](docs/first-message-receipt.md)

## [first-message-reviewer-wait.sh](docs/first-message-reviewer-wait.md)

## [first-message-phase.sh](docs/first-message-phase.md)

## [first-message-pod-kind.sh](docs/first-message-pod-kind.md)

## [first-message-revalidate.sh](docs/first-message-revalidate.md)

## [first-message-scope.sh](docs/first-message-scope.md)

## [first-message-removed.sh](docs/first-message-removed.md)

## [first-message-stopped.sh](docs/first-message-stopped.md)

## [first-message-lifecycle.sh](docs/first-message-lifecycle.md)

## [first-message-suspension.sh](docs/first-message-suspension.md)

## [first-message-completion.sh](docs/first-message-completion.md)

## [first-message-unkept.sh](docs/first-message-unkept.md)

## [first-message-failed-keep.sh](docs/first-message-failed-keep.md)

## [next-change-reasons.sh](docs/next-change-reasons.md)

### [Released-image mode](docs/next-change-reasons.md#released-image-mode)

## [message-refused-rig.sh](docs/message-refused-rig.md)

## [daemon-wait-capture.sh](docs/daemon-wait-capture.md)

## [daemon-wait-fast.sh](docs/daemon-wait-fast.md)

## [daemon-wait-closed.sh](docs/daemon-wait-closed.md)

## [daemon-wait-held.sh](docs/daemon-wait-held.md)

## [daemon-wait-http.sh](docs/daemon-wait-http.md)

## [daemon-wait-health-quiet.sh](docs/daemon-wait-health-quiet.md)

## [daemon-wait-health-witness.sh](docs/daemon-wait-health-witness.md)

## [daemon-wait-span.sh](docs/daemon-wait-span.md)

## [daemon-wait-lost-ready-1.sh](docs/daemon-wait-lost-ready-1.md)

## [daemon-wait-lost-ready-2.sh](docs/daemon-wait-lost-ready-2.md)

## [daemon-wait-lost-ready-3.sh](docs/daemon-wait-lost-ready-3.md)

## [daemon-wait-lost-ready-4.sh](docs/daemon-wait-lost-ready-4.md)

## [daemon-wait-lost-ready-5.sh](docs/daemon-wait-lost-ready-5.md)

## [daemon-wait-lost-ready-5-control.sh](docs/daemon-wait-lost-ready-5-control.md)

## [daemon-wait-lost-ready-6.sh](docs/daemon-wait-lost-ready-6.md)

## [daemon-wait-lost-ready-6-control.sh](docs/daemon-wait-lost-ready-6-control.md)

## [daemon-wait-lost-ready-7.sh](docs/daemon-wait-lost-ready-7.md)

## [daemon-wait-lease-plugin-1.sh](docs/daemon-wait-lease-plugin-1.md)

## [daemon-wait-lease-plugin-2.sh](docs/daemon-wait-lease-plugin-2.md)

## [daemon-wait-control.sh](docs/daemon-wait-control.md)

## [mode-switch.sh](docs/mode-switch.md)

## [handoff-records.sh](docs/handoff-records.md)

## [issue-branch-after-merge.sh](docs/issue-branch-after-merge.md)

## [left-session-claims.sh](docs/left-session-claims.md)

## [register-gate-basis.sh](docs/register-gate-basis.md)

## [register-gate-basis-across-projects.sh](docs/register-gate-basis-across-projects.md)

## [parent-waits.sh](docs/parent-waits.md)

## [held-merge-close.sh](docs/held-merge-close.md)

## [approved-version-news.sh](docs/approved-version-news.md)

### [Part one](docs/approved-version-news.md#part-one)

### [The base and the negative control](docs/approved-version-news.md#the-base-and-the-negative-control)

### [Part two](docs/approved-version-news.md#part-two)

## [dispatch-broker.sh](docs/dispatch-broker.md)

## [broker-boot-recovery.sh](docs/broker-boot-recovery.md)

## [pod-airlock.sh](docs/pod-airlock.md)

## [issue-create-receiver.sh](docs/issue-create-receiver.md)

## [issue-create-clients.sh](docs/issue-create-clients.md)

## [Control patches](docs/control-patches.md)

## [step-records.sh](docs/step-records.md)

## [plan-roles.sh](docs/plan-roles.md)

## [step-records-read.sh](docs/step-records-read.md)

## [plan-ratings.sh](docs/plan-ratings.md)

### [What each check catches](docs/plan-ratings.md#what-each-check-catches)

### [A control to run by hand](docs/plan-ratings.md#a-control-to-run-by-hand)

## [plan-ratings-read.sh](docs/plan-ratings-read.md)

## [plan-guidance.sh](docs/plan-guidance.md)

## [step-models-check.sh](docs/step-models-check.md)

## [review-range.sh](docs/review-range.md)

## [review-head-relaunch.sh](docs/review-head-relaunch.md)

## [owner-steps.sh](docs/owner-steps.md)

## [tasks.sh](docs/tasks.md)

## [task-copies.sh](docs/task-copies.md)

## [plan-task-size.sh](docs/plan-task-size.md)

## [look-names-its-check.sh](docs/look-names-its-check.md)

## [production-check-look-id.sh](docs/production-check-look-id.md)

## [c-server-production-route-p90.py](docs/c-server-production-route-p90.md)

## [owner-steps-client.sh](docs/owner-steps-client.md)

## [delivery-rank.sh](docs/delivery-rank.md)

## [admission-pass-load.sh](docs/admission-pass-load.md)

## [experiment.sh](docs/experiment.md)

## [roles.sh](docs/roles.md)

## [plan-pointer-drive.sh](docs/plan-pointer-drive.md)

## [composed-workflows.sh](docs/composed-workflows.md)

## [envoy-session-delivery.sh](docs/envoy-session-delivery.md)

## [claude-bridge-stop.sh](docs/claude-bridge-stop.md)

### [Negative controls](docs/claude-bridge-stop.md#negative-controls)

## [with-managed-settings.sh](docs/with-managed-settings.md)

## [nats-callout-sessions.sh](docs/nats-callout-sessions.md)

## [forward-count-control.sh](docs/forward-count-control.md)

## [forward-count.sh](docs/forward-count.md)

## [lib/loopback-dsn.py](docs/lib/loopback-dsn.md)

## [lib/loopback-dsn.sh](docs/lib/loopback-dsn.md#libloopback-dsnsh)

## [lib/held-port.py](docs/lib/held-port.md)

## [lib/port-file.sh](docs/lib/port-file.md)

## [lib/report-port.sh](docs/lib/report-port.md)

## [lib/subreaper.sh and lib/subreaper.py](docs/lib/subreaper.md)

## [lib/prepush-strace/](docs/prepush-strace-helpers.md)

## [lib/built-from.sh](docs/lib/built-from.md)

## [lib/dispatch-driver.sh](docs/lib/dispatch-driver.md)

## [lib/witness-closure.ts](docs/lib/witness-closure.md)

## [lib/pack-plugin.sh](docs/lib/pack-plugin.md)

## [lib/install-plugin-profile.sh](docs/lib/install-plugin-profile.md)

### [The natives download](docs/lib/install-plugin-profile.md#the-natives-download)

## [lib/model-gateway-url.sh](docs/lib/model-gateway-url.md)

## [lib/install-model-gateway.sh](docs/lib/install-model-gateway.md)

## [lib/install-key-file-model-route.sh](docs/lib/install-key-file-model-route.md)

## [lib/model-endpoint.sh](docs/lib/model-endpoint.md)

## [lib/codex-host.sh](docs/lib/codex-host.md)

## [lib/model-gateway-unserved.sh](docs/lib/model-gateway-unserved.md)

## [lib/transcript.sh](docs/lib/transcript.md)

## [lib/run-verdict.sh](docs/lib/run-verdict.md)

## [lib/go-tests-passed.sh](docs/lib/go-tests-passed.md)

## [lib/print-log.sh](docs/lib/print-log.md)

## [lib/daemon-go-job-run.sh](docs/daemon-go-job.md)

## [lib/daemon-go-job-checkout.sh](docs/daemon-go-job.md)

## [lib/merge-base.sh](docs/lib/merge-base.md)

## [lib/rig.sh](docs/lib/rig.md)

## [lib/source-scan.ts](docs/lib/source-scan.md)

## [lib/own-group.ts](docs/lib/own-group.md)

## [lib/row-waits.ts](docs/lib/row-waits.md)

## [lib/proc-root.ts](docs/lib/proc-root.md)

## [lib/process-tree.sh](docs/lib/process-tree.md)

## [lib/two-builds.sh](docs/lib/two-builds.md)

## [lib/hnsw-freeze.sh](docs/lib/hnsw-freeze.md)

## [lib/nats-image.sh](docs/lib/nats-image.md)

## [lib/omp-home.sh](docs/lib/omp-home.md)

## [lib/leftovers.sh](docs/lib/leftovers.md)

## [lib/operator-dispatch.sh](docs/lib/operator-dispatch.md)

## [lib/workflow.sh](docs/lib/workflow.md)

## [lib/github-apps.sh](docs/lib/github-apps.md)

## [lib/claude-transcript.sh](docs/lib/claude-transcript.md)

## [lib/kind-broker.sh](docs/lib/kind-broker.md)

## [lib/kind-sandbox.sh](docs/lib/kind-sandbox.md)

## [lib/repository-head.sh](docs/lib/repository-head.md)

## [lib/role-profile-controls.sh](docs/lib/role-profile-controls.md)

## [lib/live-daemon-proof.sh](docs/lib/live-daemon-proof.md)

## [lib/live-rig.sh](docs/lib/live-rig.md)

## [lib/capture-daemon-fetch-errors.py](docs/lib/capture-daemon-fetch-errors.md)

## [lib/daemon-wait-row.sh](docs/lib/daemon-wait-row.md)

## [lib/daemon-wait-mutate.py](docs/lib/daemon-wait-mutate.md)

## [lib/daemon-wait-reading.ts](docs/lib/daemon-wait-reading.md)

## [lib/pane-rig.sh](docs/lib/pane-rig.md)

## [lib/pane-stub.py](docs/lib/pane-stub.md)

## [lib/pane-user-box.sh](docs/lib/pane-user-box.md)

## [lib/pane-user-hostile-reads.py](docs/lib/pane-user-hostile-reads.md)

## [lib/controller-rig.sh](docs/lib/controller-rig.md)

## [lib/h2-settings.ts](docs/lib/h2-settings.md)

## [lib/dispatch-live-events.ts](docs/lib/dispatch-live-events.md)

## [lib/live-socket.ts](docs/lib/live-socket.md)

## [lib/dispatch-results-rig.ts](docs/lib/dispatch-results-rig.md)

## [lib/dispatch-keyed-comment.ts](docs/lib/dispatch-keyed-comment.md)

## [lib/dispatch-thread-pages.ts](docs/lib/dispatch-thread-pages.md)
