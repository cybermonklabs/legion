# Two Dispatch updates that move their issue out of its tree and three of a labelled issue the
# daemon does not record began exclusive with those reasons, which a DispatchIssue may begin for.
include "census"; healthy, started("./internal/daemon"; "DispatchIssue"; "tree_move"; 2),
  started("./internal/workflow"; "DispatchIssue"; "admission"; 3)
