# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

A run killed outright — `SIGKILL`, a crashed host — runs no trap at all, so the review App's private key stays where it was written until a person removes it or the machine restarts.
An operator whose run died that way removes that run's directory in `/dev/shm` themselves: its name starts with the run's, `legion-e2ecc.` for `claude-backend-tmux.sh`.

A `gh` that mints a token on each call can take more than a minute on a busy machine, so each `gh` call of the libraries may take `gh_seconds`, 120 s in `lib/workflow.sh`.
A caller keeps `lib/workflow.sh`'s `gh_bounded` alone in its command substitution, with any request body in a file and any parse after it returns, so the status `gh_said` reads is `gh`'s own.

## Scripts that source `lib/kind-sandbox.sh`

A signal that comes outside any call of `kind_sandbox_deadline` ends the shell through its `EXIT` trap with no trap of the library's, and each call of that cleanup would then set the call's own trap for its length.
So every script that sources the library and sets no INT or TERM trap of its own sets an empty trap for both signals, so that bash ignores them, as its exit cleanup's second step, after it reads the status.
bash 5.2 can still end such a script before its `EXIT` trap's first line when a second TERM comes outside any call:
with no trap for TERM, the first TERM starts the `EXIT` trap, and bash ends at once on a TERM that comes before the cleanup sets that empty trap (`termsig_sighandler` in bash's `sig.c`).
Measured with bash 5.2.37 on the cleanup of each of the 15 proofs, a second TERM a tenth of a second after the cleanup began lost it in none of 150 runs, against 145 of 150 before pull request #18706.
Two TERMs sent back to back, as `timeout` sends them, lost it in 2 of 150 runs when the first came during a builtin, against 4 of 150 before, and in none of 150 during a call of the library.
A burst of 200 TERMs lost it in 6 of 75 runs during a builtin, against 13 of 75 before, and in none of 75 during a call.
For `hub-file-restart-kind.sh`, before is its cleanup without the empty trap on `lib/kind-sandbox.sh`, whose own trap already ignores a second TERM that comes during a call:
a second TERM lost it in 5 of 5 runs during a builtin, and in none of 5 during a call.
Only a trap of the script's own closes that window.
These proofs accept that loss rather than a body-level trap that would hold a killed proof behind its driver.

Each caller's exit cleanup ignores INT and TERM, so a command of it that hung would keep it from the teardown, or from its end, for good.
So every Docker, kubectl and `sudo` command that an exit cleanup runs, before or after the teardown, runs under `kind_sandbox_deadline`, directly or through `kind_sandbox_capture`, `kind_k_within` or `kind_k_capture`.
No script runs a call of `lib/kind-sandbox.sh` or of `lib/kind-broker.sh` under a deadline in a command substitution, a pipeline or a `( … )` subshell:
each reads `kind_sandbox_captured`, `kind_sandbox_image` and `kind_broker_registration_count` in its own shell after the call.
The one call that runs outside the script's shell is the token loop of `lib/kind-broker.sh`, a background shell of its own that waits for each of its calls the same way.
`kind_sandbox_capture` sets that one variable, `kind_sandbox_captured`, not one its caller names, so the source scan of `lib/start-settings.test.ts` still knows which names each call binds; the caller copies the output before its next capture.
