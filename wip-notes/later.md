Smaller points of #22715's approval (review 6588926550), for the issue's next change after #22715 is on main. Not for #22929.
- packages/daemon worker_wait_stop_test.go: restart() has the rig's own method's name and does more; e.g. restartSettled.
- worker_wait_stop_test.go:474: this controller tick is not needed any more, whileTried applies one right after it.
- client.go:51: the field durableCatalogue holds an ETag; durableCatalogueTag says so.

## After #22929 has landed (architect, 2 January)

- The real revert keeps the three files and empties them: `revert.sh <landed commit> <main> <floor's commit>`, then `rv-check.sh`. Only where none of the three has run in production; else repair forward (architect, 12:04Z). Rehearsed: dispatch://INFRA-10505/comment/9d03438a-36d0-466e-9fb1-16b9d1e1db3a.
- Condition for that build: it runs as a server on a database where all three files have run, and on one where only the first has. In each, one person agrees with a decision, takes it back and agrees again, and the decision's read shows it right.

## Next push after cd34b6db1a4e
- `python3 -I $TMPDIR/og/guide-fix.py <root>`: the operator's text on a stopped migration (tester, 13:44Z). Not in cd34b6db1a4e, which stays as the architect handed it out.

## Each join of #22929 from now on
- `bash $TMPDIR/og/check-join.sh` on the working copy before the push. From #22590 on `main`: take `maps.Copy(idle, triggersThatPassOverAnAgreement(t))` out of store/person_nodes_test.go; with #22534 `idle` then holds only "events.events_controller_feed" (a189d90549dfaf5cb2c87e70026e7aa460d538b5). Architect, 13:45Z.

## The last push (architect, 14:01Z and 14:04Z)
- On #22534's new head with the floor (legion-envoy-v107.3.1, 3dcf7b911259ab95b87217c097ade9f32ad3ad36). Prepared without the floor: joined22534d.commit, joined-last.commit. Pins from there. Fragment and backfills.md: v107.3.0 -> v107.3.1. Plus guide-fix.py. Then check-join.sh.
- Full head and tree to: architect, reviewer, tester-2, INFRA-10517's architect and implementer-2, and by envoy_publish to notifications.role.legion-infra-infra-10517-tester, naming which of #22590 and #23015 the tree holds.
