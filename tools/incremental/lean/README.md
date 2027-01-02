# The Lean plug-in

`leanplug` builds a Lake project.
A module compiles again only when something that its last compile used has changed since.
An edited proof, for example, compiles its own module again and not the modules that only use the theorem.

It needs the Lean of [sjawhar/lean4](https://github.com/sjawhar/lean4), release r27 or r27.2.
`lean --version` does not name the release, but `lean --help` has to name `--qkeys`. The project's file `lean-toolchain` can name another one.
That `lean` writes two short records for each module: what it gives to others, and which of that its compile used.
`leanplug` decides from these two, by the rule of that Lean's own Lake.
The engine (`tools/incremental/engine`) is a library in it and keeps the results in a store.

Each result says which checkout made it, by the whole path of its root (`root` in the record's `by`), so that path is in the store.
It does not decide whether a result holds: another checkout with the same store takes it as one of its own.
It is there for one line: where you changed a file of a module that the project does not have any more, that file stays, and each build says `<path>, which a result of <module> left, stays: somebody changed it`, since Lean can find it.
Checkouts that were made one after the other at one path count as one there, so the line can name a file of yours for a module that only the older one had.
A file with the very bytes that such a module left goes, as before.

## Build and run

You need Linux, that Lean unpacked in a directory, Rust 1.98 or newer, and a C compiler as `cc`.
Give `TOOLCHAIN` the directory that holds `bin/lake`, and `PROJECT` the one with the lakefile.
`STORE` is a directory for the results, outside the project and one for each project; `leanplug` makes it if it isn't there.
All three are whole paths, and the commands below use them:

```sh
TOOLCHAIN=/path/to/lean
PROJECT=/path/to/project
STORE=$HOME/.cache/leanplug/my-project
```

Build the two programs once, in this directory:

```sh
cargo build --release
./build.sh "$TOOLCHAIN" programs/lakeside.lean
```

Then build the project with them, also from this directory, as often as you like:

```sh
LAKESIDE="$PWD/.lake/build/bin/lakeside" PATH="$TOOLCHAIN/bin:$PATH" \
  target/release/leanplug run --store "$STORE" --root "$PROJECT"
```

- Keep `STORE` the same each time: with another one everything compiles again.
- Without the name of a module it builds all modules that `lake build` builds. `target/release/leanplug` alone names the options.
- It prints one line for each module, and for each file of native code: `ran` with the reason, `kept`, `restored` (put back from the store) or `failed` with the error.
- With `--decisions FILE` it writes the same into that file as JSON, one line for each: what became of it, why, and for a kept one the run that made its result, by the name that this run has in the store. It gives the time of that run, or, where a later run stated anew what the result rests on, the name and time of that later record, by which it held. The head of `src/decisions.rs` lists the fields.
- It does not print warnings and other messages of a module that compiled well, such as what `#eval` gives. They are in `.lake/build/lib/lean`, in `NAME.log.json`.
- A line such as `4 modules compile again whenever something below them changes` counts modules that compiled in this run and for which the two records are not enough. They compile again also after an edit below them that changes no more than a proof. The reason stands at its end: the module has the `module` header, its library has `precompileModules`, or its compile ran out of heartbeats somewhere, for example.
- It ends with 0 if every module has a result, with 1 if one has none, and with 2 if it could not do its work.

## In place of `lake`

The program `target/release/lake` takes Lake's own commands, so that people and scripts go on to type `lake build`.
Put it with `leanplug`, `lakeside` and, for a build service, `farside` into one directory, and that directory first in `PATH`.
`LAKE_PACK_LAKE` holds the path of Lake itself, such as `$TOOLCHAIN/bin/lake`.

`pack.sh TOOLCHAIN OUT` puts the four programs into one archive, `OUT/lake-pack.tar.gz`, for the Lake of that toolchain. It takes about a minute, and under half a minute for another toolchain when the crate is built already.
A pack fits one Lake only. With any other, its `lake` says so in one line and Lake runs; make a new pack then.

- **`lake build`**, with modules, source files, libraries or no target, goes to `leanplug`. It prints the lines that Lake prints, among them the warnings of modules that were kept, and ends with Lake's exit status.
- **Every other command goes to Lake**, with the same arguments: `lake exe`, `lake clean`, `lake lean`, a target such as `+Garden.Num:olean`, or a build with an option that `src/bin/lake.rs` does not list. So does a build that `leanplug` can not do or in which it fails itself. Lake compiles again what `leanplug` compiled, or takes it from its own cache.
- **`lake env lean FILE`** goes to Lake too. Where the files of an import stayed on the build service, they are brought here before, as the last build of this checkout left them. That build writes them down in `.lake/build/leanplug-last.tsv`.
- One line on standard error says which of the two did a build: `lake: this build runs with the pack (leanplug ...)`, or `lake: Lake itself runs this build: ` with the reason.
- Why each module compiled or was kept is in `.lake/leanplug-last-build.txt` after the build.
- The results are in `$LAKE_CACHE_DIR/leanplug`, or else in `~/.cache/leanplug`.

These lines differ from Lake's: after an error there is no `trace:` line with the command, the second number in `[3/12]` is another one, and of modules that import each other only the circle is named.

## After a build: `lake build`, programs and the editor

The `.olean`, `.ilean` and `.c` files and the shared libraries that `leanplug` leaves have the same bytes as after `lake build`, but Lake finds no trace of its own work there.

- **Plain `lake build` is always right.** It makes every module that `leanplug` ever compiled once more, or takes it from Lake's own cache (`~/.cache/lake`, which all projects share), with the same result. `leanplug` keeps everything after that.
- **`lake build --old` compiles none of them.** Use it only right after `leanplug`: it goes by the times of the files, and after an edit that `leanplug` has not built it can leave the modules above that one old.
- **Programs:** `leanplug` makes none. `lake build --old NAME` right after it compiles the C code of the modules and links it. That was tried up to the link, which fails with `lake build` too on the machine of the trial.
- **The editor** has to find the script `editor/lake` of this directory before Lean's own `lake`. Otherwise, once `leanplug` has compiled something, a file above it shows "Imports are out of date and must be rebuilt", and "Restart File" has Lake compile again what the file imports.

So put `editor` first in its `PATH`; the script finds Lean's `lake` by `TOOLCHAIN`.
Start the editor from this directory like this, here VS Code. Close it first if it is open already:

```sh
export TOOLCHAIN STORE
PATH="$PWD/editor:$PATH" code "$PROJECT"
```

- A file then opens without a compile of what it imports. Lake writes `.hash` files beside the outputs, which `leanplug` does not read.
- After an edit in an imported module, "Restart File" has `leanplug` build the imports. An error in one of them is shown in the file.
- This was tried with a program that sends the messages of an editor (`test/editor.py`), and not yet in VS Code or another editor. One that does not look for `lake` in `PATH` will not find it.
- Arguments for the server that the lakefile names (`moreGlobalServerArgs`) are not passed on.

## Empty the store

The store only grows: every result of every edit stays in it.
This line empties it:

```sh
flock "$PROJECT" rm -rf "$STORE"
```

- It waits until a build of this project that runs now has ended, and a build that starts meanwhile ends with `another engine works in …`.
- It removes the store and nothing else. The next build compiles all modules again and fills a new one.
- Without `flock`, a build that runs at that moment can end with an error. The next one is right again.
- The lock is that of the project, so give each project a store of its own.
- There is no way to remove only the old results: `incremental-engine collect` refuses this store and removes nothing. After a part of the results is gone, a build of single modules could keep an old one wrongly.

## Where a compile writes

Each compile writes into a directory of its own below `.lake/build/leanplug`.
The plug-in puts the files in their places when the compile has ended.
It reads each file that `lean` wrote right after `lean` ended, before it waits for the lock of the module, and tells the engine the digest of its bytes (`left`); the store keeps an output only where it reads those bytes at its place.
A write by somebody else after that read fails the module in that build, as the modules that import it rest on what its `lean` left: the build names the module and says `its output olean is not what its run left there: … something else wrote there meanwhile`, nothing that imports the module compiles in it, and the build ends with 1. The next build compiles the module again, and what imports it.
`lean` reads back each `.olean` part that it wrote (the `.olean`, and for a `module` file also `.olean.server`, `.olean.private`, `.ir.sig` and `.ir`) and puts its SHA-256 into its contribution record. The plug-in holds what it read right after `lean` ended against that record. A part with other bytes was written by somebody after `lean` wrote it: the module compiles once more in that build, as a module does whose import somebody wrote while it compiled. After 8 tries the build fails it, says that its new file is not what `lean` wrote, and compiles nothing that imports it.
On the build service the plug-in holds the digests that the service names against the same record, also of files that stay there. Where one differs, the service runs the compile once more, past its stored results, and where that differs too the module fails, with the name of the file.
A file that came from the build service is not read for that: what its compile left there is the digest that the service's answer names, against which the client checked the file as it put it there. The log of the compile, which the plug-in writes itself after that, is read right before it goes to its place.
It also looks at each file right after it came to its place, and a compile that imports the file holds it against that look.
When its input ends, the plug-in ends at once.
A `lean` that still runs then writes into its own directory only.

The next build removes each such directory below the project whose plug-in has ended.
A native step writes beside its output (`<output>.<process>.<count>.tmp.<ending>`), and so does a compile whose own directory is on another file system; what a killed build left of that goes when a later build writes such a file in the same directory.
What a killed build was writing into the store or its `cache` stays there, below `scratch` or under a name with the number of its process: nothing reads it, and it goes with the store.

Two builds can share these places: a package inside the project that is built alone, or two builds of one checkout.
They take Lake's lock files, so they also keep out a `lake build` beside them: `.lake/build/stage/<module>.lock` for the files of a module, and `.lake/build/stage/native/<path>.lock` for the output of a native step at `.lake/build/<path>`.

- A compile takes the lock of its module before it clears the old files, and holds it until the engine has its record. Then the old files go, and the new ones come.
- To put a result back, a build tries the lock. If another build holds it, the engine asks again later. To keep a result, a build writes nothing and takes no lock.
- A compile checks the files of its imports before `lean` starts, and holds the files that `lean` says it loaded against that. After a compile that failed, it looks at all of them once more. If another build wrote one of them or took it away meanwhile, the compile publishes nothing and the module is decided again: first the engine looks at what it kept and puts back what is not as it holds it. At its next try the module takes such a file only if it is still as it found it, and its record then asks for the bytes of it; any other module that is handed the file comes back by itself. From the second try on, a compile holds the locks of its imports from outside the project, and of its own modules that another build wrote, so that nobody writes them while `lean` reads them. It waits up to 5 seconds for them. Before each try it pauses for a moment by chance, so that two builds with other versions of one import do not put it back in turns until both fail. After 8 tries the module fails and says why.
- Only the compiles wait for a lock; the engine never does. So two builds that each wait for the other can not stop each other. After 5 seconds of waiting for one lock, a build says which one it waits for, once.

The directories for `.olean` and `.c` files are places of the engine: `lib <package>` and `ir <package>`.
So after another `buildDir`, `leanLibDir` or `irDir` the engine puts the kept files into the new directory, as Lake does.

Lake also writes the setup of each compile (`ir/<module>.setup.json`) and the times of its commands (`lib/lean/<module>.qtimes`) beside the outputs.
Nothing reads them there: Lake writes the setup anew for each compile, and reads the times from the compile's own directory.
No record names them, so the plug-in leaves both in the compile's own directory.
A build directory of an earlier version of the plug-in has them for each module that it compiled.
Those of a module go when it compiles again; those of a module that is kept or put back from the store stay, and those of a module that left the project stay until somebody deletes them.
So a module whose compile lists such a directory sees files that a build from nothing does not have; when they go, it compiles again and has what a build from nothing has.
To get there at once, delete them (`.lake/build/ir/**/*.setup.json` and `.lake/build/lib/**/*.qtimes`) or all of `.lake/build`.

## When a file of the toolchain changes

The files of the toolchain are the ones that its manifest lists.
Where one was written since all were compared with the manifest, `leanplug` reads it once; with the same bytes nothing compiles.

With other bytes, or without one of the files, it is another toolchain.
All modules compile for it, and a line names the file and how many modules compiled because of it.
Their results are kept, so the next build compiles nothing, and neither does the first one after the file is back.

If a file of the toolchain is written while a build runs, the build goes on.
A line at its end names the file and says how many modules the next build compiles again, since another Lean may have made them.

## When a lakefile changes during a run

The run keeps what Lake loaded at its start: the lakefile and the manifest of each package.
The plug-in reads the bytes of each when Lake loads them, those of the root before Lake does.
A file of the root that is not there yet is read after the load, since Lake writes a missing manifest while it loads: the first build of a project without `lake-manifest.json` gives no line.
A file with other bytes at the end of the run gets one line, `leanplug: lakefile.toml changed while this run had it loaded; the next run loads it again`, and the exit status stays as it is.
The same bytes written again give no line.
A file of another package that changes while Lake loads it is not seen.

## Where the time goes

`INCREMENTAL_PROFILE=1` in the environment prints one line of JSON at the end: the time and the count of each kind of work.
The README of the engine says what stands in it.

## Native code

Each native step, the compile of a module's C code or the link of a shared library, runs under the engine's recorder (`tools/incremental/observer`), one recorder for each step, and the engine reads its record as that of any run under `--watch`.
The tool's own list of what it read (`-MD`, `--dependency-file`) is only a cross-check: a file that the list names and the record lacks is said on standard error, and the step runs again in the next build.
So does a step that the recorder could not start or did not see whole; its outputs are made as Lake makes them all the same.

A step whose programs learned where the project lies, from the current directory or a whole path below it, holds in that checkout alone, unless each such program is a C tool whose use of the directory is known, no argument hides a path in the output (`-gz`, `--compress-debug-sections`, `-flto`), and the output holds neither the project's path nor its real path.
Those tools are the drivers (`gcc`, `cc`, `g++`, `c++`, `clang`, `clang++`, with a target before the name and a version after it), the compiler proper (`cc1`, `cc1plus`), the assembler and the linkers (`collect2`, `ld.bfd`, `ld.gold`, `ld.lld`, `lld`), where the step's C compiler is installed, each by the name of the program that ran: gcc and ld write the directory into the output as it is (`DW_AT_comp_dir` of `-g`) or not at all.
Any other program, a script or a wrapper such as `ccache` for example, can use the directory without a trace of it in the output, so its step runs again in another checkout; the plug-in says on standard error which program that was.
A compiled program that somebody names like one of these tools, and that writes where it runs into its output in another form, is not noticed.
What the plug-in does to start a step's tool, before that program runs, is not the step's.

## On a build service

Where `LAKE_REMOTE_EXEC` names a build service, the modules compile there, as with `lake build`.
All other settings are Lake's too, such as `LAKE_REMOTE_EXEC_TOOLCHAIN` for the image and `LAKE_REMOTE_EXEC_SYSROOT` for the toolchain in it.
It needs one more program, which sends the requests through Lake's own client:

```sh
./build.sh "$TOOLCHAIN" programs/lakeside.lean programs/farside.lean
```

Give its path as `FARSIDE="$PWD/.lake/build/bin/farside"`, beside `LAKESIDE`.

The request for a module is the one that Lake sends, so `leanplug` takes from the service what `lake build` compiled there, and the other way round.
A line at the end says how many modules the service compiled and how many results it had.
Without `--jobs`, as many modules compile at once as Lake has requests out (`LAKE_REMOTE_EXEC_MAX_REQUESTS`, 256).

- C code and shared libraries are made there too, by the requests that Lake sends for them.
- With `LAKE_REMOTE_EXEC_LAZY=1` the files of a module stay on the service, as with Lake. Only what the next build reads comes to your machine: what the compile used and what its importers can use. Any build with `--files`, or without that variable, brings the other files too: `leanplug run --store … --files` for the modules that you name and all that they import. Each file is checked by its SHA-256 before it gets its name. Lake's client starts a process of its own for each such file, which signs in and opens a connection, so this is slow where the files of a large project stayed there. To have all files here anyway, build without that variable: then they come with the compile.
- No file says which files stayed there: the record of the module or the native step does, in the store, each with its SHA-256. A compile or a native step there is handed each file that it imports by the digest of the result that the build keeps, puts back or made, never by what lies at the file's place: another build beside it can put a file of another version there at any time, or take one away. The size of a file comes from the store too, and a file that goes from your machine by its path is the store's copy, with the same bytes. Lake's client checks them before it sends the file. What a run asks of such a file, and so what its record says of it, is of that same result. Where the store lost its copy of a file, or has other bytes there, what lies at the file's place stands in for it if its bytes have the digest that the record names.
- If something else writes at the place of a module's file or of a native file between the moment when it came there and the engine's read of it, the module or step fails and says which file that was. Its importers were handed the file that the service made, so the result can not be kept under the other one; the next build makes it.
- A file that came here earlier, as with `--files`, stays at its place while the module is kept, also where its result says that it stayed on the service. It goes when the module compiles or comes back from the store, and `--files` puts the right one there.
- Versions of the plug-in from before that wrote beside each place what had stayed on the service (`.there`). What their stores and build directories hold is made once more, or comes from the service once more, and nothing reads those files: they stay until somebody deletes them.
- Such a build keeps a module without asking the service whether it still has the files. When it has lost one that somebody needs, the module or the native step that made it runs there again, and a line at the end says of how many that was so. If that compile gives other files than before, the old result can not be used any more. Then `leanplug` asks the service for the files of every result that the build can keep, 256 in a question, withdraws each result that has lost one, says so, and begins once more in the same command, as Lake does. A service that clears space loses many files at once, and this one question finds them all. It begins again only once: a file that is lost after that fails the module that needs it, and the next build makes it anew. A module or step is made again only once in a build too: if the service loses its files once more before the build ends, what needs them fails with its name, nothing of that is kept, and the next build makes them.
- No module ever compiles on your machine because the service does not answer. With `LAKE_REMOTE_EXEC_FALLBACK=fail`, the default, the build fails and says why, and with `wait` it waits.
- A compile that runs out of memory there runs again on a larger worker, up to the class in `LAKE_REMOTE_EXEC_MAX_MEMORY`. `leanplug` does not remember which one a module needed, and Lake does. Name such a module in `LAKE_REMOTE_EXEC_LARGE_MODULES`.
- A module that looks at a file that nobody handed over, one that its library does not name in `needs`, does not find it there. It compiles in every build, and a line names the file. So it is with Lake.
- A library whose `needs` names a directory, or a file outside of its package, fails with the reason.
- The first build after you go from your machine to the service compiles everything, and so does the first one back: the Lean there runs with other system libraries, and that counts as another compiler. Both results are kept, so later changes between the two compile nothing.
- If the image is not named by its digest (`sha256:…`), every module compiles in every build, since another image can have that name tomorrow.
- `--check` works on your machine alone.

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
- Root can change the access rights of a directory that belongs to root while a compile runs, and then the compile found other rights than the next one will.
  The plug-in sees such a change only in directories of other users: those of root count as unchanged.
  That is from reading the code, no test has tried it.
- The plug-in sees that a file is below `/proc` by its path. It does not see it where a link elsewhere leads there.
- A file can change after the compile read it and before the plug-in looks at it, and keep its time, where somebody wrote it through a memory map.
  Lean writes down a digest of the bytes that it read, and the plug-in compares it with the file as it is after the compile.
  Where the file is longer now than what the compile read, the digest says nothing of the rest, which can have come after the read. There the time of the file decides, as below: a map does not make a file longer, and a write or a truncation moves its time.
  Nobody has such a digest of a file that the compile only mapped, looked for or gave to a program that it started, so there the time of the file decides alone.
- An earlier version of this plug-in did not compare those bytes. A module whose own code opened a file that was there compiles once more for that.
  One whose code only loaded a library itself (`dlopen`) does not, since its record does not say that this library came from the module's own code.
  The library is compared from its next compile on. To have it compile now, change its source or withdraw its record (`incremental-engine withdraw`).
- Somebody else can write into a file of an import while the build runs, before the plug-in hands it to the compile.
  The plug-in sees that by the file's time of a change, which the kernel sets: it takes that clock when it begins, from a file in `.lake/build/leanplug`, and keeps what it saw of each file that the build made or put back.
  A build directory on a network file system can have another clock, and there such a write can be missed.
  A write into a file that a running `lean` has mapped can reach the compile, and `lean` does not say so. So the plug-in looks at the files that it handed to compiles once more before the engine writes the records of those compiles: where somebody wrote into one after a module was handed it, the record of that module is not used, and the module compiles once more in that build. From then on it looks itself right after its compile, before a module that imports it starts, and compiles again where somebody wrote there once more. After 8 tries it fails: the build names it and ends with an error, and nothing that imports it compiles. The store has no record of a compile before that look, so a build that is killed leaves none, and another build at the same store finds none.
  Not seen: a link or a whole directory that is exchanged for one with older files, and a write in place with the old time put back while no build runs; no build of this plug-in or of Lake does that, and `lake build` does not notice it either.
  And a write into a new `.ilean` or `.c` between the end of `lean` and the plug-in's read of the file right after it (on the build service: before the service takes the digest of the file), as the contribution record has no SHA-256 of these; and a write into an `.olean` part between `lean`'s write of it and its own read of it. A write into an `.olean` part after that read of `lean` is found by the record, as above. A write after the plug-in's read, or into a file after it came from the build service, is found too: the build fails the module and names its file, nothing that imports the module compiles in it, and the next build compiles the module.
  `lake build` of r27.14 and of r27.16 keeps a write into the new `.olean` of a module in two ways: after Lake hashed the file and before the file goes to its place, with the artifact cache on, and as the module's `lean` ends, before Lake reads the file, with the cache off. In both, a module that imports it compiled against the written bytes, and Lake gave that result again in the next build and in a second checkout with the same Lake cache, also where the written module itself was built again and right.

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
- `test/editor.py` opens files as an editor does, with `editor/lake` in the place of `lake`.
- `test/named.py` builds modules by their names, among them one that no default target needs, and compares all files with those of `lake build`.
  Its control, with Lake itself, has to say that the imports are out of date.
- `test/service.py` builds a project on the build service that `LAKE_REMOTE_EXEC` names, with `leanplug` and with `lake build`, and with `leanplug` on your machine, and compares all files.
  It also shows that the service has each result that `lake build` left there, and it fails if an option that no build had before finds one.
  With `--blobs`, files of the service get other bytes or are cut: none of them comes to your machine, and a later build makes them again.
  One build is killed while it writes down that a native file stays on the service: the next one may leave nothing of that.
- `test/listing.py` compares what the plug-in knows of each module by the short reply of `lakeside` with Lake's own values, in a project with odd names.
- `test/walks.py` makes random edits of these projects, one on top of the other, and holds each against a build from nothing.
- `test/toolchain.py` writes to files of a copy of the toolchain, before and during a build, and builds with it beside `lake build`.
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
  A link to a directory (`.lake/build`, a directory of `lib/lean`, `.lake/build/leanplug` on the same file system and on another one, `cache` in the store) has to stay and lead on: the outputs go where it leads, a build from nothing leaves the same, the next run keeps all, and the outputs of a module that leaves the project go there too.
  Where `.lake/build` becomes a link after a build, each native step runs once more, as what its record asked on the way to its files has another answer now.
  A module that still imports a module that left the project, or looks for it from compile-time code, has to end as in a build from nothing, with a link to the directory of that module's files and without one, and may not be kept.
  A link at the path of one file (an output, `runtime.stamps`) leads to a file that no result had: an output takes the place of the link, and where nothing takes its place, the link stays and one line names it and where it leads.
  At the path where Lake writes the setup file of a module the plug-in writes nothing: a compile removes the link, and where outputs are put back it stays.
  With the fault `copies` of `test/faults.py`, the case of a link at an output fails.
  A case that the engine does not meet yet is marked open (`OPEN`): it says so in one line, and fails once it behaves in any other way.
- `test/at_once.py` runs two builds at once: in one checkout, in two checkouts with one store, with one of them killed while its `lean` runs or while it puts files in their place, with two versions of one module, and with a package by path that another build compiles anew meanwhile, also with `module` files, with 12 importers decided at once, with native code of both versions in one place, with files that another build takes away, puts in place or leaves after a kill where those of a result stay on the build service, with a download and a file sent to the service that another build or a change meets, with two versions of a dependency side by side 20 times, with a store and a build directory that the version with notes wrote, and with 20 checkouts at once.
  Another case changes a file that a library needs (`[[input_file]]`) while a module reads it, beside a second checkout with other bytes in it; on a build service the library needs that file alone, as the service takes no directory that a library needs.
  On a build service, the package inside the project builds without the service while the project's build is stopped right after it took the package's file away, where its own stays on the service: a file of another version can lie there, no compile may take it, and `--files` has to bring the right one. A note that the version with notes wrote is put beside the files of another version: nothing may read it.
  In one more case the package's build compiles one version of a module on the service, which takes the files of the other version away, and is stopped right before its first file comes to its place; the project's build puts back the other version and is stopped right after that, and the package's build then puts its file there and is killed. The project's build has to end well, with the messages that a build from nothing of its sources gives, or name what failed.
  In another, the `.olean` of another version lies in the place of a kept module's while a build takes the digests of its files, and the right one comes back before the build looks at it: the importer has to say the right version, as the digests come from the record and not from the file there. A module that comes back from the store with its files on the service, while an importer compiles in the same build, leaves nothing to compile in the next build. With `LAKE_REMOTE_EXEC_LAZY=1` two checkouts bring the files of the build service at once. A store and a build directory that the version with notes wrote (`--old`) are built by this version: on a build service it makes or brings each result once more, and the notes harm nothing.
  Each checkout has to hold, after its last build, what a build from nothing of its sources leaves, and the build after that compiles nothing; a second build in the same checkout may only refuse to start. With `--with` and the variables of `LAKE_REMOTE_EXEC`, the modules compile on the build service.
  Where one build waits for the lock of a module that a stopped build holds, the case lets the stopped build go first and checks both. In `import-gone` the project builds here and the package on the build service, with one store and the same sources: the package's build puts its files of a module in place while the project's build compiles that module and then an importer of it, and the project's build has to end well. In `kept-import-held` the case itself puts another `.olean` of a kept import in place and holds its lock, as another build's publication does, while 12 importers compile two at a time: none may compile with that file. In `swap-at-put-back` the case renames the `.olean` of another version over a module right after the store put it back, as `cp` and `mv` do, without a lock, and the importers that the build then compiles here may not hold what that file gave them.
- `test/swapped.py` builds on the build service, or on your machine, while a second process puts the files of another good build in the place of those of the project, all the time and wherever one lies: those of modules, C files, object files, libraries and lock files. In one round it also puts files where none lies, in three it spares those of one kind, whose results the store then keeps, and in ten it waits by chance before it swaps a file again, from 400 to 25 ms on average: with few swaps the builds end well and keep what they made, and with many the short gaps are hit. A build that it disturbs has to end well, or to name what failed and keep nothing false of that. After that each file has to be that of a build from nothing, and each record has to name the outputs that a build from nothing has for the same questions and answers. It is `UNKNOWN` where no file of some kind was replaced or no record could be compared. Linked programs are not covered, since `leanplug` makes none. On your machine no planted fault has made it fail so far, so there `test/at_once.py` says more.
- `test/import_writes.py` writes into the `.olean` of an import while a project builds: in place, with its old time of change put back, as a new file, with other bytes of the same size and the old time of change or a new one, and without a changed byte; before the build, once the engine started the module that imports it, before that module's `lean` starts, while that `lean` has the file mapped, and while the file goes to its place. Where that `lean` read other bytes, the build is also killed, or held while other builds run beside it, right before its records are written, and that `lean` also reads other bytes at the first compile of the module, at the first two, or at each, while a module above it compiles on such a result and has to be right at the end. A build in the directory of a package that the project requires by its path cannot see that held window: it compiles the package's modules itself, as it does not take the records of the project's build of them (`bounce-swap-package-build`).
  It also replaces all files of a module by those of another project while a third module compiles, from outside and from that module's own code.
  The build in which the write came has to end well or name what failed, the next one has to leave what a build from nothing leaves, and the one after that compiles nothing. Cases that the engine does not meet yet are marked open (`OPEN`), as in `test/links.py`.
  One case has no write, and no write may be seen: two modules whose files the store keeps as one file, one of them put back while a module that imports both compiles.
- `test/damage.py` damages files of the store, of the build directory and of what both keep for the next build, stops a build with SIGKILL or with a full disk at a chosen write or rename (`test/reads/halt.c`), and brings files back with old times or from another place.
  The next build has to end well or to name what failed, and then to leave every file and every message of a `lake build` from nothing; the one after it compiles nothing, and without the build directory all comes from the store.
  A damage that no build came to is UNKNOWN. In the case `control`, the comparison has to find another byte in each kind of file.
- `tests/*.rs` run with `cargo test`, and with Bazel, one target for each file: `bazel test //tools/incremental/lean:rule_test`, for example.
  There `tests/programs/stand_in.rs` stands in for `lean`, `lakeside`, Lake and the C compiler.
- `tests/real/one_proof.rs` runs with a real Lean: r27.2 of sjawhar/lean4 with a later Lake, which `leanplug_lean` in `MODULE.bazel` holds to the SHA-256 of its two archives.
  It builds `lakeside` with that Lean as above, then five modules of `test/garden` with `lake build` and with `leanplug`, and both have to leave the same files.
  Then it changes one proof in `Garden.Num` and builds again: `leanplug` has to compile that module alone and keep the other four, and the files have to be the same again.
  No public release holds that Lean, so the target is `manual` and CI does not run it.
  It needs the two archives in one directory. On 30 CPUs it takes about 40 s the first time, as Bazel unpacks the Lean, and 14 s after that:

  ```sh
  bazel test --repo_env=LEAN_RELEASE_MIRROR=file:///path/to/dir //tools/incremental/lean:one_proof_private_lean_test
  ```
