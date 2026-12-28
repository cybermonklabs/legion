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

Everything else is shared, and counts for each unit that ends after it: what was done before a unit can have gone into that
unit, and what is done after the unit's end can not. Where a process and those above it have two marks open at once, nothing
is guessed: it is shared for both.

If the client accepts `plug-in`, what is shared counts only for the units of its own family: a program that was started, with
the processes that it forked and all that these started. They share its memory or read from it. What one family hands to
another as an argument, a variable or over a pipe is then the client's to answer for.

A process that did something for one unit and lives on, such as a helper that answers over a pipe, can hand that to a later
unit. So all that the first unit used counts for the later ones as well. The same is true of a unit whose process ended before
it made the end mark.

These make a record that is never used:

- The begin or the end mark is missing.
- A process that the unit started was still running at its end mark, since it can still be at work for the unit.
- The two marks came from two processes, such as `/usr/bin/test` for each, and the client accepts `plug-in`.

A file that one unit made or wrote is an input of every other unit that reads it, and a server that one unit started is a gap
for the others.

What this does not tell: what a unit left in the memory of the process, such as a module that it loaded. The plug-in has to
ask a question for that.

### Where a program's start ends

A program uses some files only because it starts: its own binary, or the files of the container from which the runtime of Go
counts the processors. If the client answers for those itself (`starts` in `Watched::seen`), the program says where its
start ends, by a look at `$INCREMENTAL_MARK/ready/<name>` right before the unit's own code. `Seen::at_start` then has each of
these files that was used only before that look. It leaves a file out if

- a call named it after the look: to open it, to look at it, or to run it as a program once more, in this process or in one
  below it;
- some process of the work still held it at the look, since nothing stops when that one reads it: it was open or mapped, or
  had been sent over a socket. Where the client accepts `plug-in`, only the process that made the begin mark counts, with all
  below it and all whose parents have ended. One open file of `/proc` stands for every file there. A program whose runtime
  keeps such a file open has to put something else in its place first;
- another thread was in a call that did not end within 20 ms, since that call can be about to open it;
- the look never came, or came from a process that is not below the one that made the begin mark.

Only the first look of a process counts. By another name of the file, such as a link, a later use is a question about that
name, and nothing hides it. What the start left in memory is not told apart, so the look has to come before any code of the
unit.

`Seen::facts_at_start` says the same of the facts of the machine, such as `cpus`: those that nobody asked for after the look.
The unit's own code can still use what the program keeps of one in its memory, as Go does with the number of processors, and
that makes no call. So a client that leaves out such a question has to answer for that too.

## What the client has to say

None of it is about a language (`Settings`):

- `root`: the directory of the project. A path below it is named from there, so that a record made in one sandbox holds in
  the next, whose number is another one.
- `results`: where results are made. What a unit asked about a path below one of these, and then wrote there itself, is no
  input of that unit. A result that it reads and that another unit made is an input like any other file.
- `variables`: the variables that the work is given. No recorder sees which of them were read, so each counts for every
  unit of the process. A variable that the process has and that nobody named here is a gap.
- `accepted`: the gaps that the client accepts, and the facts of the machine that it does not want compared: by kind
  (`host`), or by kind and the start of the text (`host: cpus`, `host: /work: how much space`). They do not make a record
  incomplete, and every record that has one names it. A path that changed during the run and is accepted by its name
  (`moved: /proc/stat`) is no question any more. With `moved` alone it stays one, with the answer that the work got.
  `file: <path>`, `link: <path>` and `dir: <path>` take that question out in the same way, also for all below the path. It
  is written as in the record.
  Each Go program reads `/proc/self/cgroup`, `/proc/self/mountinfo` and the group's `cpu.max` as it starts. They hold the
  numbers of the container, so without that no record of a Go program holds in another container. For `uname` and
  `hostname` the same is true of another machine. `plug-in` is for a program that only hands out the work (above).

Each limit of a process is a question of its own (`host`: `limit nofile`, `limit stack`). Those that the kernel holds a
process to without being asked are in every record. The others are in a record only if the work asked for them: the kernel
makes `limit sigpending` and `limit nproc` from the size of the machine, so a record that always had them would not hold on
another one. If such a limit refuses a call, such as a fork, the record does not say so (`NEVER_SEEN`). `LIMITS` in
`src/answer.rs` says which is which.

A file that a unit looked for, did not find and then made stays a question (`nothing` was there), unless the client calls it
a result. So a unit that keeps a cache runs a second time before it is kept: the first run made the cache, and the second
one read it.

## How it watches

| Way | Where | What it costs |
| --- | --- | --- |
| seccomp user notification | this pod and a native build Job | 5.5 µs a stopped call on Linux 6.6 and later, 13 µs before |
| `ptrace` with the same filter | also gVisor, where notification is refused | 13 µs, 21 µs on gVisor |

`src/filter.rs` is the list of calls that bring nothing in and pass without a stop. Every other call stops, **also one that
no list here names**, so a call that the recorder does not know becomes a named gap and never passes unseen.

One thread of the recorder always takes the next call, and up to `threads` of them answer. A call that nobody has taken yet
ends when any signal comes, and the kernel makes it again. Go sends its own threads one every 10 ms. When only the threads that
answered also took calls, many Go programs at once made the queue longer the longer it was, and some work never ended.

Three things are different for the work when it is watched:

- `io_uring` seems not to be there (`ENOSYS`), since files that are opened through a ring make no call that stops. Node and
  others do without then, as they do in most containers.
- A program gets no rights from its file (set-user-ID, capabilities), since the filter needs that. It is a named gap.
- A signal can end a call that never fails for that else, such as a look at a path, if it comes before the recorder has
  taken the call. If its handler has `SA_RESTART`, the kernel makes the call again and nobody notices. Else the program sees
  `EINTR`, and that is a named gap (`signal`). In Python, `signal.siginterrupt(number, False)` sets the flag. The recorder
  knows it from the kernel's numbers of the held calls, which count such a call too, and it makes one call itself after the
  work has ended, so that a number also follows the last one. The kernel does not say whose call had the number that is
  missing, so each unit gets the gap that had a process with such a handler then. Go ends its own calls this way under load,
  which does no harm there. But a shell has such a handler (`SIGCHLD`), so a plug-in that marks its units with a shell gets
  many incomplete records for nothing; a program without such a handler gets none. A handler for a fault of the program
  (`SIGSEGV` and the like) does not count: only a signal that somebody sends could end a call there. And Linux had a fault
  by which a signal can end a call that the recorder has answered already; no gap says that, but the call's question is in
  the record. Linux 6.18 has the repair (`cce436aafc2`), and so have the last versions of 6.6 and 6.12.

## Try it

```sh
cargo run --bin incremental-observe -- run -o record.json --variable PATH -- ls
cargo run --bin incremental-observe -- check record.json
```

`check` exits 0 where nothing changed, 10 where something did, and 11 where the record is incomplete. `probe` says what this
machine lets a recorder do.

## How it is tested

`tests/cases.rs`, with `tests/small` and `tests/outside`, runs small programs that each use one input in one way, changes the
input, and asks the record. Its control takes every call that `src/world.rs` reads, from its text, and hides one at a time
from the recorder (`--blind`). For each, at least one case has to fail. `tests/marks.rs` does the same for units with a toy
worker.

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
- Where the work mounts something or takes another root (`mount`, `chroot`), a path does not mean to it what it means
  to the recorder, which reads paths from outside. That is a named gap, and the record is incomplete.
