# The general recorder

`incremental-observer` starts a process, watches every system call that can bring something in, and says what that process
and its children used, as questions that the engine answers itself: `file`, `link`, `dir`, `variable`, `host`.

It knows no language. A new language gets reuse of whole processes with no code of its own, because the recorder sees what
a process used, and `observed_by: engine` is then set by the engine and never by a plug-in.

What it cannot see it names. A gap that nobody accepted makes the record incomplete, and such a record is never used.
`NEVER_SEEN` in `src/lib.rs` lists what no record of this recorder holds at all; every record repeats it, so that "nothing
is missing" is never read as more than it says.

## Where a unit begins and ends

A process that does one unit at a time says so by looking at a path that the engine gave it in `INCREMENTAL_MARK`. Nothing
is ever there, and the look is the message:

- `$INCREMENTAL_MARK/begin/<name>` just before a unit's work, `$INCREMENTAL_MARK/end/<name>` just after it.
- Any look that does not make the file: `access`, `stat`, `os.path.exists`, `os.Stat`.
- `<name>` is the unit's name with every byte outside `A-Z a-z 0-9 . _ -` written `%XX` in upper-case hex, so that
  `//pkg:target` is `%2F%2Fpkg%3Atarget`.

What the process and its children used between the two marks is that unit's. A mark belongs to the process that made it and
to everything below that process, never to the whole request: eight test programs side by side, each with its own mark, are
eight spans and nothing of the eight is mixed.

Everything else is shared for that process, and counts for each unit whose end mark had not come yet: what the process did
before the first begin can have gone into a later unit, what it does after a unit's end cannot have gone into that unit.
Where one process tree has two marks open at once, nothing is guessed: it is shared for both.

These say that a record may not be used: a begin mark with no end; a begin mark that never came while other units of the
process have one; and a process that the unit started and that was still running at its end mark, which can answer a later
unit with what it read for this one.

## What the client has to say

None of it is about a language (`Settings`):

- `root`: the directory of the project. A path below it is named from there, so that a record made in one sandbox holds in
  the next, whose number is another one.
- `results`: where results are made. What a unit asked about a path below one of these, and then wrote there itself, is no
  input of that unit. A result that it reads and that another unit made is an input like any other file.
- `variables`: the variables that the work is given. No recorder sees which of them were read, so each counts for every
  unit of the process. A variable that the process has and that nobody named here is a gap.
- `accepted`: the gaps that the client accepts, by kind (`host`) or by kind and the start of the text
  (`host: /work: how much space`). An accepted gap does not make a record incomplete and is not compared; every record that
  has one names it.

## How it watches

| Way | Where | What it costs |
| --- | --- | --- |
| seccomp user notification | this pod and a native build Job | 5.5 µs a stopped call |
| `ptrace` with the same filter | also gVisor, where notification is refused | 13 µs, 21 µs on gVisor |

`src/filter.rs` is the list of calls that bring nothing in and pass without a stop. Every other call stops, **also one that
no list here names**, so a call that the recorder does not know becomes a named gap and never passes unseen.

## Try it

```sh
cargo run --bin incremental-observe -- run -o record.json --variable PATH -- ls
cargo run --bin incremental-observe -- check record.json
```

`check` exits 0 where nothing changed, 10 where something did, and 11 where the record is incomplete. `probe` says what this
machine lets a recorder do.

## What it does not do

- **x86-64 Linux only.** The call numbers and the filter in `src/filter.rs` are of that machine, and `src/trace.rs` reads
  the registers of that machine. For arm64 the filter needs its own architecture word (`AUDIT_ARCH_AARCH64`) and its own
  list of call numbers, and `stopped_call` needs `PTRACE_GETREGSET` in place of `PTRACE_GETREGS`; nothing else here is of
  one machine.
- **macOS has nothing like it.** It has no seccomp and no `ptrace` that can stop a call; its sandbox cannot report what a
  process used, and `DYLD_INSERT_LIBRARIES` is refused for a program that is signed, which every system program is. On
  macOS a plug-in has to vouch for its own records (`observed_by: plug-in`).
- A thread that rewrites a path in the work's memory between the recorder's read of it and the kernel's would deceive the
  recorder. Nobody has tried that here.
- Where the work makes a world of its own (a mount or user namespace, `chroot`), a path does not mean to it what it means
  to the recorder, which reads paths from outside. That is a named gap, and the record is incomplete.
