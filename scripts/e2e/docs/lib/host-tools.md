# lib/host-tools.sh

The programs a run's children start by name, `bun`, `bunx`, `python3`, `tmux` and their like, by their own paths, for a child whose HOME the run replaces or clears.
A version manager's shim of a program (mise's) finds the program's version through HOME and the directories above its working directory.
So under a HOME of the run's own, or none, it exits 1 ("No version is set for shim") before the program runs.
A caller reads each program here while HOME is still its caller's.
Sourced, never run; it reads nothing of its caller.

- `host_tool NAME`

  prints the path of the program NAME itself: the first NAME on `PATH`, or, where that is a link to `mise`, what that `mise` names for NAME (`mise which NAME`), and where it names nothing, the next NAME on `PATH`.
  It runs the `mise` the link names, so a host whose `PATH` holds a shim but no `mise` is read the same way, and a host without mise runs no mise at all.
  Returned paths are absolute, including programs found through relative entries of `PATH`, so they remain valid after the caller changes its working directory.
  A NAME that holds a `/` names one file, and no `PATH` is walked: where that file is a link to `mise`, the answer is what that `mise` names for the file's base name, since `mise which` refuses a path, and else it is the file itself, by its absolute path, where it is an executable file.
  A shim whose `mise` names nothing then fails too, since no entry of `PATH` follows a file the caller named.
  It fails, naming NAME, where it finds none.
  It is the rule of `hostTool` (`@legion/test-fixtures/host-tools`, [docs/testing/bun-tests.md](../../../../docs/testing/bun-tests.md#bun-tests)), so a stand-in or a wrapper a test puts first on `PATH` is still what runs, and only a shim is replaced:
  `packages/envoy/scripts/dev-stack.test.sh` and `project-secrets-check.test.sh` put a fake `python3` and `bun` there and read what each was given.
  The answer a program reports of its own path (`sys.executable`, `process.execPath`) would pass over such a stand-in.

- `host_tools DEST NAME…`

  links `DEST/NAME` to what `host_tool` names for each NAME and prints DEST, and fails at the first NAME it cannot name.
  A caller puts DEST first on the `PATH` of each child whose HOME it replaces, so the child, and every program it starts by name, runs the program itself: a plugin's hooks and MCP server (`"command": "bun"`), a launcher that runs `exec bun`, the daemon's first `tmux` past its launcher directory.
  A tmux daemon's PATH must still lead with its launcher directory, so there DEST goes right behind it (`legion_path "$state_dir" "$host_bin:$PATH"`, [lib/rig.sh](./rig.md#librigsh)).

[`real_bin_path`](./rig.md#librigsh) links the same kind of directory for the rigs that source `lib/rig.sh`; it asks the `mise` on `PATH` first and refuses a wrapper script, and so needs mise.

`host-tools.test.ts` holds both to a stand-in `mise` and shims of its own: a shim is replaced and never runs, a stand-in first on `PATH` stays, a shim whose `mise` names nothing gives way to the next program, a name with none fails naming it, and a linked program runs under another HOME.
Given a path, `host_tool` answers what a shim's `mise` names for the base name and never runs the shim, answers a program of its own by its absolute path, a relative path included, and fails naming a path to no file or to a shim whose `mise` names nothing.
