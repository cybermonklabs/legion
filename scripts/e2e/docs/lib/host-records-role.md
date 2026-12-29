# lib/host-records-role.ts

`claimedRole` has the agent claim a new role with its own tool, and gives the way to send to it and to wait for its holder.
`roleMessage` sends messages to such a role and never to the session.
They go through the listener's publish route, as a session's do: the stream captures no role topic.
One arrives while the session runs, one while its host is stopped, and one after the restart.
Each shows exactly once, and the session holds its role again after the restart.
The caller gives the way its host resumes and the way its rows are counted.
