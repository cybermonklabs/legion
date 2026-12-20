# lib/host-tools.sh

The programs a run's children start by name, `bun`, `bunx`, `python3`, `tmux` and their like, by their own paths, for a child whose HOME the run replaces or clears.
A version manager's shim of a program (mise's) finds the program's version through HOME and the directories above its working directory.
So under a HOME of the run's own, or none, it exits 1 ("No version is set for shim") before the program runs.
A caller reads each program here while HOME is still its caller's.
Sourced, never run; it reads nothing of its caller.

- `host_tool NAME [DIR]`

  prints the path of the program NAME itself, and fails naming NAME where it finds none.
  It reads, in order, each file the shell would run for NAME (`type -ap`): each NAME on `PATH`, or, for a NAME that holds a `/`, the one file it names and no `PATH` at all.
  It passes over a file in DIR or a directory below it.
  A file that is a link to `mise` is a shim, which gives way to what that `mise` names for the file's base name (`mise which`, which refuses a path), or, where that is nothing, to the next file.
  Any other file is the answer, so a stand-in or a wrapper a test puts first on `PATH` is still what runs, and only a shim is replaced:
  `packages/envoy/scripts/dev-stack.test.sh` and `project-secrets-check.test.sh` put a fake `python3` and `bun` there and read what each was given.
  The answer a program reports of its own path (`sys.executable`, `process.execPath`) would pass over such a stand-in.
  It runs the `mise` the link names, so a host whose `PATH` holds a shim but no `mise` is read the same way, and a host without mise runs no mise at all.
  A file is answered by the physical path of its directory, as the kernel walks a `link/..` in a `PATH` entry, and its own last component, not what a link there names:
  the answer holds after the caller changes its working directory, a shim stays a link to `mise`, and `bunx`, a link to `bun`, still runs as `bunx`.
  This is the rule of `hostTool` (`@legion/test-fixtures/host-tools`, [docs/testing/bun-tests.md](../../../../docs/testing/bun-tests.md#bun-tests)), except that `hostTool` folds a `..` in a `PATH` entry by its text, so for an entry such as `<dir>/link/../bin` it can name a file the shell does not run.

- `host_tools DEST NAME…`

  links `DEST/NAME` to what `host_tool NAME DEST` names for each NAME and prints DEST, and fails at the first NAME it cannot name.
  Passing over DEST keeps a second call, made while DEST leads `PATH`, from linking a name to its own link.
  Where `DEST/NAME` is a directory, it fails naming it and links nothing inside it.
  A caller puts DEST first on the `PATH` of each child whose HOME it replaces, so the child, and every program it starts by name, runs the program itself: a plugin's hooks and MCP server (`"command": "bun"`), a launcher that runs `exec bun`, the daemon's first `tmux` past its launcher directory.
  A tmux daemon's PATH must still lead with its launcher directory, so there DEST goes right behind it (`legion_path "$state_dir" "$host_bin:$PATH"`, [lib/rig.sh](./rig.md#librigsh)).

[`real_bin_path`](./rig.md#librigsh) links a directory of the same kind by another rule: it asks the `mise` on `PATH` first, and so needs mise, and where mise pins no NAME it takes the first NAME on `PATH` that is the program itself, past every script and mise shim, a test's stand-in script among them.
A caller that must reach past a host's wrapper scripts, as the daemon's boot refuses a `gh` that is a script, takes `real_bin_path`; a caller that keeps a stand-in a test puts first on `PATH`, and runs no mise on a host without one, takes `host_tools`.

`host-tools.test.ts` holds both to a stand-in `mise`, and shims and programs of its own: each name a row resolves is a program the row makes.
A shim is replaced and never runs, a stand-in first on `PATH` stays, a shim whose `mise` names nothing gives way to the next program, a name with none fails naming it, and a linked program runs under another HOME.
A `PATH` entry `<dir>/link/../bin`, with a program of that name under both the textual and the physical parent, gives the physical one, the one the shell runs.
Given a path, `host_tool` answers what a shim's `mise` names for the base name and never runs the shim, answers a program of its own by its absolute path, a relative path included, and fails naming a path to no file or to a shim whose `mise` names nothing.
A second `host_tools` into a DEST that leads `PATH` links each name to the program and not to its own link, and a directory in the place of `DEST/NAME` fails naming it.
