# A secret behind the airlock

A deployment can use an airlock to keep the secret value out of the command.
An environment variable for the secret holds a placeholder instead: `agent-secrets-placeholder-` followed by 32 letters and digits.
`agent-secrets --help` lists how the run names those variables.
A shape check sees only the placeholder.
The run's `HTTPS_PROXY` points to the broker's proxy. It substitutes the real value only in calls the secret's proxy rules allow.

## Use the placeholder inside the run

Make each call that uses the secret inside the run's `<command>`.
A cached placeholder does not work in a later run.

## Read the proxy refusal

The proxy's refusal gives the reason.

| Refusal | Action |
|---|---|
| `407`: the grant ended | Request a new grant. |
| `503`: the broker could not read the grant | Try the call again. |
| Any other refusal | Change what the command sent as the refusal says, or report the refusal with the command and its output. Retrying does not fix it. |
