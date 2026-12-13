# Three approvals that owe their issue's slot began exclusive with that reason, and twenty reviews
# began shared: a review may begin exclusive for that reason alone (Verification v34).
include "census"; healthy, started("./internal/daemon"; "PullRequestReview"; "slot_owed"; 3),
  facts("./internal/daemon"; "PullRequestReview"; "shared"; "-"; 20)
