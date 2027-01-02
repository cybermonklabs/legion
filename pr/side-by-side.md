# The side-by-side run for project-writes (prepared, not yet run)

The kit already serves the four `/api/internal` addresses with the old decoder (since #22132), and `POST /api/v2/projects/{key}/delivery-rank` too. So one run compares Huma with the old decoder at each address: base = the kit's head, head = the writes' head. `build/sbs.cmd` with `BASE` and `HEAD_COMMIT`, which holds the subject (a run with `--route` says of itself that it is no record).

The program sends each write twice under one key by itself (`generate.Variants`, "the same Idempotency-Key twice"). A write sent once at the old and once at the new address is a unit test.

# The daemon's bodies

On 2 January at 06:26, `git diff legion-v61.0.0 origin/main -- packages/daemon/internal/dispatch/client.go packages/daemon/internal/dispatch/outage.go` changes `messageBody` alone. So the release and `main` build the same controller, outage and repository requests. Check again against the release that the projects move to.
