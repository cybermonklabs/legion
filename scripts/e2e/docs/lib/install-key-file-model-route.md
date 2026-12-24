# lib/install-key-file-model-route.sh

Routes a named OMP profile's model turns straight to a model endpoint, Anthropic's own unless `--base-url` names another, keyed from a local file or from the machine's Google identity:
the key-file alternative to [`lib/install-model-gateway.sh`](./install-model-gateway.md#libinstall-model-gatewaysh)'s Hawk route, for a devbox that has no Hawk gateway at all.
Mirrors the model-route pattern in [`deploy/kubernetes/operator-route/models-key-file.yml`](../../../../deploy/kubernetes/operator-route/models-key-file.yml):
an operator-supplied key, read fresh on every call, never minted and never written into the tree.

```sh
scripts/e2e/lib/install-key-file-model-route.sh --profile <name> --home <dir> --dest <dir> --key-dir <dir> --key-file <file> [--base-url <url>] [--model anthropic/<id>]
scripts/e2e/lib/install-key-file-model-route.sh --profile <name> --home <dir> --dest <dir> --key-dir <dir> --id-token-audience <audience> --base-url <url> [--model anthropic/<id>]
# → <key-dir>/anthropic-key
```

`--key-file` and `--id-token-audience` each name where the key comes from; the script takes exactly one of them, and refuses both or neither.

`--base-url` (default `https://api.anthropic.com`, so a caller that names none gets Anthropic's own endpoint) is the `anthropic` provider's `baseUrl`:
an Anthropic-compatible model gateway (a LiteLLM proxy, say) whose gateway key `--key-file` holds, as [`claude-backend-tmux.sh`](../claude-backend-tmux.md#claude-backend-tmuxsh) passes `LEGION_E2E_MODEL_BASE_URL`.
It must be an `http://` or `https://` URL of letters, digits and `:/._~-` alone, so no user or password, ending in neither a colon nor a slash, refused otherwise ([`lib/model-endpoint.sh`](./model-endpoint.md#libmodel-endpointsh)'s `model_base_url_refusal`).

`--model` (default `anthropic/claude-opus-4-8`) is the one model every role of the profile runs, a model of the `anthropic` provider written `anthropic/<id>`, refused in any other shape, since that provider is the one the profile routes:
the id must be one the endpoint serves, as [`multi-task-release.sh`](../multi-task-release.md#multi-task-releasesh) passes `LEGION_E2E_MODEL` for a gateway whose Claude ids are not Anthropic's.

`--key-file` names a file holding the plaintext key that endpoint takes, alone (one line;
a trailing newline is read past), refused unless it is a regular file only its owner can read (no group or other permission bit)
— checked once, here, before any pane exists, never read beyond that check, so a key a caller rotates mid-run takes effect on the very next call with no restart.

`--id-token-audience` makes the key the Google identity token for that audience, which the metadata server gives the machine's account, for a model gateway that takes that token as its key:
each call runs `curl -fsS --max-time 8 -H 'Metadata-Flavor: Google' 'http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=<audience>&format=full'` and prints the token, which is written to no file.
It needs `--base-url` (refused otherwise), so the token goes only to the gateway named for it, never to Anthropic's own endpoint.
Oh My Pi keeps the token for the process and runs the key command again on a 401, so a session takes a fresh token when the gateway refuses an expired one.

`--dest` and `--key-dir` must be different directories (refused otherwise), and the caller gives them different lifetimes.
`--dest` gets only the call record (`<dest>/anthropic-key.log`, `<dest>/anthropic-key.calls`), which carries no secret and is what a stage proof keeps as evidence after every outcome.
`--key-dir` gets the key command itself (`<key-dir>/anthropic-key`):
with `--key-file`, a plain file read, with `--key-file`'s resolved path baked into it, so anyone holding that script can read the key for as long as `--key-file`'s path still holds one
— the caller must give `--key-dir` a path its own cleanup removes unconditionally, on every exit, not the evidence directory or a workspace a failing run keeps for debugging, the same rule [`lib/install-model-gateway.sh`](./install-model-gateway.md#libinstall-model-gatewaysh)'s `--cache-dir` already follows for its own minted token file.
With `--id-token-audience`, the metadata call with the audience baked into it, which serves only the machine it runs on.
Unlike `hawk-token` there is nothing to mint and no login to lose to a relocked keyring, so there is no cache and no budget:
every call is a file read or one metadata call, `served` or `failed` (there is no `timeout` or `killed` here: a file read waits on nothing, and the metadata call's own `--max-time 8`, under the 10 seconds Oh My Pi gives a key command, ends a stalled call as `failed`).
It appends one tab-separated line per call to `<dest>/anthropic-key.calls`, and to the caller's `MODEL_GATEWAY_CALLS_FILE` when its environment names one, in exactly the record shape [`lib/model-gateway-unserved.sh`](./model-gateway-unserved.md#libmodel-gateway-unservedsh) reads
— the installer's preflight (`--preflight`) is no agent's and is left out, the same rule `hawk-token`'s own key command follows.
The profile's `agent/models.yml` points the `anthropic` provider at `--base-url` with `apiKey` and `X-Api-Key` both `!exec <key-dir>/anthropic-key`, and its `agent/config.yml` pins every model role to `--model` and disables every other provider a pane could reach without the key, the same shape [`lib/install-model-gateway.sh`](./install-model-gateway.md#libinstall-model-gatewaysh) writes, `startup.setupWizard: false` included.

The script creates the profile's two directories, `<dest>` and `<key-dir>`, and removes neither;
the caller does, with its work directory, `<key-dir>` unconditionally and `<dest>` only when it keeps no evidence.
