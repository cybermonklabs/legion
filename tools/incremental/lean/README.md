# The Lean plug-in

This crate decides which modules of a Lean project have to compile again.
A module compiles again only when something that its last compile used has changed since.
An edited proof, for example, compiles its own module again and not the modules that only use the theorem.

So far it holds the rule alone, as a library for the engine (`tools/incremental/engine`).
The programs that build a project with it come with the next changes.

It reads two short records that the Lean of [sjawhar/lean4](https://github.com/sjawhar/lean4) writes for each module, in the releases r27 and r27.2:

- the contribution record (`.qcontrib`): what the module gives to those that import it, with a digest for each thing that can be asked of it,
- the key record (`.qkeys`): what its compile asked of its imports, without the answers.

## The rule

Two contributions of a module, the old one and the new one, give the keys of what is another thing now.
A module that imports it compiles again if one of these is among the keys that its compile asked for.
This is the rule by which that Lean's own Lake decides.

The rule errs to one side: what it cannot tell counts as used.

- A compile that searched an index, or that asked something that this version does not know, counts as using all of its imports.
- A record that is damaged, or of another version, is an error and never a reason to keep a result.
- The rule holds for a file without the `module` header, which loads all of each module below it. Who builds a file with that header has to compile it again after every change of its imports.

| File | What it does |
| --- | --- |
| `src/dec.rs` | reads the bytes of the records, and hashes a name as Lean does |
| `src/contrib.rs` | reads a contribution record |
| `src/keys.rs` | reads a key record |
| `src/rule.rs` | says what a compile used, and where two contributions differ |
| `src/node.rs`, `src/lists.rs` | a module with its imports, and the list of what it sees |

## Tests

`cargo test` runs them, and Bazel runs each file as a target of its own: `bazel test //tools/incremental/lean:all`.

`tests/rule.rs` makes small projects out of records, changes one thing at a time or many at random, and holds what the rule says against the answers themselves: a compile whose question has another answer now has to compile again.
With `--features planted` the rule forgets what a module no longer gives, and the tests in `lost` have to fail.
With `--features blind` it finds no difference at all.
