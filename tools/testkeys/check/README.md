# Checks that do not use testkeys

`testkeys` gives each test a key, and since INFRA-9656 a key to each constant-named subtest as well.
A list the tool produced cannot witness the tool, so each check here answers one of the tool's questions from outside it.
`subtestnames` and `silentnames` import the standard library alone, and nothing under `github.com/sjawhar/legion/tools/testkeys`.
Keep it that way: an import of the tool's own packages would make the check agree with the tool by construction.

- `subtestnames` reads a package's source and prints the test names its test binary reports.
- `silentnames` lists the constant subtest names in a package's source that `testkeys keys` prints no line for.

## subtestnames

```bash
cd tools
go run ./testkeys/check/subtestnames [-json] <dir>...
```

Each directory is a package directory under a module. One line comes out per name, with tabs between the fields:

| line | means |
| --- | --- |
| `<dir><TAB><name>` | the test binary reports this name |
| `<dir><TAB>?<test><TAB><file>:<line><TAB><reason>: <expression>` | the line can report names this list leaves out |

A refusal names the test under which the unknown names appear; that field is empty where no test the program follows reaches the line.
The file is relative to the working directory when it lies under it.
With `-json` each line is one object instead, with the fields `dir`, `name`, or `parent`, `where` and `reason`.
A directory that cannot be read is named on standard error and the others still print; the exit status is then 1.

### What it prints

- Each top-level `TestX(*testing.T)` and `FuzzX(*testing.F)` of the package's two test packages, internal and external.
- Each `ExampleX` that states an output. An example with no output never runs, and no benchmark runs, so neither is a name.
- Each constant-named subtest: a call of `(*testing.T).Run` whose name is a constant expression, which the test always makes exactly once.

A constant expression is whatever `go/types` folds, so a typed constant of the package, a constant of another package and a concatenation of them all count.
The name is put through the rules of `testing`: `rewrite` turns a space into `_` and a rune `strconv.IsPrint` refuses into its quoted form, and `unique` numbers a name that is already taken.
That counter is keyed by the whole full name, so `t.Run("a")` registering `b` and a sibling `t.Run("a/b")` make `T/a/b` and `T/a/b#01`, in the order the test registers them.

### How far it follows a test

The program walks each test's body in the order it runs, and from there the body of every function it calls that can lead to a call of `Run`, in whichever package of the test binary that function is.
It follows a call of a function or a method of a concrete type, a call of a function literal, a function-typed variable that holds one literal and is never reassigned, and the body a `Run` call names rather than writes out.
It carries the `*testing.T` through parameters and through a plain alias such as `u := t`, so a helper that takes the test registers under the test that called it.

Only a package that imports `testing` keeps its function bodies, since only such a package can name the type of a subtest's body; a package that does not is type-checked for its declarations alone.

### What it refuses

A refusal is a line the program will not decide. It means the run can report names this list leaves out, not that the line registers nothing.

- The name is not a constant.
- A condition, a case, a loop, or a `go` or `defer` statement decides whether or how often the call runs.
- The caller of a function value decides whether it runs, so the program reaches the body without knowing how often.
- The receiver's test is not known, as when the `*testing.T` comes out of a field.
- The call goes through an interface method, which any type with that method can answer.
- A function that can register subtests calls itself, which the program enters once and then refuses.
- A fuzz target's seed corpus names its subtests.
- No test the program follows reaches the call at all.

A refused call may have taken a name, so the names after it are refused too: the one name it could have taken when the program could read it, and every name under that test when it could not.

### How it is tested

`main_test.go` holds a fixture module and, beside each case, the names a real `go test -v` run of that fixture reports.
Those names are the ground truth. When you add a case to the fixture, write the fixture out, run `go test -v ./...` in it, and take the names from that run; never from this program's own output.
Every name the run reports must either be printed or lie under a refusal that names its file, its line and its reason.

```bash
cd tools
go vet ./testkeys/check/... && go test ./testkeys/check/... -count=1
```

## silentnames

```bash
cd tools
go run ./testkeys keys ../packages/envoy/githubrate | go run ./testkeys/check/silentnames [-tags LIST] ../packages/envoy/githubrate
```

`testkeys keys` prints a line for each constant subtest name in the source, with its key or the reason why it has none.
This program lists each name of the directory that no line holds, as `<file>:<line><TAB><name>`, and its exit status is then 1.
It goes by syntax: a constant string that a call gives to a method named `Run`, or beside a function literal that takes a `*testing.T`.
So it also finds a name that `testkeys` did not understand.
Each place needs a line of its own, so one line never stands for two places: a line counts for a place where it names the same place, or where it is the name of a subtest that ends with the constant names of the calls of `Run` around the place, each with any number that `testing` adds to it, and begins with the place's own test where those calls register with the test function's own test.
