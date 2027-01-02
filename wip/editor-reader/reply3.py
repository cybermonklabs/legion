# reply3.py : answers the thread of review 6588665988 and resolves it
import subprocess
t="PRRT_kwDORFy7ds7LScLZ"
b="""Repaired in 593edb15e9, with your rule: `writtenBlocks` takes an unwritten paragraph off the two ends of an item and keeps it between two blocks.

Both rows are in `reads-as-the-server.test.ts`: the first text of your table, and a link around a line break with a quote after it. Both failed before the repair.

At aac15d22e1, which also holds `main`, I ran your sets again. No text that the base reads as Go does is read otherwise.

| Set | Stored by Go | Read otherwise |
|---|---:|---:|
| `k1`, the items built for this finding | 2,151 | 88, before 114 |
| `i1` and `i2`, the list items | 6,696 | 153, before 154 |
| `hand` | 276 | 1, as before |

The text with a second unwritten paragraph at its end, and the smaller findings of the review, go with the last pull request of the plan. This push holds the repair, its rows and `main`, and nothing else."""
q='mutation($t:ID!,$b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$t,body:$b}){comment{url}} resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}'
print(subprocess.run(["legion","gh","api","graphql","-f","query="+q,"-f","t="+t,"-f","b="+b,"--jq",".data.addPullRequestReviewThreadReply.comment.url, .data.resolveReviewThread.thread.isResolved"],capture_output=True,text=True))
