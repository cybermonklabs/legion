# The general recorder

`incremental-observer` starts a process, watches every system call that can bring something in, and says what that process
and its children used, as questions that the engine answers itself: `file`, `link`, `dir`, `may`, `variable`, `host`.

It knows no language. A new language gets reuse of whole processes with no code of its own, because the recorder sees what
a process used, and `observed_by: engine` is then set by the engine and never by a plug-in.

What it cannot see it names. A gap that nobody accepted makes the record incomplete, and such a record is never used.
`NEVER_SEEN` in `src/lib.rs` lists what no record of this recorder holds at all; every record repeats it, so that "nothing
is missing" is never read as more than it says.

## Where a unit begins and ends

A process that does one unit at a time says so by looking at a path that the engine gave it in `INCREMENTAL_MARK`. Nothing
is ever there, and the look is the message:

- `$INCREMENTAL_MARK/begin/<name>` just before a unit's work, `$INCREMENTAL_MARK/end/<name>` just after it.
- `$INCREMENTAL_MARK/ready/<name>`, if it wants to, just before the unit's own code. What was used until then was used only to
  start, and the client can ask which files these are (`Watched::at_start`). A file that a process of the unit or of its
  family still holds then is none of these, since a read of it can come later and does not stop. Nor is one that a unit
  beside it changed. It can ask as well which files only some programs used, such as a compiler's cache
  (`Watched::used_by`), which were not there at any look (`Watched::missed`), which of its start were one and the same file
  at each use after that too (`Watched::unchanged`), and whether the unit looked at a path, whoever did it
  (`Watched::looked_at`).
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
another as an argument, a variable or over a pipe is then the client's to answer for. What was used while several units were
open together then counts for these, and for no other. A process that outlives its maker, as a daemon does, stays of its
family: where the stack of a program begins says of which program a process is, since the kernel picks that place anew for each
program and a fork keeps it. Where the kernel picks no places (`setarch -R`), what such a process does counts for all.

A process that did something for one unit and lives on, such as a helper that answers over a pipe, can hand that to a later
unit. So all that the first unit used counts for the later ones as well. The same goes for a unit whose process ended without
the end mark and left another one running.

These make a record that is never used:

- The begin or the end mark is missing.
- A process that the unit started was still running at its end mark, since it can still be at work for the unit.
- The two marks came from two processes, such as `/usr/bin/test` for each, and the client accepts `plug-in`.

A unit's record holds what its processes did until the plug-in says that the unit ended. A process still running at the unit's
end mark makes the record unusable, as above. This is the recorder's rule: Pivot's own watch does not apply it, and keeps the
stage there. What a process that the unit started after its end mark reads or writes after the plug-in said that the unit ended
counts as somebody else's. For example, a program reports that it has finished, then starts another one, which reads a file: the
result of such a unit may be kept after that file changes. If such a process changes the unit's output, the recorded output is
put back. If it writes the same bytes, a later change of what it read does not start the unit, unless the unit declared that
file. The run ends such a process with itself (shown for 10 s after the run). The tests are in the engine's
`tests/put_back_while_formatting.rs`.

A file that one unit made or wrote is an input of every other unit that reads it, and a server that one unit started is a gap
for the others.

What this does not tell: what a unit left in the memory of the process, such as a module that it loaded, or in its state: its limits
(`setrlimit`), its `umask`, the processors that it may use, its `personality`. The record names the limits and the processors that the
client gave. Go, Node and Java raise their limits as they start, so a gap for that would end nearly all reuse. The plug-in has to ask a
question for it, or start a process for each unit whose work changes its own state.

### Units at work at the same time

A place has many names: through a link, over `..`, from an open directory, by a second name of the file. A question keeps the
path that the unit used. Who changed what goes by the place itself: the device and the inode of its directory, and the last
name (`src/name.rs`). So what one unit does under one name closes the answers that another one got under any other.

**A unit raced with another one if that one changed anything that the unit looked at, and had not ended before the look.** Then
nothing in its record says what it saw, so `Seen::raced` names the place and the other unit, and `Seen::missing` says that the
record is not whole (`src/races.rs`). These count as a change of a place:

- a write to the file, also by another name of it, and other rights;
- a name that comes or goes: the place itself, a link on the way there, or an entry of a directory that the unit listed;
- a directory above it that got another name;
- a link that the write itself went through, for the unit that took that link away: the write landed elsewhere because of it.

A call that finds nothing to do, such as a `mkdir` of what is there, changes nothing. It counts only if another unit changed
that name and had not ended before the call, since then nobody knows which of the two did it.

The places that the unit made itself count too: what one unit made and another one took away is "nothing", and that is true at
the next start as well, so no question says it.

A unit that writes to a file with more than one name counts as raced with every unit that ran beside it and wrote there, also with
one that had ended before. That can cost a run that was not needed.

**Nobody asks which of the two came first.** The recorder hears of a call before the kernel makes it, so of two calls at the
same time it knows no order. And a unit that holds a file open reads there later what others write, in a call that names no
file. Only the end of a unit is an order that holds: it did all that it did before that.

What belongs to no unit counts for each unit that it reaches, if it was done before the unit began. If a process outside the
units changes a place while a unit that looks there is at work, the unit has the gap `moved`. So does a unit that works in a
directory, or has one open, that another one took away or replaced.

