import json,os,subprocess,sys
d=os.environ["TMPDIR"]+"/ow/"
A,B="481fb96b67f89e9676ec63d2c6fb69c6624cc658",open(d+"fixB").read().strip()
R={
"F1":(A,"`dispatch read` of a plan task now prints \"needed by\" for a task that needs it, the same as the page's Referenced by."),
"F2":(A,"The sentence \"No unread reply is waiting on you.\" stays on the new issue page alone, where the list holds unread replies only. This list also holds asks, so it says \"Nothing on this issue is waiting on you.\""),
"F3":(A,"The sentence is \"Do not ask this question again unless the facts change.\" again. Only \"chose not to answer this ask\" changed."),
"F4":(A,"The three texts say \"artifact\"."),
"F5":(A,"A stopped agent reads \"the agent is stopped\". Dispatch keeps the stored cause, and `deliveryCauseText` gives the reader's words."),
"F6":(A,"The refusal names the agent."),
"F7":(B,"`plainWords` and the stored causes did not change, so a row that an older release stored still matches. `deliveryCauseText` holds the words of each role cause for the page and the command, with a test row. `Account.ReaderReason` in `rolesend.go` gives the same words where the server writes a comment or a message."),
"F8":(B,"Each place of your table has the word you gave, and `issue_stop_lock_order_test.go` expects the new text. The refusals of the same class that came with #11493 are changed with them."),
"F9":(B,"Line 74 says \"no requirement, caller, state or attack path needs\" again."),
"F10":(B,"The line names both forms, and the form that an older release prints, `acting through session <id>`."),
"F11":(B,"Line 13 says \"answer the asks that agents open\"."),
"F12":(B,"The count is `DISPATCH_NAMES.waiting_on_you`, and `dispatch-as-of.test.ts` expects it."),
"F13":(B,"The help and the refusal say \"artifact\" in the four places. `dispatch doc-read` keeps \"document\"."),
"F14":(B,"`recoverSessionAnswersSnapshot` now draws the saved items in the older words and compares that with the untouched text. Then it prints them in today's words. 8bf0d9359ae7 draws the list in today's words after an agent took some of its items, too. `session-answers-takes.test.ts` holds a deleted item, a quoted older line and a list at the size limit. The outcome line says \"the agent recorded no outcome\"."),
"F15":(B,"`outlineProblems` and `specOnly` take either heading, and the two judge prompts name either."),
"F16":(B,"Line 5 of `rig.sh` unsets `FAKE_MODEL_PORT` too."),
}
p=json.load(open(d+"threads.json"))["data"]["repository"]["pullRequest"]
go=sys.argv[1:]==["go"]
def gql(q,**v):
    a=["gh","api","graphql","-f","query="+q]
    for k,x in v.items(): a+=["-f",f"{k}={x}"]
    return json.loads(subprocess.run(a,check=True,capture_output=True,text=True).stdout)
done=set()
for t in p["reviewThreads"]["nodes"]:
    if t["isResolved"]: continue
    out=[]
    for c in t["comments"]["nodes"]:
        n=c["body"][2:].split(".")[0]
        if n in R and n not in done:
            done.add(n); out.append(f"{n}: fixed in {R[n][0]}. {R[n][1]}")
    b="\n\n".join(out); print(t["id"],b[:150].replace("\n"," / "))
    if go and b:
        gql("mutation($t:ID!,$b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$t,body:$b}){comment{databaseId}}}",t=t["id"],b=b)
        gql("mutation($t:ID!){resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}",t=t["id"])
print(sorted(set(R)-done),len(done))
