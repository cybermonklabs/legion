# Safe reuse

A tool that builds, tests or compiles can keep each result and use it again later.
This package says when that is safe, and proves it: a result that is used again is the one that a run today would give.

While work runs, its tool notes each thing that the work looks at and what it finds: a file and its content, a setting, a file that is not there.
The tool uses an earlier result again only when everything in its notes is found the same today.
If something could not be noted, the work runs again.

## What to read

`SafeReuse/Rule.lean` holds the rule, what it relies on and what is proved of it.
It is the only file that a person has to read to know what is claimed.
`SafeReuse/RuleProof.lean` holds the proofs.

The questions, the answers and the results are the caller's own types.
Nothing here records, looks anything up, stores or runs.

## What a tool must do

The proof relies on two things that no proof covers, so a tool must test them:

- **Its notes are complete.**
  Each thing that a run looked at is in the notes, with what that run found, or the tool says why the entry may not be used.

- **What it says it finds today is true.**
  Where it cannot tell, it says that it does not know.
  "Nothing is there" is an answer, and it is not the same as "not known".

A list of what is found today can hold two answers to one question.
`Tool.check` refuses such a list, and the tool then runs the work.

## Cases

`cases.json` holds small cases as plain data, for a program in any language.
Its first key says how to read them.

- `rule` holds cases with the right verdict, each with the wrong rule that it catches.
  A program that decides must give each verdict.

- `tool` holds mistakes that a tool can make around a right rule, such as a question that the recorder misses.
  Each makes the rule use a result that it should not.
  A tool plants each one in its own records and shows that its own tests see it.

## Build and use

`lake build` in this directory checks the proofs, that each statement has one, that none needs an axiom beyond those of Lean's own library, and that the rule gives the verdict of each case.

Another Lake package takes the rule with this in its `lakefile.toml`, and `import SafeReuse`:

```toml
[[require]]
name = "safe-reuse"
git = "https://github.com/cybermonklabs/legion"
subDir = "tools/safe-reuse"
rev = "<commit>"
```

`SafeReuse` needs nothing but Lean, and its files are `module`s, so a `module` can import them.