The recorder hears of no call that something outside the work makes. So it looks whether a directory on the way is still the same
one: by its device, its inode and the time at which it was made. If it is another one, and no call of the work was to change that,
all below it counts as changed by what belongs to no unit. It looks where a unit first asks for something below it, unless it did so
since that unit began, once more when that unit ends, and before a call of the work that can move or replace the directory.

A directory that was moved away and is back by then is the same one, and its two times say so. A move changes the time of its last
change and leaves that of its last write, while a name that comes there or goes changes both to the same time. So each directory on
the way to what a unit uses, and each one above it, is looked at when the unit first comes there and once more when the unit ends.

The kernel makes a call only after the recorder has looked. Where two calls of one unit meet at a name, such as one thread that reads
through a link while another one turns it, the later one waits until the kernel is through with the earlier one, and only then the
recorder looks (`src/order.rs`). So the record has what the unit saw in either order. The earlier one can itself end only once the later
one is made. To open a pipe with a name is such a call, and there nobody waits. Any other wait ends after five seconds: the record names
it, and no call of that unit waits again.

The recorder also notes what a call makes, writes to, moves or takes away before the kernel does that, and the kernel can refuse it. Once the
recorder knows that, it takes back what it noted, and what the unit read there before is looked at again at the end. If another call of the
unit used the place in between, nobody can say what that one found, and the unit has the gap `moved`.

So these units are not kept, or not each time:

- **A unit that waits in a loop for a file that another one makes**, such as a socket or a "ready" file of a server. It saw
  "nothing" and then the file. Let it wait for something of its own (a pipe, an answer), or make both one unit.
- **Two units that write to one file, or that list one directory in which both make files.** Give each a directory of its own.
- **Two units that take one lock file in turn while both are at work.** Neither disturbs the other, but no question says so.

What this rule does not see:

- Units that are open together in one process have what they do in common, so none of them races with another one of these.
- A process or a thread that a unit leaves can have a call under way when the unit ends. The recorder heard of it before the
  end, and the kernel makes it after that.
- Something outside the work can put another directory in the place of one, and put the first one back, all within one tick of
  the clock. What a unit saw there in between is not known as such. Nor is a new directory with the inode of the old one, if both
  were made in the same tick or the file system does not say when a directory was made.

## What the client has to say

None of it is about a language (`Settings`):

- `root`: the directory of the project. A path below it is named from there, so that a record made in one sandbox holds in
  the next, whose number is another one.
- `results`: where results are made. What a unit asked about a path below one of these, and then wrote there itself, is no
  input of that unit. A result that it reads and that another unit made is an input like any other file.
- `variables`: the variables that the work is given. No recorder sees which of them were read, so each counts for every
  unit of the process. A variable that the process has and that nobody named here is a gap.
- `accepted`: the gaps that the client accepts, and the facts of the machine that it does not want compared: by kind
  (`host`), by the very text (`host: cpus`), or by a beginning of the text that ends with `*` (`host: /work: how much*`).
  No other beginning counts. They do not make a record incomplete, and every record that has one names it. A path that
  changed during the run and is accepted by its name (`moved: /var/run/state: *`) is no question any more. With `moved`
  alone it stays one, with the answer that the work got. `file: <path>`, `link: <path>` and `dir: <path>` take that
  question out in the same way: that path alone, or with `file: <path>/*` all below it. A path is written as in the record.
  An accept that took nothing while a text began with it is in `accept::tally()`, and `incremental-observe run` names it.
  Each Go program reads `/proc/self/cgroup`, `/proc/self/mountinfo` and the group's `cpu.max` as it starts. They hold the
  numbers of the container, so without that no record of a Go program holds in another container. For `uname` and
  `hostname` the same is true of another machine. `plug-in` is for a program that only hands out the work (above).

A file in which the kernel tells how the machine is at this moment has other numbers at each read, so it is no question.
Where it also tells what the machine is, that is asked in its place: `/proc/meminfo` is `{"host":"memory"}`, how much the
work is given and not how much is free, and `/proc/cpuinfo` and `/proc/stat` are `{"host":"processors"}`. Nothing is asked for
`/proc/uptime`, `loadavg`, `vmstat`, `diskstats`, `interrupts` and their like, or for what a group uses now (`memory.current`,
`cpu.stat`, `*.pressure`). They are as the time of day: work that rests on them can give another result each time.

A file that a unit looked for, did not find and then made stays a question (`nothing` was there), unless the client calls it
a result. So a unit that keeps a cache runs a second time before it is kept: the first run made the cache, and the second
one read it.

A path that nobody lets the work get to is `not readable`. A file or a directory that is there and may not be read is another thing: a look
at it says that it is there, and how large it is, and a program can rest on what it holds without reading it. Nobody here can say what that
is, so the answer has its number, its size and the time at which the kernel last noted a change of it, of its rights or of its owner
(`ctime`, which no program can set back). In a copy of the tree and on another machine these are others, so the unit runs again there, also
one that only meets such a file, as a search through `PATH` does at a `sudo` with the rights 4111. That it may not be read is what the read
came to, and not what its rights say, since a rule of the kernel beside them can refuse it too. A program that may be run and not read is a
gap (`program`): nobody knows which interpreter or loader the kernel starts for it.

