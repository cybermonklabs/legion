# run-listed-cases.sh

Runs the lists of tests that `.measure/cases.tsv` names, each as it is or with one change of `.measure/controls/`.

A case with a change has to fail in a test. Where it has to pass, its fourth column says `passes`.

Tools: `go`, `psql`, `git`, `python3`.
Cases: `ran`.
