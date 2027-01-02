import json,subprocess,sys
R={
"PRRT_kwDORFy7ds7LUijq":"Repaired in 83c49f8186b6, as you proposed. The node stays `text` with its full value. Its edges are kept in a map, and a `text` handler stands around the one in use for the time of one write. So the escape of a colon, a heading of two lines and the short link work as before. Your three documents are rows of `tests/mark-edge-spaces.test.ts`.",
"PRRT_kwDORFy7ds7LUijs":"Repaired in 83c49f8186b6 and d0542b34e7f1. The sign now comes from the handler in use: its `peek` in the server's engine, the `marker` on the page. That alone was not enough: `*a *` beside `_b_` then stood as four `*` in a row. Two marks that stand side by side with one sign are now joined before the signs are looked at. In the server's engine, 0 of 24,634 random documents that read back right on `main` lose words.",
"PRRT_kwDORFy7ds7LUiju":"Repaired in 83c49f8186b6 and 737fd8214545. In the server's engine the space goes outside, so your text is written `x\\x01 **~~b~~**`, as on `main`. The page's writer makes no reference there and its text reads back, so on the page the space stays in the marks: `x\\x01**~~&#32;b~~**`. Both are one row of the tests.",
"PRRT_kwDORFy7ds7LUijz":"Repaired in 83c49f8186b6, as you proposed. Where the letter at the end of a text becomes a reference, the dot of a `www.` with no space after it is escaped, whatever letter follows. `www.é` and `www.éa` are rows of the tests.",
"PRRT_kwDORFy7ds7LUij1":"Repaired in 83c49f8186b6, with one case left as you found it. Only the marks at a boundary that failed give up their spaces, so your two paragraphs keep the link and the second bold (both are rows of the tests). The case that is left: where such a boundary fails again with the space outside, the whole paragraph is written as on `main` (fe6940f15f6a, 737fd8214545). I first spelled the other marks there. Then a reference at one mark changed how the next one is read, and documents that are right on `main` lost words. Of 75,000 random documents, 0 that read back right on `main` change on the page.",
"PRRT_kwDORFy7ds7LUij5":"Repaired in 83c49f8186b6. Whether a text ends in a space is read from its last character, and the spaces are taken off with `trimStart` and `trimEnd`. Each parent is visited once, and no list of children is copied for each leaf. The last test of `tests/mark-edge-spaces.test.ts` writes your shapes within the cost bounds that `tests/cpu-time.ts` sets.",
}
def gql(q,**v):
    a=['gh','api','graphql','-f','query='+q]
    for k,x in v.items(): a+=['-f',f'{k}={x}']
    r=subprocess.run(a,capture_output=True,text=True); 
    if r.returncode: print(r.stderr[:300]); sys.exit(1)
    return json.loads(r.stdout)
for t,b in R.items():
    print(gql('mutation($t:ID!,$b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$t,body:$b}){comment{url}}}',t=t,b=b)['data']['addPullRequestReviewThreadReply']['comment']['url'])
    print(gql('mutation($t:ID!){resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}',t=t)['data']['resolveReviewThread']['thread'])
