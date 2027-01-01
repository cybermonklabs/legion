# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

A run killed outright — `SIGKILL`, a crashed host — runs no trap at all, so the review App's private key stays where it was written until a person removes it or the machine restarts.
An operator whose run died that way removes that run's directory in `/dev/shm` themselves: its name starts with the run's, `legion-e2ecc.` for `claude-backend-tmux.sh`.

A `gh` that mints a token on each call can take more than a minute on a busy machine, so each `gh` call of the libraries may take `gh_seconds`, 120 s in `lib/workflow.sh`.
A caller keeps `lib/workflow.sh`'s `gh_bounded` alone in its command substitution, with any request body in a file and any parse after it returns, so the status `gh_said` reads is `gh`'s own.
