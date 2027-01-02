import os,sys,re
B=os.environ["TMPDIR"]+"/ow/videos-ws/packages/envoy/internal/dispatch/api/"
RS=("requirement or a check","statement or a check")
E={
"documents/route_api_v2_artifacts_{id}_approval-requests+post.go":[("one line per requirement with no check","one line per statement with no check")],
"asks/route_api_v2_issues_{key}_asks+post.go":[("a requirement or a check of the issue, a rejected requirement or check","a statement or a check of the issue, a rejected statement or check"),("400 INVALID_ASK for \" +\n\t\t\t\"a question it refuses","400 INVALID_ASK for \" +\n\t\t\t\"an ask it refuses")],
"conversations/route_api_v2_issues_{key}_comments+post.go":[RS],
"issues/nodes/route_api_v2_issues_{key}_constraints+post.go":[("what forced a requirement from","what forced a statement from"),("A requirement points at","A statement points at")],
"issues/route_api_v2_issues_{key}_coverage+get.go":[("What each requirement of","What each statement of"),("A requirement is a `requirement` block","A statement is a `requirement` block")],
"issues/nodes/route_api_v2_issues_{key}_node-operations+post.go":[("the issue's requirement and check nodes","the issue's statement and check nodes"),("for a check a requirement it serves","for a check a statement it serves"),("the first requirement it serves","the first statement it serves"),("one write proposes a requirement and","one write proposes a statement and"),("\"requirement's alone","\"statement's alone"),("for a check under a requirement it serves","for a check under a statement it serves"),RS,("serving no requirement that is not gone","serving no statement that is not gone"),("so a requirement and the checks","so a statement and the checks"),("\"requirement that is not gone it supersedes","\"statement that is not gone it supersedes"),("with one the requirements wait for it","with one the statements wait for it"),("naming each requirement, check and supersession","naming each statement, check and supersession"),("author session of each requirement, check","author agent of each statement, check"),("writes a node settled and settles, unsettles, deletes and \" +\n\t\t\t\"restores any node","writes a node at state settled and accepts, takes back to proposed, deletes and \" +\n\t\t\t\"restores any node"),("that was never settled, and it restores","that was never accepted, and it restores"),("as the one who settled it","as the one who accepted it")],
"issues/nodes/route_api_v2_issues_{key}_nodes_{id}_state+put.go":[("settled settles a proposed node","settled accepts a proposed node"),("so a settle sent twice is","so an acceptance sent twice is"),("A person settles any proposal","A person accepts any proposal"),("takes the settle's caller rule","takes the same caller rule as an acceptance"),("whose node holds the question's state","whose node holds the state"),("for a requirement or a check","for a statement or a check")],
"issues/route_api_v2_issues_{key}_parent-approvals+post.go":[("You can approve requirements that only","You can approve statements that only"),("pair each requirement added","pair each statement added"),("approved parent requirement it helps","approved parent statement it helps"),("include every requirement.","include every statement.")],
"route_api_v2_issues_{key}_tree+get.go":[("that a requirement or check stands","that a statement or check stands"),("its requirement and check nodes","its statement and check nodes"),("thread with no requirement, is","thread with no statement, is"),("A requirement or check that is gone","A statement or check that is gone"),("a requirement or check its revision","a statement or check its revision"),("holds no requirement that is not gone","holds no statement that is not gone"),("while a requirement of the branch","while a statement of the branch"),("may write and settle the issue's nodes","may write and accept the issue's nodes"),("Once a requirement or check of","Once a statement or check of")],
"usecases/route_api_v2_issues_{key}+get.go":[("holds a requirement or a check","holds a statement or a check"),("when the question or the document that it names","when the ask or the document that it names")],
"issues/issuekit/project_named_people.go":[("No question is opened for","No ask is opened for")],
"asks/v2_asks.go":[("compares the question with those","compares the ask with those"),("at most 5 earlier questions in","at most 5 earlier asks in")],
"asks/route_api_v2_artifacts_{id}_asks+post.go":[("for a question it refuses","for an ask it refuses")],
"asks/route_api_v2_asks_{id}_rewrite+put.go":[("Rewrite an open question for","Rewrite an open ask for"),("Where the session that asked the \" +\n\t\t\t\"question is live","Where the agent that opened the \" +\n\t\t\t\"ask is live"),("reach no session as a card","reach no agent as a card"),("A question that is not open","An ask that is not open")],
"asks/route_api_v2_asks_{id}_rewrites+post.go":[("Rewrite an open question for","Rewrite an open ask for"),("Where the \" +\n\t\t\t\"session that asked it is live","Where the \" +\n\t\t\t\"agent that opened it is live"),("reach no session as a card","reach no agent as a card")],
"asks/route_api_v2_asks_{id}_instructed-rewrites+post.go":[("Rewrite an open question for","Rewrite an open ask for"),("A question that is not open","An ask that is not open")],
"asks/route_api_v2_asks+get.go":[("keeps one session's own asks","keeps one agent's own asks"),("reads the question map of","reads the ask blocks of"),("one per question block,","one per ask block,")],
"conversations/session_answers.go":[("on another session's question that a limited member asked","on another agent's ask that a limited member opened")],
"usecases/route_api_v2_issues_{key}_decisions+get.go":[("one entry for each ask node of a question the issue asked","one entry for the node of each ask the issue asked")],
"access/v2_projects.go":[("who a question without an explicit","who an ask without an explicit")],
"asks/route_api_v2_related-check-stats+get.go":[("at least one answered question of","at least one answered ask of")],
"graph/route_api_v2_words+get.go":[("sees the question or the document","sees the ask or the document")],
"asks/route_api_v2_asks_{id}+patch.go":[("another session's ask is","another agent's ask is")],
"graph/route_api_v2_definitions+post.go":[("also send the session that asked it one","also send the agent that opened it one")],
"documents/route_api_v1_artifacts_{id}_approval-requests+post.go":[("hands the same row back to a human, save that an ask waiting on the human keeps","hands the same row back to a person, save that an ask waiting on the person keeps"),("one line per requirement of the issue's spec","one line per statement of the issue's spec"),("every requirement of which has a check","every statement of which has a check")],
"asks/route_api_v1_issues_{key}_asks+post.go":[("a requirement or a check of the issue, a rejected requirement or check","a statement or a check of the issue, a rejected statement or check")],
"conversations/route_api_v1_issues_{key}_comments+post.go":[RS],
"issues/route_api_v1_issues_{key}+get.go":[("holds a requirement or a check","holds a statement or a check")],
"issues/route_api_v1_issues_{key}_coverage+get.go":[("What each requirement of","What each statement of"),("A requirement is a `requirement` block","A statement is a `requirement` block"),("at node state proposed is a question still open and serves nothing","at node state proposed is not yet accepted and serves nothing"),("A requirement's text is its words","A statement's text is its words"),("the requirement's whole content","the statement's whole content"),("A requirement at node state proposed is a question still open and raises","A statement at node state proposed is not yet accepted and raises"),("is counted as every requirement is","is counted as every statement is")],
"issues/nodes/route_api_v1_issues_{key}_constraints+post.go":[("what forced a requirement from","what forced a statement from"),("A requirement points at","A statement points at")],
"issues/nodes/route_api_v1_issues_{key}_nodes_{id}_settle+post.go":[("\"Settle the proposed node","\"Accept the proposed node"),("for a requirement or a check, whose settle appends","for a statement or a check, whose acceptance appends"),("a settle that found","an acceptance that found"),("A settle on the block of an","An acceptance on the block of an"),("holds the question's state","holds the state"),("no ask holds the question yet","no ask holds it yet"),("A person settles any proposal","A person accepts any proposal"),("whose settle is written as","whose acceptance is written as"),("so it settles nothing","so it accepts nothing")],
"issues/nodes/route_api_v1_issues_{key}_nodes_{id}_state+post.go":[("holds the question's state","holds the state"),("no ask holds the question yet","no ask holds it yet"),("so one question holds one state","so one ask holds one state"),("alone settles a proposed node","alone accepts a proposed node"),("other than the settle itself, takes the settle's caller rule","other than the acceptance itself, takes the acceptance's caller rule"),("author rule the settle reads","author rule the acceptance reads"),("as serving its requirement as a settle would","as serving its statement as an acceptance would"),("takes a requirement's gaps","takes a statement's gaps"),("as the settle's is","as the acceptance's is"),("but a requirement's or a check's node","but a statement's or a check's node")],
"access/route_api_v1_projects+post.go":[("who a question reaches","who an ask reaches")],
"access/route_api_v1_settings_project-default-assignees+get.go":[("who a question reaches","who an ask reaches")],
"access/route_api_v1_projects_{key}_default-assignee+put.go":[("who a question with no recipient","who an ask with no recipient"),("A question's recipient is","An ask's recipient is")],
"asks/route_api_v1_asks_{id}+patch.go":[("another author’s open question","another author’s open ask"),("An asking session can edit its own question","An asking agent can edit its own ask")],
"asks/route_api_v1_asks_{id}_asked-of+put.go":[("since handing a question on is","since handing an ask on is")],
"asks/route_api_v1_asks_{id}_decline+post.go":[("A later question opened on","A later ask opened on")],
"asks/route_api_v1_related-checks+get.go":[("at least one answered question of","at least one answered ask of")],
"documents/route_api_v1_artifacts_{id}_text+get.go":[("a question nobody has opened","an ask nobody has opened")],
"graph/route_api_v1_references_questions+get.go":[("The question map of one","The ask blocks of one")],
"issues/nodes/route_api_v1_issues_{key}_decisions+get.go":[("one entry for each ask node of a question the issue asked","one entry for the node of each ask the issue asked"),("can hold a question or a decision","can hold an ask or a decision"),("can lack a question or a decision","can lack an ask or a decision")],
}
bad=0
for f,p in E.items():
    t=open(B+f).read()
    for a,b in p:
        if a not in t: print("MISSING",f,repr(a)); bad+=1
        t=t.replace(a,b)
    E[f]=t
print("missing",bad)
if len(sys.argv)>1 and not bad:
    for f,t in E.items(): open(B+f,"w").write(t)
    print("written",len(E))
