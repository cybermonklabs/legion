# Incremental

A tool that builds, tests or compiles can keep each result and use it again later.
This package says when that gives the right result, and proves it: a result that is used again is the one that a run today would give, if the tool does its duties below.

While work runs, its tool notes each thing that the work looks at and what it finds: a file and its content, a setting, a file that is not there.
The tool uses an earlier result again only when everything in its notes is found the same today.
If something could not be noted, that result is not used again.

The field is incremental computation, and the method is called dynamic, fine-grained dependencies.
[Caching Function Calls Using Precise Dependencies](https://vesta.sourceforge.net/doc/pubs/pldi-00-04-20.pdf) (Heydon, Levin and Yu, PLDI 2000) states this rule in words in its section 3, for the Vesta build system.

## What to read

`Incremental/Rule.lean` holds the rule, what it relies on and what is proved of it.
`Incremental/Seen.lean` holds a second rule in the same way, for work that uses a small part of something large.
A person has to read only these two files to know what is claimed.
`Incremental/RuleProof.lean` and `Incremental/SeenProof.lean` hold the proofs.

The questions, the answers and the results are the caller's own types.
Nothing here records, looks anything up, stores or runs.

## What a tool must do

The rule cannot check the following.
A tool has to bring it about by how it works, and to test that it does.

- **The same answers always give the same result, and the work ends.**
  What else can change the result has to be noted too, or stay as it is: the version of the work itself, a clock, a random number, the order in which threads run.
  Only the result that is kept is covered, not what the work does beside it.
- **No unit needs a terminal.**
  A plug-in and its units have none, also where somebody starts the engine at a prompt, so a result is the same there and in a job.
  A tool on its own can hand its work the terminal of the prompt: a test that opens `/dev/tty` passes under `go test` there and fails under the engine.
  With `--terminal` the units have the terminal of the engine, and a result is kept only where there is one again.
- **Nothing that a unit starts has to outlive the run.**
  The engine ends all that is still there of a plug-in when the run ends, whether somebody watches or not, also what left its parent and its session.
  What has to live longer, such as a server for many units, is started outside of the units and of the plug-in, and the plug-in names it as something that the unit uses.
  This holds on Linux x86-64, also where the engine is killed: a process between the engine and the plug-in sees to it.
  It does not hold where that process itself is killed, as by a plug-in that kills its own parent.
  Then the plug-in ends with it, the run fails and says why, and no result of the units that were open is kept.
  But what the plug-in had started before can stay.
  On other systems a process that left the session of the plug-in can stay, and where the engine is killed nobody ends anything.

- **The notes are complete.**
  Each thing that the run looked at is in the notes, with what that run found, or the tool says why the entry may not be used.

- **What the tool says it finds today is true, all at one moment.**
  Where it cannot tell, it says that it does not know.
  "Nothing is there" is an answer, and it is not the same as "not known".

A list of what is found today can hold two answers to one question.
`Tool.check` refuses such a list, and the tool then runs the work.

### For work that uses a small part of something large

Such work sees a list of questions with their answers, and looks there under keys, such as names.
Its run says which keys it used, and a plug-in says under which keys two answers give something else.
The result is used again only when the run used none of these, and when no two answers that give something where it looked changed places.
Two more things have to be so:

- **The run says each key that it looked under, also where it found nothing, and whether it used the list itself.**
  Where it puts together what several keys give, the rule has to count these keys as one for answers that changed places.

- **The plug-in names each key under which the two answers do not give the same, also one that is gone.**
  Nothing but the question and its answer decides what is under a key.

Two keys that are written as one number can cost a run, and never a wrong result.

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
For the second rule, `IncrementalCheck/Seen.lean` shows on a small language that a result is used again rightly, and that the rule is wrong without any one of its reasons to run.

`Incremental` needs nothing but Lean, and its files are `module`s, so a `module` can import them.
Another Lake package takes it with this in its `lakefile.toml`, and `import Incremental`:

```toml
[[require]]
name = "incremental"
git = "https://github.com/cybermonklabs/legion"
subDir = "tools/incremental"
rev = "<commit>"
```

Lake then clones all of this repository.
A project that does not want that copies `Incremental/Rule.lean` and `Incremental/RuleProof.lean` as they are, and `Incremental/Seen.lean` and `Incremental/SeenProof.lean` too if it uses the second rule.
Beside the copy it writes the commit they came from and the SHA-256 of each file, and one of its own tests compares the files with those hashes, so nobody changes the copy in place.
To update, it copies the files from a newer commit and writes the new hashes.
