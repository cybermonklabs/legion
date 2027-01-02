# The plug-in for Go tests

`gotests` runs the tests of Go packages and keeps each result until something that the tests used is another one.
`go test` keeps or runs a package as a whole. `gotests` decides for about ten neighbouring tests at a time, which share one process.
So after an edit of a function, only the processes run again in which that function ran.

The process itself says what it used.
`gotests` builds the test program from copies of your source in which each function first sets one byte, and from copies of a few files of Go's own packages.
They note which functions ran and which files, directories, links and variables the process asked for, from its first statement to its last.
Your files stay as they are.
The engine (`tools/incremental/engine`) keeps the results and compares.

## Build and run

You need Linux on amd64 or arm64, Go and Rust. In the root of this repository, with `BIN` a directory for the two programs:

```sh
(cd tools && go build -o "$BIN/gotests" ./incremental/gotests)
(cd tools/incremental/engine && cargo build --release --bin incremental-engine && cp target/release/incremental-engine "$BIN/")
```

Then, in the root of your module, as often as you like:

```sh
"$BIN/incremental-engine" run --store "$HOME/.cache/gotests/my-module" -- "$BIN/gotests" ./...
```

The store holds the results. `gotests` keeps what it knows of your source, and the built programs, in `.incremental/gotests` of the module; `-keep` names another directory.
Both can be deleted at any time, and then everything runs once more.
Beside that it makes one link to your Go in `~/.cache/gotests`.

Each line of the output is one process of tests, by its package and its first test, and says whether it was kept and, if it ran, what had changed.
`gotests -list ./...` prints which tests share a process.
A test that the program itself leaves out, as where its `TestMain` sets `-test.skip`, passes here as it does with `go test`, and the line says how many such tests there are.
`-says <file>` writes for a program what a run or a status tells a person at its end: for each process its tests, the commit of its run and the changed code that they can reach and that did not run in it, or why nobody knows that.
A test that failed in two runs after each other gets a process of its own, `<package> <test> alone` in the output, so that its neighbours can be kept without it.
Once it passes alone, `gotests` runs it with them in one process as well, and only then it counts as passed. In the next run it shares their process again, which then runs once.
`gotests -help` names all options. You need these first:

- `-tags` and `-race`, as with `go test`.
- `-maker`, where the tests of a package copy something that one test makes first, such as a prepared database. Add `-made` with a command that lists what is there now.
  Without it, all tests that copy it run again whenever the maker does.
- `-set <package>=<name>=<value>`, for a variable that only the tests of one package get, such as where a program is that only they start. A value for `PATH` comes before the others.
  After another value, all tests of that package run. `-arg <package>=<argument>` does the same for an argument of its test program, as `go test -args` gives it.
- `-where`, for variables and files that only say where something is, so that another port or another machine runs nothing again.
  In a container `/etc/hosts` holds its name and address, and every test that opens a network connection reads it: `-where /etc/hosts -where /etc/resolv.conf` lets results serve in the next container.
  The price: a test that looks up a name by these files is not run again when they change.
  Nothing is left out that you do not name here. At the end of a run `gotests` says which of these names the processes asked for, and how many did.

## When one process of tests runs

It runs again when one of these is another one than in its last run:

- What the compiler made of a function that it ran, with the constants, types and first values that such a function uses.
  An edit in a function that it did not run does not count, and neither does one that leaves the same instructions, such as a comment or another name for a variable inside a function.
  Another name for a function or a type does count, for the functions that name it.
  The compiler can make something else of a function after an edit elsewhere: it builds small functions into those that call them, and by that it also
  decides what goes on the heap. Then the function counts as changed. A test sees it when it counts allocations with `testing.AllocsPerRun`.
  `gotests` reads this out of the files that the compiler left, and looks for each part that it takes in the built program. A part that the program does not
  have in the same way counts as changed in each new program, and `gotests` names it with the reason. A variable that `-ldflags=-X` sets is such a part.
- A file, directory or variable that it asked for. This holds from the start of the process to its end.
  Of a directory only what it asked for counts: all names after `os.ReadDir`, those that fit the pattern after `filepath.Glob`, and none where it only made or looked for a name of its own there.
  What it made where nothing was, and removed again, does not count. What another process made or changed there while the run went on is the first of the cases below.
- A line number or the name of a function without a name, where the process was told of one, such as in a stack.

Of some processes nobody can know all that they used. `go test` takes no notice of these things either, so `gotests` then keeps the result as `go test` does: while the built test program is the same file and everything that the process itself noted is the same.

- Something outside of the project that changed while the run went on, such as a directory in `/dev/shm` that the test beside it made and removed. `gotests` notes what is there when the last process of the run has ended. Where the next run finds something else, somebody changed it in between, and the process runs again.
- A file outside of the project that it found, did not make itself, and that was not there all the time. Where the file is one of the project, the process runs again.
- What the system says of itself and is another thing each time, such as `/proc/net/tcp` or `/proc/uptime`. What can be compared, such as `/proc/cpuinfo` and the settings below `/proc/sys` and `/sys`, counts by what it says.
- What a program used that a test started.

