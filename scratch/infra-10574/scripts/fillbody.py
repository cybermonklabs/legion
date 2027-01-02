import sys
p="/legion/scratch/infra-10574-measure/pr/whole-list-body.md"; s=open(p).read()
def r(a,b):
    global s
    assert s.count(a)==1,(a[:60],s.count(a)); s=s.replace(a,b)
r("""The comparison of the two pages, the browser tests, the whole unit suites and the run with the old addresses switched off are still going at this head. Their results come here before the review.
""","""| browser tests | the 25 files that read or answer a comment list, in Chromium, iPhone size, WebKit and Firefox, against a real server | 657 and 5 pass, none fails |
| | the changed test files in their old form, with the new page | red: 15 fail |
| rows that replay a recording | all | 176 pass |
| unit tests | the whole web suite; `packages/contracts`; `e2e/fake`, `e2e/stub` and `scripts` | @@UNIT@@, 5,007 and 743 pass, none fails |
| Go | `internal/dispatch/api/tests/rest` and `tests/delivery`, `internal/dispatch/accesslog`, `internal/contracts` | @@GO@@ |
| types and lint | `bun run typecheck`, `bunx biome check` | clean |
| the page with the old addresses switched off | 138 browser test files on `55337f18cd2a`, this change joined with #22806. The server answers `410` to each browser call to an old address of comments, messages, deliveries or broadcasts. | 2,779 pass, 22 fail; none of the 22 is a page of the new build that needs an old address |

The 22 rows of the last line:

- 18 rows of `kept-at-earlier-address.e2e.ts` test that an old address still answers. Their twins, where the address has ended, pass.
- `live-socket.e2e.ts:925` loads a page of an old build, which reads the old addresses.
- One row of `web-writers.e2e.ts` waited for an old address by name. It is repaired here.
- `issue-page-q.e2e.ts:699`, two times, fails for a fault of the Plan view that `main` repaired in #22754.

**The same rows, as fast.** One Chromium loads each page 20 times from a server of the old build and from one of the new build, in turn, each with its own copy of one database. The script compares every row's text and order. "As fast" means that the new median is not above the time by which 15 of the 20 old loads were done.

| Page | Rows | Old median | New median |
|---|---|---|---|
| outline of an issue with 15,916 comments | 2,980, the same | 3,332 ms | 3,200 ms |
| the same, 50 ms added to each call | 2,980, the same | 4,475 ms | 4,465 ms |
| conversation of that issue | @@CONV@@ |
| the same, 50 ms added to each call | @@CONV50@@ |
| its threads beside the outline | 20, the same | 438 ms | 432 ms |
| its Threads tab | 20, the same | 679 ms | 677 ms |
| outline of a small issue | 53, the same | 438 ms | 440 ms |
| conversation of a small issue | 105, the same | 481 ms | 487 ms |
| Spec with comments in the margin | 7, the same | 328 ms | 327 ms |
| Threads tab of a small issue | 51, the same | 687 ms | 689 ms |
| link to one comment | 107, the same | 523 ms | 518 ms |
| project document with comments | 13, the same | 287 ms | 286 ms |
| conversation with an agent | 3, the same | 303 ms | 305 ms |
| thread in the Inbox | 81, the same | 695 ms | 701 ms |
| thread of a document in the Inbox | 51, the same | 924 ms | 930 ms |

Control: @@CONTROL@@
""")
r("""Still running, see above.
""","""@@VERIFY@@
""")
open(p,"w").write(s)
