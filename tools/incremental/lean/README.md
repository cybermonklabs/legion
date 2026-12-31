# The Lean plug-in

`leanplug` lets the engine beside it (`tools/incremental/engine`) build a Lean project.
A module compiles again only when something that its last compile asked has another answer.
An edited proof, for example, compiles its own module again and not the modules that only use the theorem.

It needs the Lean of [sjawhar/lean4](https://github.com/sjawhar/lean4), whose `lean` writes down what each compile asked (`--qtrace`) and what each module gives to others (`--qcontrib`).
The plug-in is written on the code of that Lean's own build tool, Lake: Lake says which modules there are, how each is compiled, and what the answers are.
The engine does the rest: the order, the decision, the records and the store of outputs.

Each result says which checkout made it, by the whole path of its root (`root` in the record's `by`), so that path is in the store.
It does not decide whether a result holds: another checkout with the same store takes it as one of its own.
It is there for one line: where you changed a file of a module that the project does not have any more, that file stays, and each build says `<path>, which a result of <module> left, stays: somebody changed it`, since Lean can find it.
Checkouts that were made one after the other at one path count as one there, so the line can name a file of yours for a module that only the older one had.
A file with the very bytes that such a module left goes, as before.

## Build and run

```sh
./build.sh TOOLCHAIN programs/leanplug.lean
PATH=TOOLCHAIN/bin:$PATH LEAN_SYSROOT=TOOLCHAIN \
  incremental-engine run --store STORE --root PROJECT -- .lake/build/bin/leanplug CACHE
```

`PROJECT` is a Lake project.
`CACHE` is a directory for an index of the toolchain, which takes about a minute to make and is then read from there.
Each build of the plug-in makes its own, of up to 720 MB, and removes the one before it.

## How a question is answered

A unit is a module, and the module is also who asks: nearly every answer depends on what that module can see.
Two questions stand in for all of them.

- `sees M` is the module's standpoint: the modules that it can see, in order, with how each is imported.
- The answer for all is what the project's modules give under a question, whoever asks.
  It is one for the whole project.

Lake computes an answer from these two alone, so while both are the same, the engine asks nothing else (`LeanPlug/Sees.lean`).

Lake's answers leave two things out that decide about a compile. The plug-in adds them to its answers and to `sees M` (`Beyond` in `LeanPlug/Sees.lean`):

- **Names from code.** With `meta import`, Lean loads the compiled code of a module, and of all that this one imports for itself alone.
  The code lists every name that was compiled. `M` may declare none of them again, though Lake answers that nobody has them.
- **What each import loaded itself.** Two modules may declare one name only if they state the same. Lean does not check two that one import of `M` loaded both.
  So `M` can fail to compile when an import drops one of its own, while `M` still sees the same modules.

To list what a module sees takes time for each module below it, and there are thousands.
So `sees M` rests on a third question, `graph M`, which the plug-in finds from the direct imports of `M` and from what it found for each of them (`LeanPlug/Below.lean`).
It makes the whole list only for a module that it compiles, or that the engine has to ask itself.
Where `M` has names from code, `sees M` also rests on `below M`, since `graph M` says nothing of what a record holds.

The answers for all rest on one more question, `records`: which records the project's modules have.
A build changes few records, so the engine asks for all these answers again only then, and not after each module.

All answers to one request are of one state of the project.
The plug-in reads all sources and records again when the engine asks for the units.
At any other request it reads the records again that the engine may have put back since the last one, before it answers.

After each compile the plug-in works out every answer again from the records of the imports, and compares it with what the compile saw.
Where they differ, the record is called incomplete and is never used.

Where a command runs out of heartbeats, Lean no longer says what of the imports counted.
Such a module itself asks `below M`: every byte of what is below it.
It is then kept as long as nothing there changed, which is when `lake build` leaves it alone.

## Where a compile writes

Each compile writes into a directory of its own below `.lake/build/leanplug`.
The plug-in puts the files in their places when the compile has ended.
When its input ends, the plug-in ends at once.
A `lean` that still runs then writes into its own directory only, and the next plug-in removes it.

The directories for `.olean` and `.c` files are places of the engine: `lib <package>` and `ir <package>`.
So after another `buildDir`, `leanLibDir` or `irDir` the engine puts the kept files into the new directory, as Lake does.

Lake also writes the setup of each compile (`ir/<module>.setup.json`) and the times of its commands (`lib/lean/<module>.qtimes`) beside the outputs.
Nothing reads them there: Lake writes the setup anew for each compile, and reads the times from the compile's own directory.
No record names them, so the plug-in leaves both in the compile's own directory.
A build directory of an earlier version of the plug-in has them for each module that it compiled.
Those of a module go when it compiles again, except a symbolic link at their paths, which neither Lake nor the plug-in makes and which stays; those of a module that is kept or put back from the store stay, and those of a module that left the project stay until somebody deletes them.
So a module whose compile lists such a directory sees files that a build from nothing does not have; when they go, it compiles again and has what a build from nothing has.
To get there at once, delete them (`.lake/build/ir/**/*.setup.json` and `.lake/build/lib/**/*.qtimes`) or all of `.lake/build`.

What a module that left the project, or an older compile, left below a symbolic link inside `.lake/build` stays: a line names each file, the link and where it leads, and a module that reads such a file runs each time.
Delete those files by hand, or make the link at `.lake/build` itself and not below it.

## When a file of the toolchain changes

Lake trusts the toolchain while each file has the stamp (its place on disk, size and times) that it had when all files were compared with the toolchain's manifest.
After another stamp it reuses no result in a new compile until somebody runs `lean --verify-toolchain`.

The plug-in compares all files itself then, once for each time that one was written.
Where the bytes are the same, it goes on.
Where a file has other bytes or is gone, every module compiles and none is kept.
Lake writes no records in such a compile, and `lean` then gives an `.olean` other bytes, so those files differ from Lake's; all other outputs are the same.
Once the right bytes are back, each module has its result from before.
Where a file can't be read, nobody knows which of the two it is, and each module that would compile fails, with the reason.

After each compile, and before the line that the module ended, the plug-in looks at the stamps of all files again.
If one was written since the build began, the module fails and nothing of it is kept, as with Lake: another Lean may have compiled it.
Modules that end together share one look (`checking_ms` in the counts).

## When a lakefile changes during a run

The run keeps what Lake loaded at its start: the lakefile and the manifest of each package.
The plug-in reads the bytes of each when Lake loads them, those of the root before Lake does.
A file of the root that is not there yet is read after the load, since Lake writes a missing manifest while it loads: the first build of a project without `lake-manifest.json` gives no line.
A file with other bytes at the end of the run gets one line, `leanplug: lakefile.toml changed while this run had it loaded; the next run loads it again`, and the exit status stays as it is.
The same bytes written again give no line.
A file of another package that changes while Lake loads it is not seen.

## What makes it slow

`LEANPLUG_COUNTS=FILE` appends one line of JSON for each run: how many questions the engine asked, and the time in each step.
Where threads work side by side, that is the sum of their times.

Lean never changes a value in place once another thread can reach it.
A `HashMap` or an array that the server holds is therefore copied whole at each insertion: add to it once for a whole batch, not once for each question.
Where many threads add to one table, give each a part of its own (`LeanPlug/Index.lean`), or take a `PersistentHashMap`, of which only a few small nodes are copied (`Numbers` in `LeanPlug/Serve.lean`).
Keep what one thread alone uses out of `Server`, so that no other thread can reach it.

The engine asks a module in the order of its record, and no further than an answer that differs.
So a record begins with the lists of modules, which a changed import nearly always changes.

Before the line that a module ended, the plug-in waits until the clock of the file system has moved past the last write: the engine keeps no result whose files have the time of that line.
That takes some milliseconds at most, and modules that end together share one wait.
`waits` and `waiting_ms` in that line count them; a run that keeps everything has none.

## Native code

Each native step, the compile of a module's C code or the link of a shared library, runs under the engine's recorder (`tools/incremental/observer`), one recorder for each step, and the engine reads its record as that of any run under `--watch`.
The tool's own list of what it read (`-MD`, `--dependency-file`) is only a cross-check: a file that the list names and the record lacks is said on standard error, and the step runs again in the next build.
So does a step that the recorder could not start or did not see whole; its outputs are made as Lake makes them all the same.

A step whose programs learned where the project lies, from the current directory or a whole path below it, holds in that checkout alone, unless each such program is a C tool whose use of the directory is known, no argument hides a path in the output (`-gz`, `--compress-debug-sections`, `-flto`), and the output holds neither the project's path nor its real path.
Those tools are the drivers (`gcc`, `cc`, `g++`, `c++`, `clang`, `clang++`, with a target before the name and a version after it), the compiler proper (`cc1`, `cc1plus`), the assembler and the linkers (`collect2`, `ld.bfd`, `ld.gold`, `ld.lld`, `lld`), where the step's C compiler is installed, each by the name of the program that ran: gcc and ld write the directory into the output as it is (`DW_AT_comp_dir` of `-g`) or not at all.
Any other program, a script or a wrapper such as `ccache` for example, can use the directory without a trace of it in the output, so its step runs again in another checkout; the plug-in says on standard error which program that was.
A compiled program that somebody names like one of these tools, and that writes where it runs into its output in another form, is not noticed.
What the plug-in does to start a step's tool, before that program runs, is not the step's.

Where an argument asks the tool for code for the processor of this machine (`-march=native`, `-mtune=native`, `-mcpu=native`), the step is another one on another processor: its vendor, family, model, stepping, cache size and flags count, as `/proc/cpuinfo` gives them, and not how many there are or how fast they run.
The reason of its run says so: `{"own":["processor","of this machine"]} changed`.
On x86 the tool asks the processor itself, by an instruction and no call of the system, so the record of the step can't say it.

What those tools ask of the machine and write nothing of does not count where no other program ran in the step: how much memory there is, the limits of the process, who runs them and with which mask of rights, whether their errors go to a terminal, and how many processors they may use.
Each of these was changed alone for the objects and links of a large project, and no byte was another one: with gcc 16.2.0 and with clang 23.1.1, each with LLD 23.1. Other versions were not tried, nor the limits for `nice` and for the priority in real time.
The mask of rights changes the mode of the files alone, and Lake makes nothing anew for that.
A limit that is too low lets a step fail, and nothing is kept of that.
All of it counts where an argument brings another program or code into the step (`-wrapper`, `-B`, `-specs`, `-fplugin`, `-Xclang`, `-fuse-ld` with a path, `@file`), and the number of processors with `-flto`.
The names of the machine and of its system count always, and so does the processor where a program reads `/proc/cpuinfo`.
A compiled program that somebody names like one of these tools, and that writes one of these answers into its output, is not noticed.

## What it does not do

It builds what `lake build` builds when you name no target, as far as that is modules: a program counts as the module at its root, with what that imports.
It says on standard error what else `lake build` makes, such as the program itself, and fails if that is all there is.

A module fails here, with the reason, where this plug-in would not build it as `lake build` does:

- its library loads native code that it names itself (`dynlibs`, `plugins`), its package has external libraries that its compile loads, or its native code links objects or libraries beside its modules' own or is made by the LLVM backend;
- its library or package needs targets that are built first (`needs`, `extraDepTargets`); `needs` may name an `input_file` or an `input_dir` that is there, since the engine asks for what a compile reads there;
- it imports a module that several packages have, or the root of a program;
- a default target names it as a module of one library, and an import finds it in another one, which compiles it in another way: `lake build` takes the one that it comes to first, which the names of the importers decide, and this plug-in does not follow that;
- its package lies outside the project's directory.

Modules that import each other stop the whole build, and `lake build` builds the others.

It has no reuse of single commands in a module that has to compile.

**What is never kept:** a module that asks for something that no question of the engine stands for.
That is one of the variables `PATH`, `LEAN_PATH` and `LD_LIBRARY_PATH`, a device, a file below `/proc`, `/sys` or `/dev`, a lock on a file, or a program that the compile starts.
Only after the toolchain's own `cadical` can a module be kept: `bv_decide` gives it a file that the compile made.
A module is not kept either if its compile called a function of the Lean library that reads what is stored of the imports past Lean's own records, for example one that is private there.
The same goes for each module that imports it.
`lake build` keeps such a module while nothing at all changed; this plug-in compiles it each time.
A file or directory that a compile makes for itself under a random name is no input, unless it renames it: Lean does not write down where it went.

**What a kept module can miss:**

- Code that runs during the compile can go by the clock or by random numbers (`IO.monoNanosNow`, `IO.rand`), and then take another way each time.
  Lean writes down what this compile asked, but not that it asked for the time or for a random number.
  So the module is kept until something changes on the way that it took last, and a build from nothing could take the other way and give something else.
  `lake build` keeps such a module too.
  The same should happen where a source catches the error of `bv_decide` after its time limit (`sat.timeout`) and goes on in another way: that is from reading the code, no test has tried it.
  `incremental-engine check --rerun N` compiles up to `N` kept modules again and names each that gives something else this time.
- The plug-in sees that a file is below `/proc` by its path. It does not see it where a link elsewhere leads there.
- A file can change after the compile read it and before the plug-in looks at it, and keep its time, where somebody wrote it through a memory map.
  Lean writes down a digest of the bytes that it read, and the plug-in compares it with the file as it is after the compile.
  Nobody has such a digest of a file that the compile only mapped, looked for or gave to a program that it started, so there the time of the file decides alone.
- An earlier version of this plug-in did not compare those bytes. A module whose own code opened a file that was there compiles once more for that.
  One whose code only loaded a library itself (`dlopen`) does not, since its record does not say that this library came from the module's own code.
  The library is compared from its next compile on. To have it compile now, change its source or withdraw its record (`incremental-engine withdraw`).
- A file that compile-time code writes below the root, such as with `IO.FS.writeFile`, is no output of the module, and the engine keeps nothing of it.
  Where the compile created or removed such a file, the read record that Lean writes for the compile has its path, and the plug-in gives it to the engine only so that a module that asks about that path is decided after this one (`Ran::touched`).
  A write into a file that was there makes the module's record incomplete, so the module compiles each time.
  Neither helps a module that reads the file: where the writer no longer writes it, the file stays, and its reader is kept on it; a build from nothing does not have it.

**What it leaves out of the engine's optional words:**

- `start`: each compile states the whole toolchain as one of its inputs, so there is no file of `lean` to leave out.
- `older` (a unit also rests on what its last runs asked) and `beside` (what it could have used and did not): for the same inputs a compile asks the same questions.
  The exception is the module above that goes by the clock or by random numbers, and nothing that Lean writes down says which modules those are.

## Tests

- `test/run_edits.py` builds a project after each of many edits with one or more programs, and holds what each leaves against a build from nothing: every file, every message and every error.
  The programs are `lake build` in some settings, the engine with a plug-in, and any other command.
  The edits are those of the made-up project `test/garden` (`test/edits.py`), and those of `test/losses.py`.
  It fails where a program left something else than the build from nothing, and where the engine compiled a module that Lake kept, unless Lake kept it wrongly.
  A program with a fault can be named as a control: then it also fails if that program leaves nothing wrong after any edit of some kind.
- `test/losses.py` has the edits after which a module no longer gives its importers something: a name, an instance, a notation, an attribute, or an import.
  Each is a small project of its own, and says which modules have to compile, and why, from what the language says.
- `test/listing.py` compares what the plug-in knows of each module by the short reply of `lakeside` with Lake's own values, in a project with odd names.
- `test/walks.py` makes random edits of these projects, one on top of the other, and holds each against a build from nothing.
- `test/by_hand.py` asks the plug-in without an engine, as the engine's own tests ask of every language.
- `test/controls.py` shows that `test/by_hand.py` can fail: each fault of `test/programs/planted.lean` must fail the check that is there for it.
- `test/toolchain.py` writes to files of a copy of the toolchain, before and during a build, and builds with it beside `lake build`.
  With the fault `trusting` of `test/programs/planted.lean` its check of a file that changes during a build fails.
- `test/midrun.py` changes something while a build runs, after the first module ran or was kept and while another one compiles: a file of the toolchain, `leanOptions`, the source, `moreLeancArgs`, `moreLinkArgs`, the C compiler that `PATH` finds, and the lakefile written with its own bytes.
  The next run has to leave what a build from nothing leaves, and the one after it keeps all; `lake build` is shown beside it.
  A run in which the lakefile changed says so in one line, and one in which it was written with the same bytes says nothing of it; nor do the first build of a project without `lake-manifest.json` and the run after it.
  With the faults `toolchain`, `other-toolchain`, `inputs`, `native`, `lakefile-unsaid`, `lakefile-said` and `lakefile-made` of `test/faults.py`, and with the feature `unseen`, the case of each fails.
- `test/other_place.py` builds a project in one place and then in another: moved or copied with its `.lake`, a checkout of its own with Lake's cache, its artifact cache or the plug-in's store, or a build directory that both share.
  Its modules put what a compile learns of its place into their `.olean` (the current directory, the files of `/proc/self/maps`, `IO.appPath`, `PWD`), and its native code is compiled with `-g`.
  Against builds from nothing in each place it says what each program compiled again in the second place and which outputs hold the first place there; a planted keep must be found wrong, and an output of the plug-in may not be.
- `test/putback.py` changes a file that a step reads while the build runs, and puts it back with the same bytes before the step ends, with its old time of change or without it: the source of a module, before its `lean` reads it and after, the C code of a module, and a header that its C compile includes.
  The next run has to leave what a build from nothing leaves, and the one after it keeps all; `lake build` is shown beside it, and a change that stays is the control.
- `test/gone.py` plays scenes in which modules leave a project: renamed, deleted and back, a person's file or directory at the old place of their outputs, a second checkout from the store, a build directory of an earlier version, `lake build` in the same build directory before and after, and two projects with one store.
  After each run it holds the tree against a build from nothing; with the faults `gone`, `nolook` and `allgone` of `test/faults.py` some scene must fail.
- `test/links.py` puts a person's symbolic links below `.lake` and in the store, and checks that no file of the person's changes.
  A link to a directory (`.lake/build`, a directory of `lib/lean`, `.lake/build/leanplug` on the same file system and on another one, `cache` in the store) has to stay and lead on: the outputs go where it leads, a build from nothing leaves the same, and the next run keeps all.
  Where the link is `.lake/build` itself, the outputs of a module that leaves the project go too; below it (a directory of `lib/lean`) they stay, and a line names each, the link and where it leads, also a file there that the person changed.
  Where `.lake/build` becomes a link after a build, each native step runs once more, as what its record asked on the way to its files has another answer now.
  A module that still imports a module that left the project has to end as in a build from nothing; one that looks for it from compile-time code finds what stays below such a link, and runs each time with a line that names the file.
  A link at the path of one file (an output, `runtime.stamps`) leads to a file that no result had: the output, or the new stamps, takes the place of the link, and the person's file stays.
  The plug-in writes no setup file beside the outputs, so a link at that path stays with the file where it leads, where the module compiles and where its outputs are put back.
  With the fault `copies` (`LINKS_CONTROL`), which copies each output over its path, the cases of a link at an output fail; with `through`, which writes the setup file where a link at its path leads as an earlier version did, and with `clears`, which removes that link when the module compiles, the cases of the setup file fail.
  A case that the engine does not meet yet can be marked open (`OPEN`): it says so in one line, and fails once it behaves in any other way. No case is open now.
- `test/faulty_edits.py` shows that `test/run_edits.py` can fail: with each of these faults, some edit must leave something else than a build from nothing does.
- `programs/replay.lean` decides captured builds of another project from their records, and holds each answer against Lake's.
- `programs/captured.lean` serves the same captured builds as a plug-in, so that the engine decides them itself.
- `programs/viewcost.lean` measures what it takes to find what each module of a captured build sees.
