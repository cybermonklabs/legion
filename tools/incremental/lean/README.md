# leanplug: builds Lake projects

`leanplug` builds the modules of a Lake project, and compiles again only those that used something that has changed.
After an edit inside a proof, for example, it compiles that module and not the modules that use the theorem.

The Lake of the same toolchain decides in the same way for most modules, and the compiled files (`.olean`, `.ilean`, `.c` and the like) are those of `lake build`, byte for byte.
`leanplug` is for a project where you want one of these too:

- one store of results for several checkouts, so that the second one compiles only what differs;
- a module compiles again when a file changed that its own Lean code read, whether or not the `lakefile` names that file;
- after a change is taken back, the earlier result comes out of the store;
- less time and much less processor time for deciding what has to compile.

It needs a Lean of [sjawhar/lean4](https://github.com/sjawhar/lean4/releases) that writes two short records beside each `.olean`, Linux, an x86-64 processor, and Rust to build it.

## Run it

In this directory (`tools/incremental/lean`), once, where `TOOLCHAIN` is the unpacked directory of that Lean:

```sh
cargo build --release
./build.sh TOOLCHAIN programs/lakeside.lean
```

Then for each build:

```sh
LAKESIDE=$PWD/.lake/build/bin/lakeside PATH=TOOLCHAIN/bin:$PATH \
  target/release/leanplug run --store STORE --root PROJECT [MODULE...]
```

- `STORE` is a directory where the results are kept. It is made if it is not there, and may lie outside the project.
- `MODULE` is a name such as `Garden.Basic`. Without one, `leanplug` builds the modules of the default targets.
- `leanplug --help` has the other options and what each exit status means.

`lakeside` is a small program on Lake's own code, which says what Lake knows of the project: its modules, flags and import lines.

You can also use `lake build` in the same tree, before or after `leanplug`, but not at the same time.
Neither takes over what the other one compiled: a module that you edited compiles once in each, and the first `lake build` in a tree that only `leanplug` has built compiles every module.
What `leanplug` has a result for, it still keeps after a `lake build`.

## What it does not build

`leanplug` makes modules, and the native libraries that modules load.
For anything else that `lake build` would make, such as a program, it prints one line and does not make it.

A module fails, with the reason, in these cases:

- Its library names `dynlibs` or `plugins` of its own, or it loads native code of a library that has `moreLinkObjs` or `moreLinkLibs`, or whose package has an `extern_lib`.
- Its library or package needs targets that are built first (`needs`, `extraDepTargets`). `needs` may name an `input_file` or an `input_dir` that is there.
- Two libraries have the module and compile it in different ways.
- Its package lies outside the project's directory.
- A directory of its outputs lies outside the project's directory, as `buildDir = "../build"` puts it. Two checkouts beside each other then share it, and `lake build` in one replaces the other's `.olean` files.
- A directory of its outputs has `..` after a link. Lake writes the files where the file system goes up from the link, and the importers read them where the text leads, so `lake build` fails there too.

Modules that import each other stop the whole build.

## When a module compiles again

While Lean compiles a module, it notes which *keys* the compile looked up in the imports.
A key stands for one thing that a module can give to others: a declaration by its name, an instance, a notation, an attribute.
For a module `M`, the keys that its compile looked up are its `.qkeys`, which go into the store. `M.qcontrib`, beside `M.olean`, says what `M` itself gives under each key, as a digest.
Below, *a module below `M`* is one that `M` imports, directly or through other modules.

A module compiles again if one of these has changed since its last compile:

- its source, its flags, the environment, the options of its library, or the toolchain;
- what the imports give under a key that its compile looked up. A key that is gone, or is there for the first time, has changed;
- the order of two imports that both give something under such a key;
- a file or directory that its own code looked at: its content, or what this user may do with it;
- the native code that its compile loads.

**After any change of what a module below it gives** (its `.qcontrib`), a module compiles again in these cases, since its keys do not say all that it read:

- It begins with `module`.
- Its library is compiled to native code.
- Its compile ran out of heartbeats.
- Its code, or that of a module below it, read the tables of the imports in a way that notes no key, such as a loop over all of a table's raw entries, or found something there that has no digest, such as an `IO.Ref`. So one such module low in a project concerns all above it.

After a build, `leanplug` prints how many of the modules that compiled in it each of these reasons concerns.

**In every build** a module compiles again if its code used something that `leanplug` cannot look up again:

- the variable `PATH`, `LEAN_PATH` or `LD_LIBRARY_PATH`;
- a device, a lock on a file, or a file below `/proc`, `/sys` or `/dev`;
- another program, except the toolchain's own `cadical` (`bv_decide`);
- size, time or kind of a file, or the real path behind a link (`metadata`, `isDir`, `realPath`, `walkDir`);
- a file that is there and that it could not open;
- a file or directory that it wrote, made, renamed or removed, except temporary ones with a random name.

`lake build` keeps some modules that `leanplug` compiles again: those of the last list while nothing changed, those of a library whose `precompileModules` changed, and a module whose source changed only from LF to CR LF or back.

## Modules that write files for each other

Code that runs in the compile of one module can write a file, and code in another module can read it, with no import between the two.
The module that writes compiles in every build.
After the compiles, `leanplug` looks again at each file that a module had looked at.
If one has changed, it decides about all modules a second time, and no third time:

- A module that was kept until then compiles in the same build.
- A module that had already compiled waits for the next build, and a line says so: `NAME: PATH changed after it had run, and nothing starts twice in one run for that: the next run starts it`.
- The same holds where the file changed during the compile (`changed while it ran`), or after that second decision (`changed after all had been decided once more`).

A module compiles twice in one build only if another module's output that it had read, such as the `.olean` of an import, was replaced by a different one after that.
It never compiles three times, so a build always ends.

## Native code

With `precompileModules`, `leanplug` makes each object and each shared library with the C compiler and the linker that Lake would use.
A recorder watches the tool and every program that it starts, and notes each file that they read or looked for.
The result is kept as long as all of these files, the command and its environment are the same.

- If the recorder could not see all that the tool did, the step runs again in the next build.
- C code that a module loads can open a file while the module compiles, and nothing notes that. Name such a file in the library's `needs`, as an `input_file` or `input_dir`, and the module compiles again when it changes.

## The toolchain

A toolchain is known by the files in its manifest.
If one of them has other bytes, it is another toolchain, and all modules compile for it once.
`leanplug` prints which file it was.
When the old file is back, the earlier results hold again.

If somebody writes to the toolchain during a build, a line at the end names the file, and the next build compiles again the modules that ended after that.

## Several checkouts with one store

Paths inside the project are kept relative to its root, so a result from one checkout serves another.
Each checkout makes these for itself:

- a module whose code looked at a file in the project's directory;
- a native step with the project's whole path in an argument or in its output, or with an argument that can hide a path there (`-gz`, `--compress-debug-sections`, `-flto`);
- a native step with a program other than the C compilers and linkers of GCC and LLVM, such as `ccache` or a script, or with one that lies outside the directory where the C compiler is installed. `leanplug` prints which one.

## How far you can trust it

A kept result can differ from what a build from nothing would make if:

- the code of the compile goes by the clock, by random numbers or by the number of its process;
- another process writes into a temporary file of the compile while it runs;
- C code that a module loads opens a file that no `needs` names;
- a compiler wrapper passes something from one step of a build to another in a file that it hides from both, such as a shared options file that the second step overwrites;
- a program that is named like a C compiler, and is none, writes the project's place into its output in a form of its own, and another checkout takes that output.

`lake build` keeps the module in the first three cases too.
In the fourth, Lake's answer depends on the wrapper.
Lake never keeps a step whose tool is a script outside the toolchain's native-tool bundle: it builds that step again in every build.
It keeps a step whose tool is a machine-code program, such as `ccache`, because the program's identity binds the step, and so it keeps the module in that case too.

**`leanplug run --check`** looks for keys that Lean failed to note.
Each compile then writes a second, full record with every answer that it got, and at the end Lake's own code asks each of these questions again.
It needs a second program: `./build.sh TOOLCHAIN programs/lakeside.lean programs/answers.lean` makes it too, and `ANSWERS=$PWD/.lake/build/bin/answers` names it.
It cannot find what is in neither record, so nothing from the list above.

A module that fails makes the exit status 1, unless there is a `fault`.

| Word | What it means | Exit status |
|---|---|---|
| `fault` | An answer has changed and the module was kept, or its short record lacks a question of the full one. | 3 |
| `unchecked` | The module has no full record, for example because it was built without `--check`. | 4 |
| `unknown` | Lake cannot say whether an answer still holds. | 4 |
| `partly` | The module was kept, and no record holds all that it can depend on: its library is compiled to native code, its compile ran out of heartbeats, a module below it read past the notes, or a module of the toolchain changed. | 4 |
| `needless` | A module compiled although every answer was the same. The reason stands beside it. | 0 |
| `unlike` | Such a module compiled to something else, so the full record lacks something too. Read this one, although the status is 0. | 0 |

## Work on it

`INCREMENTAL_PROFILE=1` prints one line of JSON with the time and the number of each kind of work.
The kinds overlap; only their `own_ns` add up.

**Names in the code.** A *unit* is a module or a native step, and a *question* is one thing that a unit depends on.
The engine (`../engine`) keeps the results and decides, and this plug-in tells it what the units and the answers are.
`src/rule.rs` has the keys of a compile, `src/heads.rs` what no key says, and `src/native.rs` the native steps.
`../Incremental/Seen.lean` proves the rule for keys and for the order of imports, provided that the records are right.

**Another answer about a path that a module can change** has to say on what it rests, so that the engine can compare that.
It also needs a test in which two modules read the path and one that imports them writes there.

**Files with `module`** load only a part of each module below them. A narrower rule for them has to cover three more things, which a compile learns and no key says:

- what the import merges: the same theorem in two modules, which such a file sees as an axiom;
- what the import runs: the initializers of modules that are there only for their code;
- what the import loads: with `Elab.inServer`, all code below, also behind a private import.

**Tests.** `cargo test` runs those that need no Lean. Those in `test/` need the toolchain, and each says at its top how to run it:

- `run_edits.py` builds two made-up projects after each of many edits, and compares every file and message with a build from nothing.
  It fails too if a program compiled what Lake rightly kept.
  A program with a planted fault (`--control`, `faults.py`) has to be found, or the run fails.
- `walks.py` puts random edits one on top of the other, and `check_edits.py` tries `--check` on the same edits.
- `surroundings.py` changes what lies beside the modules: files, rights, environment, packages. It also kills builds. Run it as a user other than root.
- `two_checkouts.py`, `toolchain.py` and `run_native.py` cover the sections above.