What the work may do with a path is a question of its own where the work rested on it, since the content of a file is the same
without the right to write there: `{"may":["data.txt","write"]}`.

- `write`: a file that was opened to write in any way, cut, or given an attribute, and a directory in which a name was made,
  taken away or moved.
- `run`: a program that was started, and a directory that a process went into, or that refused a look at what is in it.
- `read`: a directory that was opened and not listed, or watched. What is read or listed is a question already.
- `access` and its like, for the right that was asked for. They have the same answer where the right was missing and is given. They
  tell nothing of what a file holds, so what it holds is no question for them. Whether anything is there is a question of its own (`link`),
  for each link on the way and for where the last one leads.

The kernel says it for this user (`faccessat2`), so a list of rights, a disk that nobody may write to and the capabilities of
root all count, and the mode bits alone never do. Three things are no question. The right to write to a unit's own result:
whoever runs the unit makes room for it, and can lock it afterwards. A right that the unit gave itself with `chmod` before it
used it. And the right to change what belongs to another user's file, as its mode, its times or a name in a directory such as
`/tmp`: that rests on who owns it, and no record holds that.

The recorder looks at each path from a process of its own. `/proc/self`, `/dev/fd` and `/dev/stdin` mean the work's process, so
it reads there where the path leads for the work, and asks about that. A link that the unit itself made into `/proc` counts as
if the unit had named what it leads to. Where such a link goes on by the directory or an open file of a process, and another
thread or process can change that before the call is done, it is the gap `process`. So is each link into `/proc` that was there
before the unit, such as one to `/proc/self/fd`: also where nothing is there for the recorder. And so is each path that a call
was to change whose process was killed before the kernel made that call: what is there then is no doing of the unit.

Where the client has rights that no mode gives, as root has, a process that gives them up (`setuid`, `capset`, a user
namespace) may less than the client, which can then not say what that one may. That is the gap `identity`.

A process starts with the client's identity, limits and priority. The identity and the limits are in every record. The
priority (`{"host":"nice"}`: the niceness, the way of being scheduled with its priority, and the priority for the disk) is a
question only where a unit asks for its own or sets it, since `renice` changes it between two runs: by `getpriority` and
`setpriority`, `nice` (which the C library makes of those two), the `sched_get*` and `sched_set*` calls for a priority,
`ioprio_get`, and `/proc/self/stat` and `/proc/self/sched`. No way to ask for it is left out. A process starts with the
priority of its maker, so to ask for that of another process of the same unit is the same question: a program that ends what
it started reads `/proc/<pid>/stat` of each. The priority of a process outside the unit, also of one of the work's, and of a
group of processes is a gap: another unit, or somebody else, can have changed it. That somebody outside
changed the priority of a process of the unit while it ran is not said. In a pid namespace of its own a process has other
numbers than the recorder sees, so there each call that names a process by its number (for a priority, a signal, a pidfd,
its limits) is the gap `process`. A path in `/proc` is no such call: that `/proc` numbers the processes as the recorder does,
unless the work mounted one of its own, which is a change of its world.

Whether the machine has an address is the question `{"host":"address 10.0.0.5"}`, `here` or `not here`. A unit has it that
gives a socket that address (`bind`), whether it got it or not, that calls a server of its own through it, or that calls port 0
of this machine, where nobody can be. For `127.0.0.1` and `0.0.0.0` it is asked only where the machine does not even have those,
and for a call to port 0. For a port below 1024, and where the kernel says `EACCES`, the file
`/proc/sys/net/ipv4/ip_unprivileged_port_start` is a question. Each other reason for which the kernel refuses an address is the
gap `network`: somebody else has it, no port is left, or an error that nothing here explains. Only what the kernel says of the call
itself, as `EINVAL` for a socket that has an address already, is nothing.

A call to a server of the unit's own, or to port 0, is no gap, but the kernel has to pick a port for the unit's end of it. Where
the network has more than half as many sockets as there are ports to pick from, nobody can say that one was left, and that is a
gap too.

The recorder asks from its own world. Each socket stays in the network in which it was made, and a name of the machine is that of one
namespace. So a call that takes a process into another network, or where the machine has another name, other limits or other mounts, is a
gap: `host` for `unshare` or `clone` with `CLONE_NEWNET`, `CLONE_NEWNS`, `CLONE_NEWUTS`, `CLONE_NEWIPC` or `CLONE_NEWCGROUP`, also for a
thread, and `namespace` for `setns`, whatever its kind. Each unit that is open then and each that begins later in the recording has the
gap `namespace` too, and so has what is used outside the units.

It is the same where the work sets how the machine itself is: by `sethostname` or `setdomainname`, by a netlink request or an `ioctl` that
does more than ask, or by opening a file below `/proc/sys` or `/sys` for writing. Another unit can ask in between, and get an answer that
is gone at the recorder's next look. A call that the kernel refuses counts as well. Not every request for the network can be seen: who
sends one without an address stops nowhere. So the kernel tells the recorder too of each change of an interface or an address, whoever
made it. Where one of them changed after a unit asked for the interfaces, that unit has the gap `host`.

