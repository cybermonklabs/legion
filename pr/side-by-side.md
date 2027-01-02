# Side-by-side runs for project-writes (the plan, not yet run)

The program compares one address at two commits, so a call that moves needs two runs:

1. base = the kit's head, head = the writes' head, `--route` for the four old `/api/v2` addresses and `POST /api/v2/projects/{key}/delivery-rank`. It shows that the old addresses answer, store and publish as before, and that delivery-rank on Huma equals the old decoder.
2. base = the writes' head plus one commit that puts the four new addresses on the `Served` lists of `app/modules.go` (the old decoder then reads them), head = the writes' head, `--route` for the four new addresses. It shows Huma against the old decoder at the new address.

The cases go in a `--steps` file (`testserver.AddTourSteps`): each write twice under one key, and once at the old and once at the new address.
