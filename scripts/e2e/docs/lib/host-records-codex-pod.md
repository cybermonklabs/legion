# lib/host-records-codex-pod.ts

`podRun` proves the message records of a Codex whose session id its pod gives, in the `handled` schedules `pod-*` of the [relay proof](../host-records-relay.md).
One session id then stands over several Codex threads.

The host gets the id in `AGENT_SESSION_OMP_ID`.
The process that serves the threads names itself in `CODEX_ENVOY_POD_REGISTRATION_PID`, as the pod's launcher does: a shell puts its own process id there and then becomes Codex.
Each run has a followed topic and a role, which the agent takes with its own tools.

A run sends each kind of message: to the session, to the topic, to the role, from a person, and a side question.
It then brings each one again, as a new copy at a new sequence and as the same copy once more.
The rows of a message are counted over every thread of the session, archived ones too.
A side question must have been asked once, and Dispatch must hold its one answer.

| Schedule | What happens | What must hold |
| --- | --- | --- |
| `pod-restart-and-kills` | A restart. Two new threads, each after a kill between a message's line and its record. In the third thread, a kill after the line and one after the record, each for a session's message, a person's message and a topic's. Then one more restart | No message shows a second time, in any thread |
| `pod-new-thread` | `/new` in a Codex with its own process, while one message waits, and one more comes to the session, the topic and the role | Each shows once, in the new thread. No message that the older thread showed shows again |
| `pod-thread-unloaded` | The same in an app server that serves several threads, where the mail moves once Codex unloads the older thread. Four messages a second come until then | As above |
| `pod-thread-unloaded-own-process` | As `pod-new-thread`, with the same messages until Codex unloads the older thread. The plugin process of that thread then ends, and the new thread's own one takes over | As above |
| `pod-thread-deleted` | Codex deletes the older thread, whose messages are recorded, and the session starts again | New mail comes, and no recorded message shows again |
| `pod-thread-archived` | A kill leaves a line without a record, Codex archives that thread, and a new one starts | The message does not show again |
| `pod-thread-unreadable` | A kill leaves a line without a record, and the file of that thread gets the mode 0. Two messages come, and a new thread starts. Later the file can be read again | As the [unanswered records](host-records-unanswered-records.md) require at a start. The older message does not show again |

After each of them the session still holds its role and follows its topic, and a message to each shows.

The message that waits at the `/new` waits in the plugin: its `codex queue` process is stopped before it starts, and the messages behind it wait for that process.
So the older thread shows none of them, and the run fails if it does.
Where the older thread is free, it takes each message that comes before the new thread's first prompt, because Codex tells the plugin of a new thread only there. No run here shows that case.
In the two `pod-thread-unloaded` runs Codex is set to unload a thread that nobody looks at after 5 seconds, and its own log database says when it has.

Codex itself archives and deletes the threads, by its app server's `thread/archive` and `thread/delete`.
Root reads a file of any mode, so `pod-thread-unreadable` refuses to run as root.
