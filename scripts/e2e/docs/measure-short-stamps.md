# measure-short-stamps.sh

Times the first version of a document of 1,000, 169 and 23 blocks, and edits of a document of 1,000 blocks: one block, 100 blocks, and every block in one request. An edit gives a block other words and a link to another issue.
It does so on `main` and on this tree with every project public, in turns. An edit runs on a document in one of three states:

| Document | State | Edits |
| --- | --- | --- |
| own | the tree wrote it itself | one block, every block |
| old | `main` wrote it, and then this tree's migrations ran on its database, with the key fill paused | one block, 100 blocks, every block |
| nodes filled | the old one, after the key fill has run up to `graph_tuples` in its own order and has filled no row of that table | every block |

The edit of every block of an own document also runs on two controls: this tree without the short way of its stamps, and that with a plan for each row that a stamp judges.
It fails where one request of this tree takes more than 2,000 ms, where the p95 of the 169 or the 23 blocks is above 500 ms, or where a side makes fewer than 20 requests. The edit of 100 blocks has no limit.
An edit of every block is judged beside `main` instead. Its median and its slowest request may be this much above the median and the slowest of `main`: 500 and 500 ms for an own document, 1,250 and 1,500 ms for an old one, and 500 and 500 ms for one with its nodes filled.
It also fails where both controls hold the median of an own document, where the last five requests of each process take more than 1.5 times its first five, or where a side does not have the stamps, the private projects, the request role or the key fill that it is named for.

Tools: `go`, `psql`, `git`, `python3`.
Cases: `version`, `built`, `installed`, `state`, `steady`, `limits`, `control`.
