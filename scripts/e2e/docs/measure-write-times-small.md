# measure-write-times-small.sh

Sends every event and every write route of `measure-write-times.sh` a few times, on small databases, on `main` and on this tree.
It shows that each write can be measured, and which of them runs as which role. Its times judge nothing.

A write that a side cannot send, or that hangs for two minutes, is named under NOT MEASURED, with what it waited for, and the run goes on.
It ends after 9,600 seconds at the latest: give the job 10,800.

Tools: `go`, `psql`, `git`, `python3`, `curl`.
Cases: `version`, `named`, `others`.