For the same reason each netlink socket is the gap `host` from its creation. Only one question takes that away again: the one for all
interfaces or all their addresses, sent with an address, as the C library (`getifaddrs`) and Go (`net.Interfaces`) ask it. So `ip`, `ss`,
`udevadm` and a program that is built with musl have the gap, whatever they ask. So has whoever holds such a socket that was made before:
by an earlier unit, by the program that started this one, or by a process that sent it. A socket of any other family than Unix, IPv4 and
IPv6 is the gap `network` from its creation, and so is a raw one of these two.

A fact of the machine that changed after the work asked for it and before the record was made is the gap `host`.

"Nothing is there" and "nobody may" are answers, and the work gets the same ones. Every other error of a look says only that the
recorder could not look: the disk failed, the recorder had no descriptor or no memory left, or its path is too long where the
work gave a shorter one from its own directory. That is the gap `look`, with the path and the error. Where the recorder itself
lacked something, it can have missed more than that one look. So then it is the gap `recorder`, for every unit.

## How it watches

| Way | Where | What it costs |
| --- | --- | --- |
| seccomp user notification | Linux 5.19 and later, unless a container refuses `close_range` | 5.5 µs a stopped call on Linux 6.6 and later, 13 µs before |
| `ptrace` with the same filter | also an older Linux, and gVisor, where notification is refused | 13 µs, 21 µs on gVisor |

That is the stop alone. What the recorder does in it comes on top: 20 to 30 µs of its processor time for a call on average, and about as
much by the clock where two threads serve many processes at once. So **the price follows how many calls stop in each second of the
work, and not how long the work is**. The aim is at most 10 % by the clock for each test target. Medians, by turns with and without:

| Work | Calls that stop in a second of work | Without | Watched | |
| --- | --- | --- | --- | --- |
| The 95 test files of a project under Bun, as one target | about 500 | 133.6 s | 135.8 s | 1.7 % longer, and 9.7 % more processor time |
| 30 of these files, without the one that takes longest | not counted | 17.8 s | 20.3 s | 15 % longer |
| A Lean module of 28 units, built from nothing, with the recorder on its 18 native steps | about 16,000 in these steps | 2.20 s | 2.69 s | 22 % longer |
| 153 Go tests, each a unit, which start `git` and other programs, 30 at once | about 35,000 | 11.1 s | 88 s | 8 times as long |
| 240 C files of one line and six headers, `gcc -O1 -c`, 8 at once | about 27,000 | 1.7 s | 9.4 s | 5.6 times as long |
| 600 of them, 30 at once | about 27,000 | 1.5 s | 25 s | 17 times as long |
| 248 tests under Bun that open many connections to addresses of the machine itself | not counted | 22.0 s | 27.9 s | 27 % longer |

**So the aim is met for the first row alone.**

- **Bun:** the stops are not what costs there. They take half a second of the 25 that the recorder adds. Under it the main threads of the
  program move from one processor to another 1,872 times and not 107 times, and why is not known yet. By `ptrace` the same work has
  2.9 % more processor time, and the 30 files take 9 % longer.
- **Connections to the machine itself:** for each one the recorder asks the kernel who listens at that port. It read the kernel's
  tables of sockets for that, and the kernel walks its whole table of connections at each read: 10 ms for one question on a machine
  with a large table, and the 248 tests took 30.5 s watched so. Over sock_diag the question takes about 0.2 ms, 0.1 s for the 489
  questions there. The rest of the price is as for the first Bun row.
- **Lean:** of the 0.89 s of processor time that come on top, the stops take 0.27 s. Most of the rest is a fixed price: in a build that
  starts with an empty store, the 18 records take 590 ms, and 506 ms of them are the one read of 211 files of the toolchain with 619 MB.
  In a project of 22,340 units with 529 such steps all records together take 4.0 s of a build of 761 s.
- **Work that starts many other programs** is the worst case known. In the 153 tests 3.2 million calls stop, and only one in seven of
  them notes something new. Such a program looks at hundreds of files at its start and does little else. A quarter of the stops are
  handlers for signals (`rt_sigaction`), of which a program in Go sets 50 at its start; they are the cheapest ones and take 5 % of
  the time. More threads do not help: two serve all units of one plug-in, from four units at once on they are busy all the time, and more of them wait
  for each other (4 threads 82 s, 8 threads 88 s, 16 threads 108 s). So such work is to be kept by what its own language says of it,
  as the plug-in for Go tests does.

Where the kernel can refuse a call that changes something, its thread stops once more behind it. Against the recorder that did this for
fewer calls, the 153 Go tests have 7,008 more stops of 3.19 million, and the Lean module 27. By the clock the module takes between 1 % less
and 2.5 % more than with that recorder, and for the Go tests eight rounds by turns gave no verdict. Where such a call is refused and another
thread used the same place meanwhile, the record has a gap. That never came in these Go tests, in the Lean module and in the 95 files under
Bun.

Nobody has the recorder on who does not ask for it.

Each directory on the way to a file is looked at when a unit first comes there and once more when the unit ends, since only its two
times say that a stranger moved it away and back. Without that a wrong result could be kept, so its price is accepted. A Lean project
of 21,811 modules, built twice with the engine of before that look and twice with the one of 1 January 2027, by turns on one machine:

