# lib/merge-base.sh

`merge_base_with_main ROOT HEAD WORK` prints the merge base of commit HEAD with `main`, as git reads it from the commits alone.
It fetches `main`'s history and HEAD's without trees or files (`--filter=tree:0`) from ROOT's `origin` into a bare repository of its own, `WORK/merge-base.git`, so the checkout at ROOT stays as it was, shallow or not.
HEAD must be on `origin`.
A failed fetch or merge-base leaves git's words on stderr, prints nothing on stdout and returns git's status.

`fetch_base_commit ROOT SHA` leaves the checkout at ROOT untouched when it already has commit SHA.
Otherwise it fetches SHA from `origin`: `--depth=1` into a shallow checkout, and with its history into a full one, which stays full.
It returns the fetch's status, so each caller prints its own refusal.

[`lib/merge-base.test.ts`](../../lib/merge-base.test.ts) runs it against a local bare repository served as GitHub serves one (`uploadpack.allowFilter`), from a one-commit-deep clone of a branch that left `main` two commits back, and for a head that is `main`'s own commit and one that `origin` does not have.
It runs `fetch_base_commit` for `main`'s tip from that clone, which stays shallow and holds the commit one deep, and from a whole clone of the branch alone, which stays whole and holds the commit's history (INFRA-2257: a depth would make a shared clone shallow for every worktree of it).
