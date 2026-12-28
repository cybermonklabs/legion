# measure-write-times.sh

Times the writes that this tree's triggers and keys reach, in turns with `main`, on databases of production's size, and checks that a server that starts on `main`'s rows leaves the key fill paused.

It starts no write after 10,200 seconds (`WRITE_TIMES_SECONDS`), builds included, and ends at most half an hour later: give the job 12,600 seconds.

Tools: `go`, `psql`, `git`, `python3`, `curl`.
Cases: `version`, `small`, `paused`, `ordinary`, `largest`, `repository`, `beside`.