| Build | Before | With it | The engine's own CPU |
| --- | --- | --- | --- |
| from nothing | 860 and 867 s | 862 and 864 s | 235 s before, 254 s with it |
| after an edit, 9 modules | 6.06 and 6.06 s | 6.43 and 6.41 s | 4.8 s before, 5.2 s with it |
| nothing changed | 2.72 and 2.66 s | 2.78 and 2.83 s | 3.1 s before, 3.2 s with it |

The two engines differ in other things too, and how much of the 0.35 s after the edit is that look was not measured. All files that they
made are the same.

Of a stopped call the recorder sees what it asks for, and not what it gets. In two cases it counts what the kernel gave: where
the work asks for an address (`bind`, `listen`), and where it takes away or moves what the unit did not make (`unlink`, `rmdir`,
`rename`). Then the thread is traced until the call has ended, also under notification. Where the work itself traces the thread, or
the system has no more thread for the recorder, that is a named gap.

`src/filter.rs` is the list of calls that bring nothing in and pass without a stop. Every other call stops, **also one that
no list here names**, so a call that the recorder does not know becomes a named gap and never passes unseen.

Three things are different for the work when it is watched:

- `io_uring` seems not to be there (`ENOSYS`), since files that are opened through a ring make no call that stops. Node and
  others do without then, as they do in most containers.
- A program gets no rights from its file (set-user-ID, capabilities), since the filter needs that. It is a named gap.
- A signal can come before the recorder has taken a call. The kernel then ends the call and does nothing of what was asked. A
  look at a path would then say `EINTR`, which it never does when nobody watches, and programs take it for an answer: `[ -e
  FILE ]` in `dash` said so of 109 in 12,000 looks that a file is not there which was. So no program gets to see that.

Where the recorder traces the whole work, one thread serves all in rounds: every thread that has stopped, and only then any of
them again. The kernel names the newest thread first, so 64 threads that ask all the time left the first one no turn for 8 to more
than 20 seconds before that, and 0.5 seconds now.

How a signal ends no such call (`src/guard.rs`):

- After a handler with `SA_RESTART`, and where there is no handler, the kernel makes the call again by itself.
- A process that sets another handler is traced (`ptrace`) from before the handler is there, with all that it forks, until it
  starts another program. It stops where a signal is about to come. If that ended a call before the recorder took it, the
  recorder changes what the kernel noted of the call, so that the kernel makes it again after the handler. For the program the
  signal then came just before the call. A call that waits for something itself, such as for a lock, still ends by a signal.
- The kernel wakes a traced thread also for a signal that its process ignores, such as the end of a child, and a wait like
  `epoll_wait` then says `EINTR`. The recorder has the kernel make that call again too, here and where it traces the whole work.
  Nobody knows how long such a call had waited by the first of these signals, so from then on it has its whole time once more, however
  many of them come: it ends after up to twice its time. Where that time stands in the program's memory (`epoll_pwait2`,
  `io_getevents`, `semtimedop`, `rt_sigtimedwait`), the recorder does not change it, and the kernel begins with the whole of it after
  each signal: such a call ends after up to three times its time. Measured: one of 0.4 seconds, with signals after 0.3 and 0.65
  seconds, took 1.05 seconds. A call that waits on a socket with a time of its own (`SO_RCVTIMEO`) has its whole time again after
  each.
- Beside its signals and its forks nothing of such a process stops for that. A Go program sets no such handler; `dash`, `bash`,
  Python and Node do.
- A process has one tracer. Before one of the work traces such a process, the recorder lets it go, and that is a named gap
  (`signal`), as it is where the kernel does not let the recorder trace or gives it no thread for that.
- A handler for a signal of a fault (`SIGSEGV`, `SIGBUS` and their like) does not count, since a thread that waits makes no
  fault, and each program in Rust has such a handler. Where one process sends another such a signal, that is the gap.
- Before Linux 6.17 a signal can also end a call that the recorder has taken, if the answer comes at the same moment. Below
  6.18, which was tried, a call that can wait first gets something to do there, after which only a fatal signal ends its wait.
- There the kernel can also take the answer and still give up a call whose process was killed just before. So for a call that changes
  something the recorder then looks whether its thread was killed. For that a thread or a process that ends by itself stops there once
  more (`exit`, `exit_group`): one that is gone and did not was killed. A process that is killed right after such a call is taken for
  one whose call was given up, and its unit runs again without need.

What a program gets in another way because it is watched. In each of these cases its record has a gap, so no result of it is kept:

- **By both ways of watching:** a seccomp filter of the program's own that stops a call for a tracer (`SECCOMP_RET_TRACE`). The kernel
  makes that call, which fails when nobody watches. It also refuses the program seccomp's strict mode. A filter that only refuses calls, or
  ends the program at one, does the same as without the recorder and is no gap.
- **Only where the recorder traces the whole work:** a child made with `CLONE_UNTRACED` gets `ENOSYS` for each call that stops, and
  `PTRACE_TRACEME` fails.
- **Only by notification:** the kernel refuses the program a seccomp filter with a listener of its own
  (`SECCOMP_FILTER_FLAG_NEW_LISTENER`, `EBUSY`). Where the recorder traces, the program gets one, and the recorder does not see the calls
  that it answers. That is a gap too.

