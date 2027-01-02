## 1. The cut passes over a deleted file that stood alone on `main` (`covered.go`, `alwaysBesideAnother`)

`alwaysBesideAnother` looks only at the commits that added the file. It does not see that the other file of that number left later. Two histories of `main` give no lost migration, and a server can have run the file in both:

1. One commit adds `0005_mine.up.sql` and `0005_keeper.up.sql`. The next one deletes `0005_keeper.up.sql`, so `0005_mine.up.sql` stands alone. The next one deletes `0005_mine.up.sql` and adds `0005_keeper.up.sql` again.
2. The same, with one commit more that holds both before the end.

The command of #21983 stops there. The package comment says that the cut passes over a file "that main only ever held beside another file of its number", which is not so here. The case is rare, but this rule is new, and its failure is a silent loss.
