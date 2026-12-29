# lib/host-records-pi-startup.ts

The Oh My Pi start check, called by `PiScenarios` in the [relay proof](../host-records-relay.md) and run by [`host-records-startup.sh`](../host-records-startup.md) where no other host is named.

`waitingMail` resumes one stopped session twice: first with no mail, then with a session's card and a person's message that came while it was down.
Each start ends when the packed plugin is registered and the start prompt is a saved row.
The start with mail may take at most 10 seconds longer, and each message must show once and be answered.
The listener can also send a frame to the stopped process, which nothing answers, so one answered frame of each message is enough.
Oh My Pi holds every extension's message until its `session_start` handlers return, and it ends a handler after 30 seconds, so a plugin that awaited its own message there would exceed that limit.

`start-times.json` in the evidence directory holds both times.
The times include the harness's own start on the machine that runs the check.