One such thing is no gap: **what a process asks about itself.** `/proc/self/status` has the recorder in `TracerPid`, `Seccomp`,
`Seccomp_filters` and `NoNewPrivs`, and `prctl` in `PR_GET_SECCOMP` and `PR_GET_NO_NEW_PRIVS`. Programs read that file for other things, such
as the memory that they have, so a gap there would take the record from all of them. A program that does something else because somebody
watches it gives the result of a watched run, and that one is kept.

What stays: two equal calls for a lock or a connection, one right after the other and with nothing between them that the
recorder sees. If a signal ends the second one before the recorder took it, it says `EINTR`, though it had nothing to wait for.

A program that uses the recorder may start others beside the work, and hears itself how they ended. The recorder knows an orphan of
the work by its filter, which such a child has not. A child that sets up a seccomp filter of its own looks like an orphan: do not
start one while work is watched.

## Try it

```sh
cargo run --bin incremental-observe -- run -o record.json --variable PATH -- ls
cargo run --bin incremental-observe -- check record.json
```

`check` exits 0 where nothing changed, 10 where something did, and 11 where the record is incomplete. `probe` says what this
machine lets a recorder do.

## How it is tested

`tests/forms` lists forms in which a program can rest on something, with what must follow once that is another. The engine's
`tests/forms.rs` runs the same list through a whole engine, and a recorder that takes this one's place has to pass both.

`tests/cases.rs`, with `tests/forms`, `tests/small` and `tests/outside`, runs small programs that each use one input in one way, changes the
input, and asks the record. Its control takes every call that `src/world.rs` reads, from its text, and hides one at a time
from the recorder (`--blind`). For each, at least one case has to fail. `tests/marks.rs` does the same for units with a toy
worker.

`tests/pairs.rs` lets two units work at once in one small tree, by written cases and by chance. What it knows is simple: a unit
whose record is whole and still holds has to see the same when it runs alone. The record is asked for at the unit's end, as the
engine does it. In a case a line `early <order>` is done before both units, and `a end` ends one of them before the other one
goes on. Six looks (a stat, a read, a listing, a link on the way, a directory above, a right) are each held between the
recorder's yes and the kernel's answer until the other unit has made its change. `PAIRS=20000 PAIRS_FROM=1 cargo test --test
pairs by_chance` takes other pairs than the 400 of each run, and says for each one that fails how to run it again.

`src/refused.rs` does the same for what the kernel refuses or gives: two or three calls of a unit for one name, each with each answer of the
kernel, and somebody else who writes there at each moment. What is right it asks of the kernel: the same calls, alone, at each start at
which the record holds. A run takes the orders in which a planted fault was found, and a fixed share of the others.
`REFUSED_PART=1/48 cargo test --lib refused::` takes the first of 48 parts of all orders, and of forty for each group of three calls.

`src/at_path.rs` takes each call with a path, in each form in which it asks for something else, with each thing that can be at a path and on
the way to it: nothing, files and directories with and without each right, and links to each of them, to nowhere and over one another. The
record of each one is held against each other such tree, and where the kernel gives the call something else there, the record may not hold.
It does the same for each call after another one at the same path, and where a rule of the kernel (Landlock) keeps the files from being
read though their rights say otherwise. The list of calls is checked against the text of `src/world.rs`. The
trees are in `src/at_path.txt`, one in each line, so that any other program that keeps results by what it asked of a path can go through
them too. A run takes each call alone, the pairs in which a fault was found, and a fixed share of the others; `AT_PATH_PART=1/1 cargo test --lib at_path::` takes all.

## What it does not do

- **x86-64 Linux only.** The call numbers and the filter in `src/filter.rs` are of that machine, and `src/trace.rs` reads
  the registers of that machine. For arm64 the filter needs its own architecture word (`AUDIT_ARCH_AARCH64`) and its own
  list of call numbers, and `stopped_call` needs `PTRACE_GETREGSET` in place of `PTRACE_GETREGS`; nothing else here is of
  one machine.
- **macOS has nothing like it.** It has no seccomp and no `ptrace` that can stop a call; its sandbox cannot report what a
  process used, and `DYLD_INSERT_LIBRARIES` is refused for a program that is signed, which every system program is. On
  macOS a plug-in has to vouch for its own records (`observed_by: plug-in`).
- **Locks by `fcntl` of the program that uses the recorder.** The recorder opens files in the process of that program and closes
  them again, and with that the kernel drops each `fcntl` lock that the process has on such a file. The engine locks by `flock`,
  which stays. A program that links the recorder itself loses its `fcntl` locks on files that the work looks at.
- A thread that rewrites a path in the work's memory between the recorder's read of it and the kernel's would deceive the
  recorder. Nobody has tried that here.
- **What comes and goes while a unit runs, by somebody who is not watched.** Three things leave no trace: a file made where
  nothing was and gone again before the unit ends; a name that comes to a listed directory and goes within one tick of the
  clock; and a file that has its old content again at the end, where the unit read it in between.
- **Four answers leave something out of the machine.** A program can see each of these, and its result is kept over a change:
  - `memory` is the smaller of the machine's memory and the limit of the group. The machine's memory changes and the group's limit, which
    is smaller, stays the same: `sysinfo` and `/proc/meminfo` say something else then.
  - `cpus` is how many processors the work may use. It may use others, and as many: `sched_getaffinity` says something else then.
  - `interfaces` is, for each of them, its name, its number, its flags, its addresses, its hardware address and how large a packet can be.
    The kernel says more in the same answer, such as how many bytes went through: who rests on that is kept over a change of it.
  - A device file is asked for by its kind, `character device` or `block device`. Another device of that kind comes in its place: a look at
    it says another number then. Whoever reads from a device beside the known ones, such as `/dev/null`, has a gap.
