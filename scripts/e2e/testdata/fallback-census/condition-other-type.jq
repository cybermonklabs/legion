# A `condition` fallback is R2's only for a base push and the synchronize, close and dequeue of a
# pull request: a DispatchIssue that falls back so counts, 5 of 55 with its 2 `needs exclusive`.
include "census"; healthy, facts("./internal/api"; "DispatchIssue"; "shared"; "condition"; 3)
