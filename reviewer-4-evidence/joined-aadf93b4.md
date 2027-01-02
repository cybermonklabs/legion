# #20257: reading of the joined commit aadf93b4b0bea2510d5795a79fc3758ed25ca13f

Read by reviewer-4 on 2 January 2027, 10:33Z to 10:50Z, from the source. Nothing was run.
The pull request's head was still 4c1ec4f8. No approval before the head moves and is read
(dispatch://INFRA-10507/comment/90888498-3bc2-487d-bd6a-b6ad5e24059b).

## Result: no open finding in the three steps

1. 2100a4b8, the journal's lock. Two seconds after its transaction began, a write passes a holder that waits for a lock.
   - classid 1128811338 and objid 1380860236 are the key 4848207781444862284.
   - The subtransaction's rollback restores lock_timeout. The success path restores it by hand.
   - confirmPublication, refusePublication and the recovery run on the lease's session. Receipts, reservations and
     the release of an unsent attempt run on the pool.
2. 0eaea3ca, the App id. Four files of mergewindow are the same blobs as in 5b5ab250. Closes cases A and B.
3. aadf93b4, the join with fd42363519. Hand-solved parts read with --remerge-diff. The group's changes in nine
   program files read. Only the baseline, 20270101063132 and 20270101063133 name the tables, the lock or its functions.

## Named, no change asked

Two writes that pass one waiting holder do not take turns with each other. An older build's late receipt and the
new build's recovery of one attempt could deadlock if both are inside their one statement at the same instant.

## Smaller

- order.go lost the reason why the journal's lock comes after the post budget's.
- The Fixed changelog fragment for the App id describes a fault that no release had.

## Still to come

- The repair of recoverLostCreates (decision 81e82a0d-6dd5-471e-9627-0d77458d4bb7): read that commit alone.
- implementer-4's full run of the joined commit, and the lock's tests with controls.
- tester-4's c-values-kept result, the new head, the new description.