- **The rights and the owner of a file**, but whether its owner may run it. What the work may do there is a question of its own (`may`), and
  that is the same while the kernel lets the work do the same. A look (`stat`) says more, and a program that rests on that is kept over a
  `chmod` or a `chown`. Of a file or a directory that may not be read these two change the answer, since they change the time in it.
- **A file with two names, and a directory that is mounted at two places.** A program that compares inodes sees that two paths
  are one thing. For directories the record asks for each link on the way, which says it. For these two no question does.
- **A descriptor that another thread closes or puts something else in, while a call goes from it** (`openat`). The recorder looks where
  it leads before the kernel makes the call, and `close` and `dup2` do not come to it. The record can then have a file of the old
  directory, though the work read the one of the new, and its result can be kept wrongly. Such a program races with itself: also
  without a recorder nobody can say which of the two files it reads. To see it, each `close` would have to stop, and so each file that is
  opened. For the directory of the process itself that is not so: who changes it is held too, and a call that is on its way then counts
  for both directories.
- **A file system that the work serves itself** (FUSE). The recorder looks at a file before the work opens it, and the calls of the
  program that serves the file wait for the recorder meanwhile. If that program needs one of them to answer the look, both wait for good.
  This is so by reading the code: no machine at hand has `/dev/fuse`. Do not have such work watched.
- **A program that hears of each open.** At the first look at a file the recorder opens it, to ask who writes to it, and later to read
  it. A program can have the kernel tell it of each open, read and close (`inotify`, `fanotify`). Where the work does that, the recorder
  opens nothing there from then on, and the record is incomplete where it had to. One outside the work hears the recorder, and so does
  the work of another recorder. Of the libraries for this, `watchdog` (Python) and `notify` (Rust) ask for opens by themselves. libuv
  (Node), Bun, `fsnotify` (Go) and Watchman do not, and `watchfiles` (Python) drops what it hears of them.
- **A file that a process holds for itself** (`F_SETLEASE` with `F_WRLCK`). To open it takes until that process lets go of it. The
  recorder does not wait, so the content is not known and the record is incomplete.
- **Ending all of the work where the recorder itself is killed.** There is no record then, and the process that the recorder started is
  killed too. Where it traces the work, so is all that this one started. Else those processes go on until their next call that stops,
  which fails with `ENOSYS`.
- **The terminal.** A unit that opens the terminal of its session for reading runs each time while a terminal is there: what somebody
  types is in no record, and the recorder does not stop at a `read`, so it can not tell whether the unit only asked for the size.
  Without a terminal, as in CI, the unit is kept. One that opens it only for writing is kept while its size stays the same.
  A terminal that it opens for reading by its name (`/dev/pts/3`) is such a gap too, whoever has it.
- **Files on another machine's clock.** The times of a file say whether it changed while the work ran, and a file that changed
  just now is waited for until the clock of the files has moved on. ext4, XFS, Btrfs, F2FS and tmpfs take their times from the
  kernel that the recorder runs on. Of any other file system the recorder does not know that. There a file that is younger than
  50 ms is read at the first look and again at the end, and the record is incomplete where the two are not the same. Two changes
  right after each other can go unnoticed there if the second one brings back what was there before, or if that clock is
  more than 50 ms behind.
- **What a stranger changes and changes back while a unit runs.** A link on the way that led elsewhere for a while, and a file that held
  something else or was another one for a while, are other ones at the end, by their time, and the record is incomplete also where they
  say what they said. So it is where a stranger only gave the file another name or other rights meanwhile, and the unit runs again
  without need.
  - A directory on the way that was moved away, had another one in its place and was moved back is seen by its times. So it is where a
    stranger only gave it other rights or another time (`chmod`, `touch -r`, `rsync -a`), and the unit runs again without need.
    Three cases say nothing by the times: a stranger makes or removes a name in the directory once it is back, and the recorder looks
    only after that; the work itself gave the directory other rights or another time; and the file system does not say when a
    directory last changed. Then it is seen only where the unit came to that directory for the first time in between, or asked in between
    for the names in it.
    Where names come and go there all the while, a look can fall between the two times of one change. So a time of a change in the same
    tick of the clock as the look, with a later name at the next look, is taken for such a change: a stranger's move or new rights in
    that tick go unnoticed where a name comes there right after.
    On an overlay, the first write below a directory from below copies an entry of it into the layer on top and puts back its time of
    the last write, so only its time of a change moves, as with a move. A move also gives the directory above a new time of a change.
    So where that one is older than the look before, and the work itself made, wrote or took away something in an entry that is newer
    than that look, it is no change. A stranger who gave the directory other rights meanwhile goes unnoticed there.
  - A directory in which the work is, or that it has open, is still the same one for the work after somebody moved it or took it away. A
    new run looks for it by its name and can find another one. So the record is incomplete where a call goes from such a directory.
  - Goes unnoticed: a name that came to a listed directory and went, or went and came back; and something that was there for a while
    where the unit found nothing. There the record compares what was found and not when it changed.
  - Where the unit itself, or another unit of this recorder, gives the file another name or takes one away, its time changes too. If a
    stranger changes the file and changes it back while such a call is on its way, and sets the time of the last write back as well,
    that goes unnoticed.
  - It is no such change where the unit itself, or another unit of this recorder, gives the file another name or takes that name away.
    Two recorders that run side by side are strangers to each other there.
