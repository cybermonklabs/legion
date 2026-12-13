# A PullRequestOpened that falls back through the write fence counts: only `unrecorded` is R2's.
include "census"; healthy, facts("./internal/daemon"; "PullRequestOpened"; "shared"; "fence"; 2)
