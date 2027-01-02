# The verdict program of INFRA-7363's tester

These programs are kept on a branch for the record. They are not part of the product, and no pull request merges them.

- `verdict.py` reads the times of the run on the copy (`runs.csv`, 13 columns without a header) and says PASSED, OPEN or NOT PASSED.
  One look at 480 finished searches: `python verdict.py runs.csv --limit-ms <limit> --level .04 --draws 20000 --end-draws 20000`.
  The reserve, after an OPEN only: the same with `--level .01 --batches 4`, or `--batches 3` where batch 3 alone was asked.
- `verdict_try.py` holds it against 14 made-up runs whose truth is known. It ends with `FAULTS: 0`.
- `whole_runs.py <folder>` makes three whole made-up runs, to compare two verdict programs.
- `two_looks.py <file> <factor>` makes one whole made-up run whose folded form is that many times as slow.
- `cover2.py` and `cover3.py` count how often a form exactly 10 % slower passes one measure.
- `plan5.py`, `plan6.py` and `plan8.py` count how often a plan of searches, rounds and looks passes. Each `run-*.sh` holds the seeds as offsets, and `merge.py` joins the parts.
- `size-test/` holds the faults and the repair tried on the size test of document versions.

They need Python 3 with numpy 2.3.5. `cover3.py` and the plans read measured noise from `noise3.json`, which is a file of the issue on Dispatch.

Since 2 January, 05:22Z the five rows weigh by how many real searches look back that far (4,257, 1,135, 4,921, 7,889, 7,262), and no longer alike.
`verdict.py` has these weights, `plan9.py` counts what they do on made-up copies, and `whole_runs2.py` makes two runs in which each weight shows.
`plan10.py` compares ways to split the searches over the rows, and `row48.py` holds the 25 % limit against a row with half as many searches.
`whole_runs3.py` makes two whole runs with the split by weight (48, 24, 48, 72 and 72 finished searches a batch): the first look, and the same with the reserve.

`with_common.py` is the second calculation of the cold limits. The timed cold rounds take only the pages from disk that one form reads alone, so this adds each search's common pages in that form, times the measured time per page: a tenth, half and all of them. "Passed" needs `verdict.py` and this. If `verdict.py` says passed and this says open, the answer is open. `with_common_try.py` makes its controls.

`with_common.py` with `--cold cold.csv` also makes the page time of the two forms equal: if the folded form's time per own page is shorter over all cold rounds of a way, each folded cold time gets the difference times its own pages, because pages found in the system's memory would look like speed. `with_common_try2.py` makes its controls: F finds a quarter of its pages in memory, G reads as fast as today's form, H slower.

`same_rows.py` compares the rows that both forms find, in their order, and counts how many of the searches open a folded version at all.

`share.py` works out how much faster a search may get, in the part that both forms need, before the folded form's loss no longer fits the limits. It decides nothing about the verdict.
