# lib/host-records-pi-older-build.ts

An extension of Oh My Pi that makes the pinned program one without `flushSyncThenConfirm()`, for the [schedules of such a program](host-records-pi-cannot-tell-saves.md).
Oh My Pi runs the `session_start` handlers in the order in which it loaded the extensions.
So `extensionsBefore` of [`PiHost`](host-records-pi-host.md) loads this one before the plugin, and the function is gone when the plugin looks for it.

It deletes the function from the session manager and from each prototype of it.
`older-build.jsonl` in the session's proof directory has one line for each start, with whether the function was there before and whether it is there after.
It changes nothing else of the program.
So the runs show how the plugin works without the function, and not how a whole older release of Oh My Pi behaves.
