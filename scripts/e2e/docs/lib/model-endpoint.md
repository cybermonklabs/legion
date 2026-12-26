# lib/model-endpoint.sh

The model endpoint a Claude Code backend proof's key file is for, sourced by [`claude-backend-tmux.sh`](../claude-backend-tmux.md#claude-backend-tmuxsh), whose own `note` and `fail` it calls, by [`lib/install-key-file-model-route.sh`](./install-key-file-model-route.md#libinstall-key-file-model-routesh), by [`nats-callout-sessions.sh`](../nats-callout-sessions.md#nats-callout-sessionssh), which also holds Codex's route to its key with `responses_key_preflight`, and by [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh), which checks a Codex session's base URL with `model_base_url_refusal` and holds that route to its key with one turn, `responses_turn_preflight`.
`anthropic_base_url` is Anthropic's own endpoint, the one a run with no `LEGION_E2E_MODEL_BASE_URL` calls.
`model_base_url_refusal URL` prints why `URL` cannot be a model base URL, and nothing when it can:
an `http://` or `https://` URL of letters, digits and `:/._~-` alone (so it carries no user or password, and stays a plain YAML scalar), ending in neither a colon nor a slash.

`model_key_preflight BASE KEY HEADER WHAT` holds the endpoint `BASE` (Anthropic's own when empty) to the key in `KEY`, the run's 0600 copy of the key file `WHAT` names:
`GET /v1/models` with the key must answer 200, or the run fails naming the endpoint and the code.
With `BASE` named it also asks `GET /v1/models` with no key, which must not answer 200 (an endpoint that serves a caller with no key proves nothing about the key;
the code a refusal gave is noted), and `GET /key/info` with the key (a LiteLLM proxy serves key management at its root, not under `/v1`), whose `key_alias` (the proxy's non-secret name for the key, at the top level or under `info`) is noted as `the model key is <alias>`, or that the endpoint names no alias, never failing on it.
Every call sends `anthropic-version: 2023-06-01`;
the key reaches curl in `HEADER`, a 0600 header file removed before it returns (the callers' cleanup removes it too, after a `fail`), never an argv, and neither the key nor a response body is printed.

`responses_key_preflight BASE KEY HEADER WHAT MODEL` holds an OpenAI Responses-compatible endpoint `BASE` (a Codex model provider's `base_url`, its `/v1` included) to the key in `KEY` the same way, sent as a bearer:
`GET /models` with the key must answer 200 and list `MODEL`, and `GET /models` with no key must not answer 200.

`responses_call METHOD URL HEADER BODY OUT` prints the HTTP code `METHOD URL` answered, or `unreachable (curl exited N)` when nothing answered, and writes the answer to `OUT`, a file its caller has made with mode 0600.
It sends the key's header file `HEADER` and, when `BODY` is not empty, `BODY` as JSON; the key reaches curl by file, never an argv.
Its caller reads it in a command substitution, where a `fail` would end that subshell alone, so the caller makes `OUT` first, where a failure to make it stops the run.

`responses_turn_preflight BASE HEADER MODEL DIR` holds an OpenAI Responses-compatible endpoint `BASE`, its `/v1` included, to the key in `HEADER`, a 0600 header file `Authorization: Bearer <key>` its caller wrote, with one turn.
`GET BASE/models` must answer 200 and list `MODEL`; then one non-streaming `POST BASE/responses` of `{"model": MODEL, "input": "Reply with the one word: ready.", "stream": false}` must answer 200 with a result whose `status` is `completed`, whose `error` is null or absent, and whose `output` holds an assistant message with non-empty `output_text`.
Any other answer fails the run, naming the method, the URL, the HTTP status, what the run needed and the file that keeps the answer's body.
Unlike `responses_key_preflight`, it keeps each of its two calls, `models` and `responses`, in `DIR` as evidence: `<call>.request.json` (the method, the URL, the names of the headers it sets and the body, never a header's value), `<call>.status` (the HTTP status, or `unreachable (curl exited N)`) and `<call>.body` (the answer as the endpoint wrote it).
Each body is kept there alone, mode 0600, and never printed, in a failure or in a note, since an endpoint's answer may quote part of the key.
It makes both body files before its first call, outside the command substitution each call runs in, and fails the run, naming the file, when it cannot make one.
`HEADER` is removed before the function returns or fails (the caller's cleanup removes it too), and the note it prints on success names the model and the completed status, never the assistant text or the key.
