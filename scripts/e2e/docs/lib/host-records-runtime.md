# lib/host-records-runtime.ts

Shared process, wait, socket and evidence utilities for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
The caller supplies isolated paths, command environments and operation names; these utilities do not select schedules or report proof passes.

`driverAddress` gives the one address that the driver's own servers listen on: loopback for a local run, and `HOST_RECORDS_ADVERTISE_HOST` for a pod run.
It refuses a pod run where that is missing, no IPv4 address or `0.0.0.0`, because whoever reaches the scratch Dispatch can write as a person.

`jsonl` reads complete newline-terminated JSON rows, `present` treats only a missing file as empty, and `record` appends JSONL evidence.
Only the owner can read a file that `record` makes, because a launcher's frames hold the run's agent token.
`hostRecords` reads a record file as the hosts do: a line that repeats a record's `id` is the same record, written again after a save that was not confirmed.
`jsonlFile` yields the complete rows of a file one at a time, and `writeJsonlFile` streams rows to a file, for evidence that is too large to hold in memory.
`eligible`, `rowText` and `matching` count Claude conversation rows without accepting sidechains, summaries or tool results as user input.
A message that comes to a busy terminal is a note of the plugin, and it counts.
`isPluginNote` knows both forms of such a note: a row with `isMeta` and the plugin's name, and from Claude Code 2.1.326 on an attachment of the kind `plugin_note`.
`heldNotes` gives the words of each note that Claude Code still keeps back for the agent's next request, so that no schedule takes them for shown.
`inputUuid` is the id of the input that a row holds, because a prompt that entered a running turn keeps its own id beside the row's.
The prompt that quotes such a note, because the agent has not read it, shows no message of its own and does not count; `quotesNotes` knows it by its words.
`withoutMarks` zeroes the marks on a card's line at the same length, so that only a record can hide a copy, and fails where a mark has a form that it does not know.
`aged` moves the times of one conversation line or record into the past at the same length.
`agedRows` and `agedRecords` do so for one message: each conversation line that holds its words, and each record that names it or one of those lines, whose digests change with them.
A person's Retry is judged by the time of the conversation line, so a schedule must age both.
`sideBySide` runs several works, with a limit on how many at a time, and fails with each failure among them.
`saveFinal` saves the evidence of each running host at the end of a schedule, and `endHost` also ends the host.
After a failed schedule a save that fails too is printed and not thrown, so that the first failure stays the reported one.
`cleanEnvironment` retains PATH, locale, HOME and selected build caches, then applies explicit additions rather than copying the caller's entire environment.

`until(what, read, ms = 60000, observe?)` polls every 50 ms until a read returns something other than `undefined`.
Its deadline also bounds an async read that does not return, using the time remaining in the enclosing wait.
`bounded(operation, promise, ms, observe?)` bounds one promise without cancelling its underlying work; the caller must stop anything still running.
Both throw `DeadlineError` with the operation, limit and last observation and print the expiry diagnostic.
An observer failure is retained as unreadable diagnostic state rather than replacing the deadline error.

`command(argv, cwd?, env?, ms = 900000)` starts a detached command and captures both streams through process close.
A timeout reports the PID, exit state and last 1,000 characters of each stream, then stops and kills its process group and descendants.
Captured process identities must end within 20 seconds.
Child settlement waits five seconds, destroys held streams and unreferences the child if necessary, then waits another five seconds.
Cleanup failures remain attached to the deadline diagnostic; a nonzero command exit throws with stderr.
A command that ends before it has read its input is judged by its exit status alone.
`commandToFile(argv, destination, env?, ms = 900000)` streams a command's stdout to a file under the same deadline and cleanup rules.

`Process` logs argv and both streams in its evidence directory and exposes complete JSON stdout rows.
`observed()` returns bounded output diagnostics, `settle()` applies the child-close bounds, and `kill()` records the captured process tree before killing and settling it.
Long-lived processes have no automatic lifetime deadline; their caller owns shutdown.
`socketCall` bounds a matching socket answer to 30 seconds and always destroys the socket.
`Rpc.call` bounds launcher replies to 90 seconds, records both directions and includes the last frame and evidence path on timeout.
A closed launcher socket rejects pending calls instead of leaving them waiting for their deadlines.
