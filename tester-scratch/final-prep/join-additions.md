# Joined execution additions

Actual joined SHA still pending. These entries amend join-run-list.md before any joined run.

RUN:
- The base outbox's remaining tests once, partitioned against the named c-order, recipient and burst roots, because recipient persistence and event read/record behavior change. Preserve each build tag. No named c-order or burst root runs twice inside the complement.
- TestAnOutboxThatDiesBetweenAckAndMarkPublishesAgainWithoutDuplicates includes main e41676cb's counter wait after takeover, at main0d96bd3e0125782a022e0cae9ad1ede678e35a84 or a descendant.
- Controls c11 and c31: the earlier qualifying control predates the changed connection observer fixture at536e62d8. That fixture correction was tested positively at536, but the two controls did not run there. No carry from a fictitious536 control execution.
- CI wiring, signalled stop and failed-serve stop, via join-missing-small.labels.
- Previous/same release TestTwoBuildsPassMessagesBothWays, including its outbox_events subcase, via join-twobuild.labels. Selecting a subcase does not skip the outer root's post-subcase handover behavior, so do not claim this as an isolated outbox-only run.
- c-import positive whole-tree source scan; unchanged three planted import controls may carry.

No joined result is claimed here. Source/fixture changes need per-check classification at actual SHA; broad module repeats remain excluded unless changed inputs justify them.
