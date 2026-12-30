# lib/host-records-codex-pod.ts

`podRun` proves the message records of a Codex whose session id its pod gives, in the `handled` schedules `pod-*` of the [relay proof](../host-records-relay.md).
One session id then stands over several Codex threads.
The schedules `new-thread-*` and `turn-interrupted` prove the same cases outside a pod.

The host gets the id in `AGENT_SESSION_OMP_ID`.
The process that serves the threads names itself in `CODEX_ENVOY_POD_REGISTRATION_PID`, as the pod's launcher does: a shell puts its own process id there and then becomes Codex.
Each `pod-*` run has a followed topic and a role, which the agent takes with its own tools.

A run sends each kind of message: to the session, to the topic, to the role, from a person, and a side question.
It then brings each one again, as a new copy at a new sequence and as the same copy once more.
The rows of a message are counted over every thread of the session, archived ones too.
A side question must have been asked once, and Dispatch must hold its one answer.

| Schedule | What happens | What must hold |
| --- | --- | --- |
| `pod-restart-and-kills` | A restart. Two new threads, each after a kill between a message's line and its record. In the third thread, a kill after the line and one after the record, each for a session's message, a person's message and a topic's. Then one more restart | No message shows a second time, in any thread |
| `pod-new-thread` | `/new` in a Codex with its own process, while one message waits, and one more comes to the session, the topic and the role | Each shows once, in the new thread. No message that the older thread showed shows again |
| `pod-new-thread-queued` | `/new`, and before the new thread's first prompt one message each comes to the session, the topic and the role while the older thread is free. One more stands in the older thread's own Codex queue at that prompt | Each shows once, in the older thread, which looks into its queue every 10 seconds |
| `pod-new-thread-interrupted` | Esc ends a turn of the older thread. Then `/new`, and four messages stand in that thread's own Codex queue at the new thread's first prompt: one that waited, and one each to the session, the topic and the role. Codex keeps the older thread loaded for the whole run | Each shows once, in the new thread, since Codex runs nothing by itself in an interrupted thread. Codex has not unloaded the older thread by then |
| `new-thread-interrupted` | One such message **outside a pod,** where the new thread is a session of its own and gets a message too. Then a person resumes the older one. The first turn stays open until the message has come again and 5 seconds have passed | The new session shows its own message once. No thread shows the one that waited before the resume. It still stands in the queue when that first turn may end, and then the older session shows it once |
| `pod-turn-interrupted` | Esc ends a turn. Then a session's message and a person's message come, and nobody types for 60 seconds | Neither shows until the person's next prompt. After it, each shows once |
| `turn-interrupted` | The same **outside a pod** | As above |
| `pod-thread-unloaded` | As `pod-new-thread`, in an app server that serves several threads, where the mail moves once Codex unloads the older thread. Four messages a second come until then | Each shows once, in the new thread. No message that the older thread showed shows again |
| `pod-thread-unloaded-own-process` | As `pod-new-thread`, with the same messages until Codex unloads the older thread. The plugin process of that thread then ends, and the new thread's own one takes over | As above |
| `new-thread-unloaded` | **Outside a pod,** where the new thread is a session of its own: `/new`, and four messages a second to the new session until Codex unloads the older thread | Each shows once, and does not show again |
| `pod-thread-unloaded-queued` | `/new`, and one message each to the session, the topic and the role stands in the older thread's own Codex queue when Codex unloads that thread, before it has looked there. Four messages a second come until the unload, and one to each after it | Each shows once, in the new thread, and the queued ones leave the older thread's queue |
| `pod-thread-unloaded-queued-shared` | The same in an app server that serves several threads, where Esc first ends a turn of the older thread | As above |
| `new-thread-unloaded-queued` | One such message **outside a pod,** while the new session gets messages until the unload and one after it. Then a person resumes the older session | The new session shows each of its own once. No thread shows the one that waited before the resume, and after it the older one shows it once |
| `new-thread-unloaded-shared` | **Outside a pod,** in an app server that serves several threads. Esc ends a turn of the older thread, so a message stays in its queue. Then `/new`, four messages a second to the new session until Codex unloads the older thread, and one after that. Then the driver stops the app server, starts it again and resumes the older session | Each message to the new session shows once, there. The one that waited shows in no thread before the resume. After it, the older one shows it once |
| `pod-thread-deleted` | Codex deletes the older thread, whose messages are recorded, and the session starts again | New mail comes, and no recorded message shows again |
| `pod-thread-archived` | A kill leaves a line without a record, Codex archives that thread, and a new one starts | The message does not show again |
| `pod-thread-unreadable` | A kill leaves a line without a record, and the file of that thread gets the mode 0. Two messages come, and a new thread starts. Later the file can be read again | As the [unanswered records](host-records-unanswered-records.md) require at a start. The older message does not show again |

After each `pod-*` run the session still holds its role and follows its topic, and a message to each shows.

The message that waits at the `/new` waits in the plugin: its `codex queue` process is stopped before it starts, and the messages behind it wait for that process.
So the older thread shows none of them, and the run fails if it does.
Codex tells the plugin of a new thread only at its first prompt.
So the older thread takes a message that comes between `/new` and that prompt, where nothing holds it back.
In the runs with an unload Codex is set to unload a thread that nobody looks at after 5 seconds, and its own log database says when it has.
Codex's own setting is 60 seconds.
`pod-new-thread-interrupted` sets an hour, because an unload frees the queue of a thread too, and would hide a build that takes nothing from an interrupted thread.

An app server that serves several threads gets each `codex queue` message itself, and runs it at once in a loaded thread that is free.
So a message stays in a queue there only after an interrupt.
In a pod, the plugin also gives the mail to the older thread there until Codex unloads it.
Without the interrupt, each message would start a turn in the older thread, and Codex would never unload it while mail comes.

A plugin process joins the copies of a message that it is still waiting for.
So `new-thread-interrupted` brings the message again to a new process, while the first one still stands in the queue.
A build that does not ask about its queue then hands the message over a second time.

Codex itself archives and deletes the threads, by its app server's `thread/archive` and `thread/delete`.
Root reads a file of any mode, so `pod-thread-unreadable` refuses to run as root.
