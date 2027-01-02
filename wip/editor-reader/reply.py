# reply.py <sha> : answers the four threads of review 6588308006 and resolves them
import json,subprocess,sys
sha=sys.argv[1][:10]
R={ "PRRT_kwDORFy7ds7LRtXa":f"Repaired in {sha}. `BLANK` now counts a tab, a line feed, a carriage return and a space, as `util.IsBlank` does. `[\\f][r]`, and `[\\v][r]` in a quote, are new rows of `reads-as-the-server.test.ts`. Both failed before.",
"PRRT_kwDORFy7ds7LRtXc":f"Repaired in {sha}. `asParagraph` builds the paragraph from text and `break` nodes: a line ends in a hard break where its last two or more characters are spaces and no tab stands before them. The new group of 14 rows holds each of your forms, `\\r\\n`, a quote, a list item, and the forms that stay a space (one space, a tab, a backslash).",
"PRRT_kwDORFy7ds7LRtXf":f"Repaired in {sha}. `settleDefinitions` reports whether a block held a definition, at any depth, and only such an item goes through the spacing rule. Your text is a test of its own: the item reads alike with `[z](/u)` and with `[z][r]`.\n\nThe rare stored text cost little, so it is in too. Go writes nothing for a paragraph that holds only hard breaks, so that paragraph no longer counts as a block of its item. Two rows hold it, with the definition after and before that paragraph.",
"PRRT_kwDORFy7ds7LRtXi":f"Repaired in {sha}. The patch quotes the new line and plants the same fault. The dry run without fuzz takes all three patches of `planted-faults` that touch `packages/proof-editor`. `hiding-off.patch` in `e2e/task-drawing`, which names the package too, also applies."}
for t,b in R.items():
    q='mutation($t:ID!,$b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$t,body:$b}){comment{url}} resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}'
    print(subprocess.run(["gh","api","graphql","-f","query="+q,"-f","t="+t,"-f","b="+b,"--jq",".data.addPullRequestReviewThreadReply.comment.url, .data.resolveReviewThread.thread.isResolved"],capture_output=True,text=True))
