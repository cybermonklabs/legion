import os,re,subprocess,sys
G="/legion/repos/github.com/cybermonklabs/legion/.git"; R=os.environ["TMPDIR"]+"/ow/"
base=sys.argv[1]; env=dict(os.environ,GIT_DIR=G,GIT_INDEX_FILE=R+"w28.index")
def git(*a,inp=None):
    r=subprocess.run(["git",*a],env=env,input=inp,capture_output=True); assert r.returncode==0,r.stderr; return r.stdout
git("read-tree",base)
T="packages/dispatch/web/src/features/issue-page/timeline/"
D="docs/site/src/content/docs/dispatch/issues-and-projects.md"
E={
T+"timeline-words.ts":[
 ('import type { Since, TaskState, TimelineRole, Zoom } from "./timeline-arithmetic";','import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";\nimport type { Since, TaskState, TimelineRole, Zoom } from "./timeline-arithmetic";'),
 ('needs_you: "needs you"','needs_you: "waiting on you"'),
 ('`Open the question: ${title}`','`Open the ask: ${title}`'),
 ('milestone_asks: "Questions:"','milestone_asks: "Asks:"'),
 ('count === 1 ? "1 question not shown" : `${count} questions not shown`','count === 1 ? "1 ask not shown" : `${count} asks not shown`'),
 ('`Waits for ${more} ${more === 1 ? "issue" : "issues"} not shown.`','`${DISPATCH_NAMES.needs} ${more} ${more === 1 ? "issue" : "issues"} not shown.`'),
 ('`Waits for ${names.join(", ")} and ${more} more.`','`${DISPATCH_NAMES.needs} ${names.join(", ")} and ${more} more.`'),
 ('`Waits for ${names.length < 2','`${DISPATCH_NAMES.needs} ${names.length < 2'),
 ('`no date: waits for ${cut(cause)}, a task of ${issue} not done yet`','`no date: needs ${cut(cause)}, a task of ${issue} not done yet`'),
 ('`no date: waits in a circle with ${cut(next)}`','`no date: in a circle with ${cut(next)}`'),
 ('`no date: waits for ${cut(cause)}, which waits in a circle`','`no date: needs ${cut(cause)}, which is in a circle`'),
 ('`no date: waits for ${cut(cause)}, which has no estimate`','`no date: needs ${cut(cause)}, which has no estimate`'),
 ('"no date: waits for itself"','"no date: needs itself"'),
 ('`no date: waits for ${cut(cause)}, which is not in the plan`','`no date: needs ${cut(cause)}, which is not in the plan`'),
 ('more === 0 ? `waits for ${cut(title)}` : `waits for ${cut(title)} and ${more} more`','more === 0 ? `needs ${cut(title)}` : `needs ${cut(title)} and ${more} more`'),
 ('waits_for_all: "Waits for:"','waits_for_all: `${DISPATCH_NAMES.needs}:`'),
 ('`${count} tasks wait for this`','`${count} tasks need this`'),
],
T+"Timeline.test.tsx":[
 ('"no date: waits for itself"','"no date: needs itself"',2),
 ('"no date: waits in a circle with ','"no date: in a circle with ',4),
 ('"no date: waits for Check, which waits in a circle"','"no date: needs Check, which is in a circle"'),
 ('"no date: waits for Rank','"no date: needs Rank'),
 ('"no date: waits for Other work','"no date: needs Other work'),
 ('"waits for Rank the results','"needs Rank the results'),
 ('"waits for Index"','"needs Index"'),
 ('\\nWaits for:\\nWrite the parser','\\nNeeds:\\nWrite the parser'),
 ('      "Waits for:",','      "Needs:",'),
 ('"3 tasks wait for this"','"3 tasks need this"'),
 ('"waits for Write the parser"','"needs Write the parser"'),
 ('2h estimate · waits for Write the lemma','2h estimate · needs Write the lemma'),
 ('draws no need and no waits for line while','draws no need and no needs line while'),
],
T+"timeline-milestones.test.tsx":[
 ('"Waits for First part, OTHER-9 and 2 more."','"Needs First part, OTHER-9 and 2 more."'),
 ('puts needs you before its date words','puts waiting on you before its date words'),
 ('"needs you and 1 more ·','"waiting on you and 1 more ·'),
 ('name: "Open the question: Question q1"','name: "Open the ask: Question q1"'),
 ('toBe("needs you")','toBe("waiting on you")'),
 ('toStartWith("Questions:")','toStartWith("Asks:")'),
 ('"Waits for 2 issues not shown."','"Needs 2 issues not shown."'),
 ('"Questions:2 questions not shown"','"Asks:2 asks not shown"'),
],
D:[
 ("each task also names the requirement it serves, the other statements it serves under **Also under**,","each task also names the statement it serves, the others it serves under **Also under**,"),
 ("The timeline names no requirement or statement.","The timeline names no statement."),
 ("The details list every task it waits for, and each run","The details list every task it still needs, and each run"),
 ("\nand which task it waits for.\n","\nand which task it still needs.\n"),
 ("and neither has any task that waits for it, directly","and neither has any task that needs it, directly"),
 ("the day they point to, what it waits for, who set","the day they point to, what it needs, who set"),
 ("and the questions it waits for, each with whether it is answered; an answered or closed question no longer holds it.","and the asks it waits for, each with whether it is answered; an answered or closed ask no longer holds it."),
 ("waits for an open question asked of you, its words start with **needs you**, which opens the question.","waits for an open ask that is put to you, its words start with **waiting on you**, which opens the ask."),
 ("An arrow runs from a milestone to one that waits for it, unless the waiting one has started or tasks wait in both directions.","An arrow runs from a milestone to one that needs it, unless the one that needs it has started or tasks of both need each other."),
 ("each with its estimate and what it waits for.","each with its estimate and what it still needs."),
],
"docs/site/src/content/docs/dispatch/envoy.md":[("the project of the question or the thread","the project of the ask or the thread")],
"packages/envoy/internal/dispatch/api/asks/limited_followers.go":[("the project of the question or the thread","the project of the ask or the thread",2)],
}
for v,k in (("-v2","v2"),("","v1")):
    for n in ("asks","comments"):
        E[f"packages/contracts/schemas/dispatch-openapi{v}/paths/%2Fapi%2F{k}%2F{n}%2F%7Bid%7D%2Ffollowers%2F%7Bsession_id%7D.json"]=[("the project of the question or the thread","the project of the ask or the thread",None)]
for p,rs in E.items():
    t=git("show",f"{base}:{p}").decode()
    for a,b,*n in rs:
        want=n[0] if n else 1
        assert (t.count(a)==want) if want is not None else t.count(a)>0,(p,t.count(a),a); t=t.replace(a,b)
    b=git("hash-object","-w","--stdin",inp=t.encode()).decode().strip(); git("update-index","--cacheinfo",f"100644,{b},{p}")
M="feat(dispatch): the issue timeline says the same words as the rest of Dispatch (INFRA-10508)\n\nA task needs another, a milestone's asks are asks, and the reader's turn is \"waiting on you\".\n\nOmp-Session: 01a2d294-8a6a-7a12-afcb-6bb61817d588\nLegion-Role: implementer\n"
print(git("commit-tree",git("write-tree").decode().strip(),"-p",base,"-m",M).decode().strip()); os.remove(R+"w28.index")
