# faults.py <tree> <name>|list: put one fault into the web app's source
import subprocess,sys
root=sys.argv[1]; src=root+"/packages/dispatch/web/src/"
F={
 "onepage":[("api/issue-pages.ts","    for (let { next } = first; next !== null; ) next = (await after(next)).next;","    void after;")],
 "no-total-check":[("api/issue-pages.ts","    if (rows.size === counted) return inOrder();","    return inOrder();")],
 "walks-stop-by-count":[("api/issue-pages.ts","        if (met || page.next === null || (out > 0 && seen.size + coming >= first.total)) return;","        if (met || page.next === null || seen.size + coming >= first.total) return;")],
 "done-window-gap":[("api/issue-pages.ts","    closed_from: place === 0 ? from : edge(place),","    closed_from: place === 0 ? from : new Date(Date.parse(edge(place)) + 1).toISOString(),")],
 "one-queue-of-slots":[("api/issue-pages.ts",'const withPageSlot = context.purpose === "background" ? backgroundPageSlot : personsPageSlot;','const withPageSlot = context.purpose === "background" ? personsPageSlot : personsPageSlot;')],
 "older-row-wins":[("api/issue-pages.ts","if (held === undefined || held.last_seq <= row.last_seq) rows.set(row.key, row);","rows.set(row.key, row);")],
 "events-read-whole":[("api/event-refresh.ts",'  const ancestors = payloadStrings(event, "ancestors");\n  const written =','  if (key !== "") return undefined;\n  const ancestors = payloadStrings(event, "ancestors");\n  const written =')],
 "named-no-limit":[("api/issue-list-refresh.ts",'followPages(same, { ...within, key, limit: key.length, sort: "created" }, signal)','followPages(same, { ...within, key, sort: "created" }, signal)')],
 "named-row-never-leaves":[("api/issue-list-refresh.ts","    if (answer === undefined) merged.delete(key);","    if (answer === undefined) continue;")],
 "named-older-answer-wins":[("api/issue-list-refresh.ts","    else if (held === undefined || held.last_seq <= answer.last_seq) merged.set(key, answer);","    else merged.set(key, answer);")],
 "nothing-below-a-root":[("api/event-refresh.ts","roots: reachesBelow ? [key] : []","roots: reachesBelow ? [] : []")],
 "ancestors-not-read":[("api/event-refresh.ts","keys: [key, ...(ancestors ?? [])]","keys: [key]")],
 "walk-over-named-answers":[("api/issue-list-refresh.ts","return withAnswers(withAnswers(current(), answers), shown);","return withAnswers(current(), answers);")],
 "walk-drops-nothing":[("api/issue-list-refresh.ts","(answers.has(key) ? [] : [key])","(answers.has(key) ? [] : [])")],
 "no-heal-after-failed-named":[("api/query-refresh.ts",'  if (paid !== "whole" || (!landed && holdsRows(query))) healLater(state, queryClient, query);','  if (landed && paid !== "whole") healLater(state, queryClient, query);')],
 "no-heal":[("api/query-refresh.ts",'  if (paid !== "whole" || (!landed && holdsRows(query))) healLater(state, queryClient, query);','  if (paid === undefined) healLater(state, queryClient, query);')],
 "claim-roster-off":[("features/project/issue-list-claim-roster.ts","    if (moved.length > 0) readAgain(moved);","    if (moved.length > 1e9) readAgain(moved);")],
 "board-says-empty":[("features/project/board-cache.ts","const doubted = foundNone && !listed;","const doubted = false && foundNone && !listed;")],
 "410-retried":[("api/client.ts","    !(error instanceof ApiError && error.status === 410) &&\n","")],
 "picker-loaded-only":[("features/agents/AgentMessageComposer.tsx",'...(text === "" ? {} : { q: text })','...{}')],
 "picker-calls-closed":[("features/agents/AgentMessageComposer.tsx",'const closed = chosen.data === null || chosen.data?.status === "done";','const closed = issueKey !== "" && list.data !== undefined && !rows.has(issueKey);')],
 "order-by-milliseconds":[("lib/issue-order.ts","compareTimestamps(left.created_at, right.created_at)","Date.parse(left.created_at) - Date.parse(right.created_at)")],
 "access-keeps-rows":[("api/event-refresh.ts",'  { queryKey: ["issues", "advances"], discardData: true },\n',"")],
}
if sys.argv[2]=="list": print("\n".join(k for k,v in F.items() if v[0][1] is not None)); sys.exit()
subprocess.run(["git","-C",root,"checkout","--","."],check=True)
for path,old,new in F[sys.argv[2]]:
    s=open(src+path).read(); assert s.count(old)==1,(sys.argv[2],path,s.count(old)); open(src+path,"w").write(s.replace(old,new))