- **A write that goes on behind the time of its file.** A file gets its time as a `write` begins. So at the first look at a
  file of a stranger the recorder asks the kernel, by a lease, whether somebody has it open for writing or mapped so. If so, it
  reads the file then and again at the end, and the record is incomplete where the two are not the same. Where they are the same,
  the content is the answer, also if the file is still open. No digest is kept for the time of such a file, since its content can
  change after the unit too and leave the time. For the moment of that question, some microseconds, a stranger who opens the file
  for writing waits, and one who opens it with `O_NONBLOCK` is refused.
  - What changes behind the time and changes back between the two reads, while the work reads it in between, goes unnoticed.
  - The kernel tells only the owner of a file and who has `CAP_LEASE`. A file of somebody else counts as written to for ten
    seconds after its time and one more for each 4 MB of it. A single write that takes longer, or one through a map, goes unnoticed.
  - That nobody has the file open is so on ext4, XFS, Btrfs and tmpfs. On overlayfs it leaves out who closed the file and has it
    mapped, so there a file counts as written to for 60 seconds after its time, which is when the kernel has put such a write on the
    disk. Where that layer is in memory, on any other file system, and where the kernel can't be asked, a file counts as written to
    until its digest was the same in two reads at least a minute apart. `src/nobody.rs` says how each case is told from the others.
  - Who maps a file for writing after the look moves its time with the first change of a page. On `tmpfs`, and on a mount that
    `virtiofs` or the like brings in, that is not always so. So on any file system but ext4, XFS, Btrfs and F2FS there is no
    answer where somebody has the file open for writing at the end and nobody had at the look. If that one has let go of it by
    then, or another unit read the file before and its digest is known, such a change goes unnoticed.
  - A writer on another machine that shares the mount is seen only by the time of the file.
- **A stranger who writes to what a unit wrote.** What a unit wrote itself, or opened to write there, is no question of it, so nobody waits
  for the clock there. If a program outside the work changes that file before the unit reads it back, the record does not say so.
- **Who comes to the unit.** If a program outside the work sends something to a server or a socket that the unit opened, or writes into its
  named pipe or into a terminal that the unit made (`/dev/ptmx`), the unit reads that and the record does not say so. It is the same
  where such a program puts its own server in the place of the unit's in the instant after the unit made it.
  Nobody comes there where the recorder is started in a network of its own (`unshare --map-root-user --net`, with `lo` up) and the
  unit has its sockets and pipes in a directory that no other user may enter. A terminal of its own can only be opened by the same user
  and by root.
- **A stranger who writes to a file in the instant before the unit moves it or writes to it.** The recorder looks before the kernel makes
  a call. Where the unit takes away or moves what it did not make, the recorder asks afterwards what the kernel gave. So it notices that
  somebody took the file away in between, or put one where none was. The kernel does not say what was in the file by then. If a stranger
  writes to it between that look and the unit's own `rename` or write, the record still says what was in it before. So its result can be
  kept wrongly once somebody puts that back.
  Say a unit runs `mv d/f d/q; cat d/q`, and somebody outside the work writes to `d/f` right before the kernel moves it. Then `cat` shows
  the new text, but the record says what `d/f` held before. Once `d/f` holds that again, the result is kept, and a new run would show the
  old text. Where the stranger puts another file at `d/f` instead, the unit runs again.
  Where the unit makes what was not there, the recorder asks afterwards too, before the unit goes on. An empty file is what the unit
  would have made, whoever made it. Anything else that somebody made first is a gap (`moved`).
- **What comes in by a copy of standard output or standard error.** Either can be a socket or a terminal, and then it can be read from as
  well. A read from descriptor 1 or 2 is a gap. One from a copy that `dup` made of it is not seen.
- **A second question over a netlink socket.** A program asks for the interfaces as the C library does, and later for something else over
  the same socket, such as the routes, with `write` or with `send` and no address. No call stops there, so its result is kept though the
  routes are others. The C library and Go close the socket after the one question, and no program is known that does this. One that
  does can open a second socket for the other question, which is a gap then.
- **A change of the network while another unit is open, on gVisor.** That kernel tells nobody of it. There a request that the recorder does
  not see (one without an address) is none for the others. Say one unit takes an interface up and down again
  while another one lists the interfaces: the record of the second says what was so before. Only root may do that. Such a unit has to run
  alone.
- Where the work mounts something or takes another root (`mount`, `chroot`, `pivot_root`, `open_tree` and the like, `setns`), a path
  does not mean to it what it means to the recorder, which reads paths from outside. That is the gap `namespace`. Each unit that is
  open then or begins later in the recording has it too, whatever it asks: a process keeps what it opened and where it is for its next
  unit, and can hand a directory to another one. So one such call, as the sandbox of Chrome or `bwrap` makes, ends the reuse for all
  later units of the same recording.
