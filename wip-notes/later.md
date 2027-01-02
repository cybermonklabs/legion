Smaller points of #22715's approval (review 6588926550), for the issue's next change after #22715 is on main. Not for #22929.
- packages/daemon worker_wait_stop_test.go: restart() has the rig's own method's name and does more; e.g. restartSettled.
- worker_wait_stop_test.go:474: this controller tick is not needed any more, whileTried applies one right after it.
- client.go:51: the field durableCatalogue holds an ETag; durableCatalogueTag says so.

## After #22929 has landed (architect, 2 January)

- The real revert keeps the three files and empties them: `revert.sh <landed commit> <main> <floor's commit>`, then `rv-check.sh`. Only where none of the three has run in production; else repair forward (architect, 12:04Z). Rehearsed: dispatch://INFRA-10505/comment/9d03438a-36d0-466e-9fb1-16b9d1e1db3a.
- Condition for that build: it runs as a server on a database where all three files have run, and on one where only the first has. In each, one person agrees with a decision, takes it back and agrees again, and the decision's read shows it right.
