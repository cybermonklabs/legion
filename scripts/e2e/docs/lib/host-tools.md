# lib/host-tools.sh

The programs a run's children start by name, `bun`, `bunx`, `python3`, `tmux` and their like, by their own paths, for a child whose HOME the run replaces or clears.
A version manager's shim of a program (mise's) finds the program's version through HOME and the directories above its working directory.
So under a HOME of the run's own, or none, it exits 1 ("No version is set for shim") before the program runs.
A caller reads each program here while HOME is still its caller's.
Sourced, never run; it reads nothing of its caller.
It runs on GNU and BSD userlands alike, macOS among them: it reads paths with bash's own `type -ap`, `cd -P` and `pwd -P`, `readlink` with no flag and `ln -sfn`, since the scripts of `packages/envoy/scripts` that source it run off Linux too.

- `host_tool NAME [DIR]`

  prints the path of the program NAME itself, and fails naming NAME where it finds none.
  It reads, in order, each file the shell would run for NAME (`type -ap`): each NAME on `PATH`, or, for a NAME that holds a `/`, the one file it names and no `PATH` at all.
  When `PATH` is set but empty, it supplies `.` only to that lookup because `type -ap` can otherwise list no candidate.
  It leaves an unset or nonempty `PATH` unchanged, and never changes its caller's `PATH`.
  It follows each file's links, through at most 40, to the file they end at, and passes over a file whose links end at no file or have a step in DIR or a directory below it; a DIR that does not exist holds no file.
  A file that ends at `mise` is a shim, which gives way to what that `mise` names for the file's base name (`mise which`, which refuses a path), where that ends at a program other than `mise` and passes the same DIR check, or else to the next file.
  Any other file is the answer, so a stand-in or a wrapper a test puts first on `PATH` is still what runs, and only a shim is replaced:
  `packages/envoy/scripts/dev-stack.test.sh` and `project-secrets-check.test.sh` put a fake `python3` and `bun` there and read what each was given.
  The answer a program reports of its own path (`sys.executable`, `process.execPath`) would pass over such a stand-in.
  It runs the `mise` the link names, so a host whose `PATH` holds a shim but no `mise` is read the same way, and a host without mise runs no mise at all.
  A file is answered by the physical path of its directory, as the kernel walks a `link/..` in a `PATH` entry, and its own last component, not what a link there names:
  the answer holds after the caller changes its working directory, a shim stays a link to `mise`, and `bunx`, a link to `bun`, still runs as `bunx`.
  `hostTool` (`packages/test-fixtures/src/host-tools.ts`, [docs/testing/bun-tests.md](../../../../docs/testing/bun-tests.md#bun-tests)) is its TypeScript counterpart, which differs in four ways:
  it resolves a `PATH` entry by its text, so directory links stay in its answer even without a `..`, and `<dir>/link/../bin` can name a file the shell does not run;
  it skips an empty `PATH` entry, which `host_tool` reads as the working directory;
  it holds a file to its `outside` by the text of the file's own directory alone, not by the links the file leads through;
  and it takes any `mise` answer that exists, even one that is itself a shim.

- `host_tools DEST NAME…`

  links `DEST/NAME` to what `host_tool NAME DEST` names for each NAME and prints DEST, and fails at the first NAME it cannot name.
  Passing over DEST, and every link that leads through it, keeps a second call, made while DEST leads `PATH`, from linking a name back to its own link.
  It checks every NAME for a `/` before it creates DEST or links any name, and fails naming the first one that holds a `/`.
  It refuses a directory at `DEST/NAME`, naming it without linking inside it.
  A later failure does not undo earlier links.
  A caller puts DEST first on the `PATH` of each child whose HOME it replaces, so the child, and every program it starts by name, runs the program itself: a plugin's hooks and MCP server (`"command": "bun"`), a launcher that runs `exec bun`, the daemon's first `tmux` past its launcher directory.
  A tmux daemon's PATH must still lead with its launcher directory, so there DEST goes right behind it (`legion_path "$state_dir" "$host_bin:$PATH"`, [lib/rig.sh](./rig.md#librigsh)).

[`real_bin_path`](./rig.md#librigsh) links a directory of the same kind by another rule: it asks the `mise` on `PATH` first, and so needs mise, and where mise pins no NAME it takes the first NAME on `PATH` that is the program itself, past every script and mise shim, a test's stand-in script among them.
A caller that must reach past a host's wrapper scripts, as the daemon's boot refuses a `gh` that is a script, takes `real_bin_path`; a caller that keeps a stand-in a test puts first on `PATH`, and runs no mise on a host without one, takes `host_tools`.

A shim is replaced and never runs, a stand-in first on `PATH` stays, a shim whose `mise` names nothing gives way to the next program, a name with none fails naming it, and a linked program runs under another HOME.
A shim whose `mise` answers with another shim fails naming the name, and neither shim runs.
A `PATH` entry `<dir>/link/../bin`, with a program of that name under both the textual and the physical parent, gives the physical one, the one the shell runs.
Given a path, `host_tool` answers what a shim's `mise` names for the base name and never runs the shim, answers a program of its own by its absolute path, a relative path included, and fails naming a path to no file or to a shim whose `mise` names nothing.
A second `host_tools` into a DEST that leads `PATH` links each name to the program and not back to its own link, past another entry's link into DEST and a `mise` answer inside DEST too.
`host_tools` fails naming a NAME that holds a `/`, even after a good name, before creating DEST or linking any name.
A directory in the place of `DEST/NAME` is refused without making a link inside it.
