# The Lean plug-in

`leanplug` lets the engine beside it (`tools/incremental/engine`) build a Lean project.
A module compiles again only when something that its last compile asked has another answer.
An edited proof, for example, compiles its own module again and not the modules that only use the theorem.

It needs the Lean of [sjawhar/lean4](https://github.com/sjawhar/lean4), whose `lean` writes down what each compile asked (`--qtrace`) and what each module gives to others (`--qcontrib`).
The plug-in is written on the code of that Lean's own build tool, Lake: Lake says which modules there are, how each is compiled, and what the answers are.
The engine does the rest: the order, the decision, the records and the store of outputs.

## Build and run

```sh
./build.sh TOOLCHAIN programs/leanplug.lean
PATH=TOOLCHAIN/bin:$PATH LEAN_SYSROOT=TOOLCHAIN \
  incremental-engine run --store STORE --root PROJECT -- .lake/build/bin/leanplug CACHE
```

`PROJECT` is a Lake project.
`CACHE` is a directory for an index of the toolchain, which takes about a minute to make and is then read from there.

## How a question is answered

A unit is a module, and the module is also who asks: nearly every answer depends on what that module can see.
Two questions stand in for all of them.

- `sees M` is the module's standpoint: the modules that it can see, in order, with how each is imported.
- The answer for all is what the project's modules give under a question, whoever asks.
  It is one for the whole project.

Lake computes an answer from these two alone, so while both are the same, the engine asks nothing else (`LeanPlug/Sees.lean`).

After each compile the plug-in works out every answer again from the records of the imports, and compares it with what the compile saw.
Where they differ, the record is called incomplete and is never used.

## What it does not do

- A library that is compiled to native code for Lean to load, plug-ins of Lean itself, and `compiler.postponeCompile`: such a module fails here, with that reason.
- Reuse of single commands in a module that has to compile.

## Tests

- `test/run_edits.py` builds the made-up project `test/garden` after each edit of `test/edits.py` in three ways: with the engine, with `lake build`, and from nothing.
  It compares every file and every message.
- `test/by_hand.py` asks the plug-in without an engine, as the engine's own tests ask of every language.
- `test/programs/planted.lean` is the plug-in with one thing left out on purpose, to show that the tests see it.
- `programs/replay.lean` decides captured builds of another project from their records, and holds each answer against Lake's.
