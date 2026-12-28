# measure-write-times.sh

Times the writes that this tree's triggers and keys reach, in turns with `main`, on databases of production's size, and checks that a server that starts on `main`'s rows leaves the key fill paused.

Tools: `go`, `psql`, `git`, `python3`, `curl`.
Cases: `version`, `small`, `paused`, `ordinary`, `largest`.
