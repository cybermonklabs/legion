# measure-write-times-api.sh

Runs `measure-write-times.sh` for the writes through the API: their times in turns with `main`, on databases of production's size, and the paused key fill of a server that starts on `main`'s rows.

It ends after 12,000 seconds at the latest: give the job 12,600.

Tools: `go`, `psql`, `git`, `python3`, `curl`.
Cases: `version`, `small`, `paused`, `ordinary`, `largest`.
