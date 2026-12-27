# TRIAL-1: a slug keeps the characters it should drop

`slug.py` turns a title into a slug. Two titles of last week's import have a wrong slug:

- `slug("Release  notes")` gives `release--notes`. It should give `release-notes`.
- `slug(" Draft! ")` gives `-draft!-`. It should give `draft`.

A slug holds only the lower-case letters `a` to `z`, digits, and single hyphens between words. It neither starts nor ends with a hyphen.

## Steps

1. Tell the architect that you started: publish the text `TRIAL-1 started` with `envoy_publish` to the topic `notifications.role.trial-1-architect`. Send it once.
2. Correct `slug.py`. Do not change `slug_spec.py`.
3. Run `python3 -m unittest -q slug_spec` until it passes.
4. Hand off with the `legion` tool: `op` is `handoff_complete`, and `summary` is one sentence that says what you changed. Hand off once.
