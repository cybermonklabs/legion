**Review of `ed48b3d2..4c1ec4f8`: one finding on the App id is open. A second point needs only corrected words.** All of this is from reading the source. I ran nothing.

## 1. Open: in two cases the code does not store the App id when spec v12 says so

The approved sentence is: "The new build writes the id with its first write after GitHub has named the App." On the evidence branch I had noted that `4c1ec4f8` meets it. That was wrong.

**Case A: the configuration has the client id alone.**

- `judge` runs only after the snapshot was loaded. The loader has already asked GitHub for the App by then, and it keeps the id (`cmd/dispatch/merge_bot.go:31-46`, `:71-82`). Without the id, the load fails and nothing is posted.
- `readAppID` then asks `/app` again. If this second call fails, the run is stored with 0, although GitHub has named the App.
- The second call also costs up to 20 seconds before the posts, and one of the pass's 60 reads. A failed call is not remembered, so each repository with a change asks again.

**Case B: any configuration, production too.**

- An older build stored the run, so its `app_id` is 0. A later change of the run lost its answer, so an attempt is unresolved.
- This build reads the run from GitHub and confirms it. The update at `mergewindow/evaluator_state.go:492` writes the verdict without the id.
- If the run needs no new post, the row keeps 0.

**Effect:** small. Each reader counts a 0 as the server's own App. I found no second run and no lost value from it, apart from a pass that uses up its 60 reads.

**Fix I propose, which mostly deletes code:**

- Take the id from `s.Producer.DispatchApp`, which holds the configured id or the one that GitHub named. Then `readAppID`, `namedApp` and the branch after `plan` can go, and `observePublications` can have its old lookup back.
- In the update at `:492`, set `app_id` where it is 0 and GitHub showed the same run.
- Test case B: the id is stored, and nothing is posted to GitHub.

No SQL of the migrations changes, so the results of `store_test` and `advisorystore_test` are not touched.

## 2. Not blocking: "A recovery that is ended posts nothing twice" has an exception

- **Sequence:** the create of a hold loses its answer. The next pass finds the run, and stalls for over a second between its two statements. PostgreSQL ends the transaction. The pass after that cannot read GitHub. `planPosts` holds back only a success for an unread head (`post_plan.go`), so it posts the hold again.
- **Why it does not block:** `v102.0.0` alone posts the hold again as soon as the first read after the lost answer fails, with no stall at all (`evaluator.go:1289` there). This change adds only the case where a stall comes first.
- **Please correct the sentence in the pull request's text.** For example: "The next pass recovers. If it cannot read GitHub, it posts the hold again, as the older build does."

The control on `5419d0b3` answers the finding about the stall: both stall tests fail there and pass here.
