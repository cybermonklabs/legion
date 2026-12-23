# lib/proc-root.ts

A proc root of a test's own processes, for code under test that reads `${proc_root:-/proc}`: a directory holding a link to the real `/proc/<pid>` of each process the test names (`procRootOf`), so that code reads those processes' own files and signals their real pids, and its work is the test's processes rather than the host's.
The walks of every process read it: `procs_naming` (and so `marked_processes`, the sweep and the skill-scenario rig's `run_env_pids`), `listening_holders` and `refuse_leftovers`.
A walk of the host's whole `/proc` held a row to the host's process count; on this devbox at 25,474 entries `refuse_leftovers` alone took 29 s.
A harness shell makes the same root for itself with one `ln -s` an entry, as `lib/unread-proc.test.ts`'s row for an agent's member that outlives its TERM does

The unread-proc tests also set `procfs_root` to replace the files that the helpers read from `/proc`.
Unlike `proc_root`, this also changes reads outside an enumeration, such as `/proc/net/tcp` and a particular PID's `stat`.
The fixtures represent a missing procfs, an exiting task, and a changed start time at one PID.
The last fixture links to the live stat of a test-owned process after the test records the old start time.
The checks that authorize real signals always read the kernel's process records.

`unrealReader(root)` makes an entry at `pid_max + 1`, whose command line is a FIFO, with an empty `environ` file and empty `fd` and `cwd` directories.
It returns the answer to whether a walk read that command line: the writer creates a mark outside the proc root while holding the FIFO open, before writing, so the reader reaches EOF only after the mark exists.
`lib/claude-backend-app-secrets.test.ts` uses it to check that `refuse_leftovers` read the root it was given rather than the host's `/proc`.
