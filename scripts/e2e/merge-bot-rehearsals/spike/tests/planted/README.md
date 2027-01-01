A rehearsal member adds one of these files here to make `//tests:planted_failure_absent` fail in the tested tree (INFRA-7964 rehearsal 1):

- `tests/planted/<run id>/FAIL` fails on every run, a pull request's own `ci` included (rehearsal 1b).
- `tests/planted/<run id>/fail-on-test-branch` fails on every try of a push to the bot's test branches (`automation/merge-bot/`), and passes on a pull request.
- `tests/planted/<run id>/fail-once` fails on the first try of a push to a test branch, and passes on a rerun of that run and on a pull request.

Main never holds one of these files.
