Second part after #17019's merge of main (12:46Z, 2 January 2027).
- merge.sha: #17019's head e615a313 (main 81a9b210 merged; processes.md by hand). second.sha: the second part with it merged, b9200582 on scratch/INFRA-7364.activation-19 (two_process_measure_test.go by hand).
- floor3.py <commit to edit> <release tag> <merge commit of #17019> <out dir>: writes the eleven files that name the rollback floor; replaces join47/floor2.py. Commit them with margin/commit.sh by the list in <out dir>/paths.
- PREVIOUS_RELEASE_COMMIT moves too: CI else takes a release that is older than the floor for the two-build tests.
