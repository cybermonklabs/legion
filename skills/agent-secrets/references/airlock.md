# A secret behind the airlock

A deployment can use an airlock to keep the secret value out of the command.
The name holds `agent-secrets-placeholder-` followed by 32 letters and digits.
A shape check sees only the placeholder.
The broker's proxy, named by the run's `HTTPS_PROXY`, substitutes the real value in each call to the secret's service.

## Use the placeholder inside the run

Make every call inside the run's `<command>`.
Tools that cache tokens across runs or call outside the run stop working.

## Read the proxy refusal

The proxy's refusal gives the reason.

| Refusal | Action |
|---|---|
| `407`: the grant ended | Ask again. |
| `503`: the broker could not read the grant | Try the call again. |
| Any other refusal | Change what the command sent as the refusal says, or report the refusal with the command and its output. Retrying does not fix it. |
