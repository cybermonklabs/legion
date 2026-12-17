# The base's merge window and review rules

Read it at `skill://legion-pr-state` part 2, when the base requires `merge-window` or you read the base's review rules.
When GitHub refuses one of these reads, what it reads is unknown: tell the architect.

## The merge window

A `merge-window` verdict holds merge or enqueue only when the base requires that check.
An advisory cap or holder title adds no gate.
For a required `merge-window`, select the newest run in this order:

1. Read every page of `repos/<o>/<r>/commits/<headRefOid>/check-runs?check_name=merge-window&filter=all&per_page=100`.
2. Keep runs whose `.app.id` matches a required `merge-window` `integration_id` in the base's `required_status_checks` rules. Without a required App, keep all Apps.
3. Select the greatest check-run id (`max_by(.id)`) across the retained runs from all pages. Read its `status`, `conclusion` and `.output.title`.

## The review rules

The base's review rules are the `pull_request` entries of the rulesets read in part 2: `required_approving_review_count`, `require_code_owner_review`, `require_last_push_approval`, `dismiss_stale_reviews_on_push`, `required_reviewers` and `required_review_thread_resolution`.
For classic protection, read in GraphQL `repository(owner: $owner, name: $repo) { ref(qualifiedName: "refs/heads/<base>") { refUpdateRule { requiredApprovingReviewCount requiresCodeOwnerReviews requiresConversationResolution requiresLinearHistory } } }`.
A `null` `refUpdateRule` means the base has no classic rule.
`requiresLinearHistory` is the classic form of `required_linear_history`, which the architect's merge-method rule reads.
