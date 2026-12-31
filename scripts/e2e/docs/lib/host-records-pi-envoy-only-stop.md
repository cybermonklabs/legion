# lib/host-records-pi-envoy-only-stop.ts

`piEnvoyOnlyStop(scenarios, dir)` stops a turn of Oh My Pi while a person's message still waits in Envoy.
It is `stop/still-in-envoy` of the [relay proof](../host-records-relay.md) and of the [pod proof](../host-records-pod-kind.md).

The scripted model holds a turn, and `holdMail` of the [relay helper](host-records-relay-wire.md) pauses the session's consumers in the stream.
Then a session's message, a comment on an issue and the person's message are sent, each only once Envoy has stored the one before it.
The person's message asks for one tool call, which the scripted model counts.

Before the Stop and three seconds after it:

- No frame of the three has reached the host, and the conversation, the records and the model know none of them.

- Dispatch says neither that the host accepted the person's message nor that it was taken back or did not run, and holds no answer to it.

The Stop must answer `stopped` and name no withdrawn message.
A plugin that names one it never had fails here.

Then the mail goes on.
Each of the three must show once, and the person's message must run its tool call once and end as one line of the conversation.
The same must hold after a kill, a restart and a repeat of each message.

`still-in-envoy.jsonl` holds what each of the four looks found, and `envoy-only-stop.json` the answer to the Stop.