At its end `gotests` says how many kept processes rest on this, a line for each kind. A process that asked for a name that is not UTF-8, or for more than its record holds, runs each time, and has such a line too.

Packages that have no tests are compiled together, as `go test` does it, and again when a file changes that one of them is made of.
In the list they are one line, `packages without tests`, and that line names each one that does not compile.

## When all tests of a package run

- The first time, and once after each change of `gotests` itself.
- After a change of code that runs before the first test: an `init` function, the first value of a package's variable, or the order in which packages start.
- After a change of the Go version, of the version of any module in the program, of the build's tags or settings, of `-timeout`, of `-parallel` or of what `-set` and `-arg` give the package.
- After a change of `GODEBUG`, `GOGC`, `GOMAXPROCS`, `GOMEMLIMIT` or `GOTRACEBACK`, because Go reads them in each program.

An edit that leaves the built test program the same file runs nothing, such as one in a function that the linker leaves out.

A package of yours with C or assembly code is built each time, because nobody lists the files that the C compiler and the assembler read.
The tests of each program that holds such a package are kept only while the built program is the same file.

## Times of files

`go test` runs a package again when a file that it read has another time, even with the same content. In a fresh checkout every file has a new time, so there it runs all of them.
`gotests` compares the content, the kind, the rights and where links lead. It compares the time of a file only for a process that asked for it, with `ModTime` or with `Sys` of what `os` says of the file.
It knows such a file by the last part of its name, so another file of that name that the process looked at counts too.
Where the program gave that name itself to an open file (`os.NewFile`), or calls `syscall.Fstat`, the times of all files of the project count that the process looked at.

| What changed | The test asks for the time | `go test` | `gotests` |
| --- | --- | --- | --- |
| the time of a file, and not its content | yes | runs | runs |
| the time of a file, and not its content | no | runs | keeps the result |
| the time of a file, and not its content | only for another file | runs | keeps the result |

## What it does not notice

A kept result can be wrong after one of these changes, and `go test` keeps it too:

- A file that only another program reads, which a test started. A process that started a program is kept only while the built test program is the same file and everything that the process itself noted is the same.
  The file of the started program counts too, so a new `git` runs the tests again that start it. What that program reads is not known.
  In three packages where we counted, this holds for 35 of 774 processes, 5 of 7 and 1 of 132.
  Where a test starts its own test program again, the files and variables that this one asks for count too. Where the test gives it other variables and leaves out those that it has itself, nobody hears it, and it is like any other program.
- What another program left in the shared directory for temporary files. Each process gets an empty one of its own in `TMPDIR`.
- A variable that a test sees only by going through all of them with `os.Environ`, or that only another program reads, which a test started.
- A file that code opens with a system call of its own, past the packages `os` and `syscall`. `golang.org/x/sys/unix` does that.
- What C code asks for while it runs: files, variables and shared libraries.
- The extended attributes of a file, which `syscall.Getxattr` reads.
- What a server answers, the time, random numbers, the number of processors, what the system says of a single process (`/proc/self`), and devices. A setting below `/proc/sys` or `/sys` counts by what it says.
- An edit in the module cache or in Go's own source.

Other things to know:

- `google.golang.org/protobuf` reads a part of its own program at the start, and by that puts more or fewer spaces into its texts, so that nobody relies on them.
  Under `gotests` it always puts the same ones. Otherwise each edit would run every test of a program that holds it.
  A process that reads its own program in another way is kept only while the program is the same file.
- `gotests` does not run `go vet`, which `go test` does first.
- Ten tests share a process, so a test that leaves something behind in a variable can change the next one, as in `go test`.

## What it notices and `go test` does not

Each row is a small package whose test prints what it found. Then only that one thing was changed.
`go test` is the one of Go 1.27.3.

| What the test uses | `go test` after the change | `gotests` after the change |
| --- | --- | --- |
| a file, read inside a test | runs | runs |
| a file, read by `TestMain` before `m.Run` | keeps the old result | runs |
| a file, read by `TestMain` after `m.Run` | keeps the old result | runs |
| a file, read by an `init` function | keeps the old result | runs |
| a file, read for the first value of a variable | keeps the old result | runs |
| a file, read after `TestMain` went to another directory | keeps the old result | runs |
| a variable, `os.Getenv` for a first value | keeps the old result | runs |
| a variable, `syscall.Getenv` inside a test | keeps the old result | runs |
| a directory, listed by an `init` function | keeps the old result | runs |
| a link, `os.Readlink` inside a test | keeps the old result | runs |
| whether a directory can be made or deleted, or a file created in it | keeps the old result | runs |
| whether there is a socket to connect to | keeps the old result | runs |
| a file, read by a link that the test made in its temporary directory | keeps the old result | runs |
| all variables, `os.Environ` inside a test | keeps the old result | **keeps the old result** |
| a file, read by a program that a test starts | keeps the old result | **keeps the old result** |
| a file, read by a program that a first value starts | keeps the old result | **keeps the old result** |
