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
`gotests -help` names all options. You need these first:

- `-tags` and `-race`, as with `go test`.
- `-maker`, where the tests of a package copy something that one test makes first, such as a prepared database. Add `-made` with a command that lists what is there now.
  Without it, all tests that copy it run again whenever the maker does.
- `-where`, for variables and files that only say where something is, so that another port or another machine runs nothing again.
  In a container `/etc/hosts` holds its name and address, and every test that opens a network connection reads it: `-where /etc/hosts` lets results serve in the next container.

## When all tests of a package run

- The first time, and once after each change of `gotests` itself.
- After a change of code that runs before the first test: an `init` function, the first value of a package's variable, or the order in which packages start.
- After a change of the Go version, of the version of any module in the program, of the build's tags or settings, of `-timeout` or of `-parallel`.
- After a change of `GODEBUG`, `GOGC`, `GOMAXPROCS`, `GOMEMLIMIT` or `GOTRACEBACK`, because Go reads them in each program.

An edit that leaves the built test program the same file runs nothing, such as one in a function that the linker leaves out.

## What it does not notice

A kept result can be wrong after one of these changes, and `go test` keeps it too:

- A file that only another program reads, which a test started. A process that started a program is kept only while the built test program is the same file, and what the started program read is not known.
  Where a test starts its own test program again, that one is heard, unless it gets an empty environment.
- A variable that a test sees only by going through all of them with `os.Environ`.
- A file that code opens with a system call of its own, past the packages `os` and `syscall`. `golang.org/x/sys/unix` does that.
- What a server answers, the time, random numbers, the number of processors, and what stands below `/proc`, `/sys` and `/dev`.
- An edit in the module cache or in Go's own source.

Other things to know:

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
| all variables, `os.Environ` inside a test | keeps the old result | **keeps the old result** |
| a file, read by a program that a test starts | keeps the old result | **keeps the old result** |
| a file, read by a program that a first value starts | keeps the old result | **keeps the old result** |
