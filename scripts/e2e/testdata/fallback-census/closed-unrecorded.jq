# A close of a pull request the daemon does not record runs exclusive at this head, through its
# scope's LGT03: R2's fallback, left out at a head that does not run the kept facts of R6
# (Verification v34).
include "census"; healthy, facts("./internal/workflow"; "PullRequestClosed"; "shared"; "unrecorded"; 3)
