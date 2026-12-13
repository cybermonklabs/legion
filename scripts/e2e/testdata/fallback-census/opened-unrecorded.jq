# PullRequestOpened facts of pull requests the daemon does not record fall back as `unrecorded`,
# R2's own fallback, which the judge leaves out: 38 of 48 here.
include "census"; healthy, facts("./internal/daemon"; "PullRequestOpened"; "shared"; "unrecorded"; 30)
