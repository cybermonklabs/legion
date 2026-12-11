import { expect, test } from 'bun:test';
import { parseArguments, sessionsForSteps, orderBackfill, recordFailure, countBudgetUnknown, pullRequests, processBatches, batchCost, discardOutsidePopulation, recordAccountReceipt, populateHeads, computeIssueCi } from './run';
import { openStore } from './store';
import type { HeadRecord, PullRequest } from './read/github';

test('requires a real calendar day and recognises dry run', () => {
  expect(parseArguments(['--day','2026-12-10','--dry-run'])).toEqual({day:'2026-12-10',dryRun:true});
  expect(() => parseArguments(['--day','2026-02-30'])).toThrow();
  expect(() => parseArguments([])).toThrow();
});

test('selects step sessions and resolves a sessionless step by title', () => {
  const sessions = [
    {session_id:'one',host:'worker',title:'Legion implementer · ACME-1'},
    {session_id:'two',host:'worker',title:'Legion architect · ACME-1'},
    {session_id:'three',host:'worker',title:'Legion tester · ACME-1'},
  ];
  expect(sessionsForSteps('ACME-1',sessions,[
    {id:'s',task:'t',step:1,role:'implementer',session:'',started_at:'2026-12-01T00:00:00Z',returned_to:null},
    {id:'t',task:'t',step:2,role:'tester',session:'three',started_at:'2026-12-01T01:00:00Z',returned_to:null},
  ]).map(session => session.session_id)).toEqual(['one','three']);
});

test('allows an explicit issue subset and rejects malformed keys', () => {
  expect(parseArguments(['--day','2026-12-10','--issues','ACME-1,ACME-2'])).toEqual({day:'2026-12-10',dryRun:false,issues:['ACME-1','ACME-2']});
  expect(() => parseArguments(['--day','2026-12-10','--issues','not-a-key'])).toThrow();
});

test('orders merged-window issues before open issues, with newest open activity first', () => {
  const items = [
    {key:'ACME-1',status:'in_progress',updatedAt:'2026-12-09T00:00:00Z',mergedAt:null},
    {key:'ACME-2',status:'done',updatedAt:'2026-12-01T00:00:00Z',mergedAt:'2026-12-09T00:00:00Z'},
    {key:'ACME-3',status:'in_progress',updatedAt:'2026-12-10T00:00:00Z',mergedAt:null},
    {key:'ACME-4',status:'done',updatedAt:'2026-12-01T00:00:00Z',mergedAt:'2026-11-01T00:00:00Z'},
  ];
  expect(orderBackfill(items,'2026-12-10').map(item => item.key)).toEqual(['ACME-2','ACME-3','ACME-1','ACME-4']);
});

test('a failed source replaces yesterday-same-day values with unknown', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO accounts(day,issue,bucket,hours) VALUES('2026-12-10','ACME-1','agent_work',7)");
  recordFailure(db,'2026-12-10','ACME-1','records','request failed','2026-12-10T00:00:00Z');
  const rows=db.query<{hours:number | null},[]>("SELECT hours FROM accounts WHERE issue='ACME-1'").all();
  expect(rows.length).toBeGreaterThan(0);
  expect(rows.every(row => row.hours === null)).toBe(true);
  db.close();
});

test('budget-unknown check hours count even when the issue clock is known', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO accounts(day,issue,bucket,hours,rework_cause) VALUES('2026-12-11','ACME-1','ci_wait',NULL,'checks not read (GitHub budget)')");
  db.run("INSERT INTO accounts(day,issue,bucket,hours,rework_cause) VALUES('2026-12-11','ACME-2','slot_wait',NULL,'no slot source')");
  expect(countBudgetUnknown(db,'2026-12-11')).toBe(1);
  db.close();
});

test('reads linked pull requests in their own repository and preserves non-budget failures', async () => {
  const db=openStore(':memory:');
  const reader={graphql:async <T>(kind:string,_estimate:number,query:string):Promise<T> => {
    if (kind === 'pr-head-batch') return {repository:{p0:{nodes:[],pageInfo:{hasNextPage:false,endCursor:null}}}} as T;
    if (query.includes('\"other\"')) return {repository:{p0:{number:42,headRefName:'feature',body:'',createdAt:'2026-12-01',updatedAt:'2026-12-02',state:'OPEN',mergedAt:null,closedAt:null}}} as T;
    throw new Error('access denied');
  }};
  const issue={key:'ACME-1',project:'ACME',repo:'example/app',status:'in_progress',parent:null,root:null,sessions:[],linkedPrs:[{repo:'example/other',number:42}],children:[],updatedAt:null,closedAt:null};
  const result=await pullRequests(db,reader,[{issue,steps:[]}]);
  expect(result.values.get('ACME-1')?.map(entry => entry.pr.repo)).toEqual(['example/other']);
  const denied=await pullRequests(db,{graphql:async () => {throw new Error('access denied');}},[{issue,steps:[]}]);
  expect(denied.values.get('ACME-1')).toBeNull();
  expect(denied.errors.get('ACME-1')).toContain('access denied');
  expect(denied.errors.get('ACME-1')).not.toContain('GitHub budget');
  db.close();
});

test('reads a batch of lists and heads before starting the next batch', async () => {
  const calls:string[]=[];
  const items=Array.from({length:26},(_,index) => index);
  const result=await processBatches(items,25,async batch => {calls.push(`lists:${batch.length}`); return batch;},async batch => {calls.push(`heads:${batch.length}`);},async batch => batch);
  expect(calls).toEqual(['lists:25','heads:25','lists:1','heads:1']);
  expect(result).toEqual(items);
});

test('prioritizes cached recent merges, then uncached recently closed issues', () => {
  const items=[
    {key:'ACME-1',status:'in_progress',updatedAt:'2026-12-10T00:00:00Z',mergedAt:null,cached:false,closedAt:null},
    {key:'ACME-2',status:'done',updatedAt:'2026-12-10T00:00:00Z',mergedAt:null,cached:false,closedAt:'2026-12-09T00:00:00Z'},
    {key:'ACME-3',status:'done',updatedAt:'2026-12-10T00:00:00Z',mergedAt:'2026-12-08T00:00:00Z',cached:true,closedAt:'2026-12-08T00:00:00Z'},
    {key:'ACME-4',status:'done',updatedAt:'2026-11-01T00:00:00Z',mergedAt:null,cached:false,closedAt:'2026-11-01T00:00:00Z'},
  ];
  expect(orderBackfill(items,'2026-12-10').map(item => item.key)).toEqual(['ACME-3','ACME-2','ACME-1','ACME-4']);
});

test('a focused run counts budget unknowns only for its selected issues', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO accounts(day,issue,bucket,hours,rework_cause) VALUES('2026-12-11','ACME-1','ci_wait',0,NULL),('2026-12-11','ACME-2','ci_wait',NULL,'checks not read (GitHub budget)')");
  expect(countBudgetUnknown(db,'2026-12-11',['ACME-1'])).toBe(0);
  expect(countBudgetUnknown(db,'2026-12-11',['ACME-2'])).toBe(1);
  db.close();
});

test('reports batch point cost per fully read issue without dividing by zero', () => {
  expect(batchCost(12,5)).toEqual({points:12,completed:5,pointsPerCompleted:2.4});
  expect(batchCost(12,0)).toEqual({points:12,completed:0,pointsPerCompleted:null});
});

test('removes same-day account rows for issues outside a new full population', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO accounts(day,issue,bucket,hours) VALUES('2026-12-11','ACME-1','agent_work',1),('2026-12-11','ACME-2','agent_work',2),('2026-12-10','ACME-2','agent_work',3)");
  discardOutsidePopulation(db,'2026-12-11',['ACME-1']);
  const rows=db.query<{day:string;issue:string},[]>("SELECT day,issue FROM accounts ORDER BY day,issue").all();
  expect(rows).toEqual([{day:'2026-12-10',issue:'ACME-2'},{day:'2026-12-11',issue:'ACME-1'}]);
  expect(() => discardOutsidePopulation(db,'2026-12-11',[])).toThrow('empty population');
  db.close();
});

test('does not reuse a cached pending check as a settled head', async () => {
  const db=openStore(':memory:');
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01',updatedAt:'2026-12-02',state:'MERGED',mergedAt:'2026-12-02',closedAt:'2026-12-02'};
  const head={sha:'abc',pushed_at:'2026-12-01',push_kind:'ordinary',checks_started_at:'2026-12-01',latestStatusContexts:[],suites:[{createdAt:'2026-12-01',appSlug:'other',workflowRun:null,workflowIdentityUnknown:false,runs:[{name:'check',status:'IN_PROGRESS',startedAt:'2026-12-01',completedAt:null}]}]};
  db.query('INSERT INTO pr_cache(issue,repo,number,facts) VALUES(?,?,?,?)').run('ACME-1',pr.repo,pr.number,JSON.stringify({pr,heads:[head]}));
  db.run("INSERT INTO pr_read_state(issue,complete) VALUES('ACME-1',1)");
  const issue={key:'ACME-1',project:'ACME',repo:'example/app',status:'done',parent:null,root:null,sessions:[],linkedPrs:[],children:[],updatedAt:null,closedAt:null};
  const result=await pullRequests(db,{graphql:async () => {throw Error('unexpected network');}},[{issue,steps:[]}]);
  expect(result.values.get('ACME-1')?.[0].heads).toBeNull();
  db.close();
});

test('refreshes an open pull request that had no checks yet', async () => {
  const db=openStore(':memory:');
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01',updatedAt:'2026-12-02',state:'OPEN',mergedAt:null,closedAt:null};
  const head={sha:'abc',pushed_at:null,push_kind:'unknown',checks_started_at:null,latestStatusContexts:[],suites:[]};
  db.query('INSERT INTO pr_cache(issue,repo,number,facts) VALUES(?,?,?,?)').run('ACME-1',pr.repo,pr.number,JSON.stringify({pr,heads:[head]}));
  db.run("INSERT INTO pr_read_state(issue,complete) VALUES('ACME-1',1)");
  const issue={key:'ACME-1',project:'ACME',repo:'example/app',status:'done',parent:null,root:null,sessions:[],linkedPrs:[],children:[],updatedAt:null,closedAt:null};
  const result=await pullRequests(db,{graphql:async () => {throw Error('unexpected network');}},[{issue,steps:[]}]);
  expect(result.values.get('ACME-1')?.[0].heads).toBeNull();
  db.close();
});

test('a failed re-read removes the prior source revision receipt', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO account_receipts(day,issue,revision,run_id,recorded_at) VALUES('2026-12-11','ACME-1','revision','run','2026-12-11T01:00:00Z')");
  recordFailure(db,'2026-12-11','ACME-1','records','request failed','2026-12-10T00:00:00Z');
  expect(db.query<{n:number},[]>("SELECT count(*) AS n FROM account_receipts WHERE issue='ACME-1'").get()?.n).toBe(0);
  db.close();
});

test('records the source revision and whether checks were actually read', () => {
  const db=openStore(':memory:');
  recordAccountReceipt(db,'2026-12-11','ACME-1','revision','run',false);
  const row=db.query<{revision:string;run_id:string;checks_complete:number},[]>("SELECT revision,run_id,checks_complete FROM account_receipts").get();
  expect(row).toEqual({revision:'revision',run_id:'run',checks_complete:0});
  db.close();
});

test('a capped pull request is retried with transcript push evidence', async () => {
  const db=openStore(':memory:');
  const pageInfo={hasNextPage:false,endCursor:null};
  const original='1'.repeat(40),recovered='2'.repeat(40);
  const queriedHeads:string[]=[];
  const reader={graphql:async <T>(kind:string,_estimate:number,query:string):Promise<T> => {
    if (kind === 'pr-commits') return {repository:{pullRequest:{commits:{nodes:[{commit:{oid:original}}],totalCount:2,pageInfo}}}} as T;
    if (kind === 'pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind === 'heads-batch') {
      const repository=Object.fromEntries([...query.matchAll(/(h\d+):object\(oid:"([a-f0-9]{40})"\)/g)].map(([,alias,sha]) => {
        queriedHeads.push(sha);
        return [alias,{status:null,checkSuites:{nodes:[],pageInfo}}];
      }));
      return {repository} as T;
    }
    throw Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01',updatedAt:'2026-12-02',state:'OPEN',mergedAt:null,closedAt:null};
  const issue={key:'ACME-1',project:'ACME',repo:'example/app',status:'in_progress',parent:null,root:null,sessions:[],linkedPrs:[],children:[],updatedAt:null,closedAt:null};
  const values=new Map<string,{pr:PullRequest;heads:HeadRecord[] | null}[] | null>([['ACME-1',[{pr,heads:null}]]]);
  await populateHeads(db,reader,[{issue,steps:[]}],values,async () => ({pushes:[{sha:recovered,at:'2026-12-01T00:00:00Z'}],unresolved:0}));
  expect(queriedHeads).toEqual([original,recovered]);
  expect(values.get('ACME-1')?.[0].heads?.map(head => head.sha)).toContain(recovered);
  db.close();
});

test('runner converts live observed checks into account CI intervals', async () => {
  const sha='a'.repeat(40),now='2026-12-10T04:00:00Z';
  const pr:PullRequest={repo:'example/app',number:42,headRefName:'legion/ACME-1',headRefOid:sha,body:'',openedAt:'2026-12-10T00:00:00Z',updatedAt:now,state:'OPEN',mergedAt:null,closedAt:null};
  const head:HeadRecord={sha,pushed_at:'2026-12-10T00:00:00Z',push_kind:'ordinary',checks_started_at:'2026-12-10T00:00:00Z',latestStatusContexts:[],suites:[{createdAt:'2026-12-10T00:00:00Z',appSlug:'github-actions',workflowRun:{url:'https://github.com/example/app/actions/runs/123',runId:123,runAttempt:1},workflowIdentityUnknown:false,runs:[]}]};
  let refreshed=false;
  const result=await computeIssueCi([{pr,heads:[head]}],[],[], '2026-12-10T00:00:00Z',now,true,{
    status:async (_repo,_sha,refresh) => {refreshed=refresh;return {statuses:[],lastGoodAt:now,unknownFrom:null,error:null};},
    metadata:async (_repo,_run,number) => ({runStartedAt:'2026-12-10T01:00:00Z',status:'completed',runAttempt:number,readAt:now}),
    jobs:async () => ({jobs:[{id:'1',created_at:'2026-12-10T01:00:00Z',started_at:'2026-12-10T01:10:00Z',completed_at:'2026-12-10T02:00:00Z',status:'completed'}],readAt:now}),
  });
  expect(refreshed).toBe(true);
  expect(result.heads[0].ciIntervals).toEqual([{from:'2026-12-10T01:00:00.000Z',to:'2026-12-10T02:00:00.000Z',state:'pending',reason:'Actions attempt pending'}]);
  expect(result.complete).toBe(true);
});

test('a head with an unread attempt is not marked complete', async () => {
  const sha='a'.repeat(40),end='2026-12-10T04:00:00Z';
  const pr:PullRequest={repo:'example/app',number:42,headRefName:'legion/ACME-1',headRefOid:sha,body:'',openedAt:'2026-12-10T00:00:00Z',updatedAt:end,state:'OPEN',mergedAt:null,closedAt:null};
  const head:HeadRecord={sha,pushed_at:'2026-12-10T00:00:00Z',push_kind:'ordinary',checks_started_at:null,latestStatusContexts:[],suites:[{createdAt:'2026-12-10T00:00:00Z',appSlug:'github-actions',workflowRun:{url:'https://github.com/example/app/actions/runs/123',runId:123,runAttempt:1},workflowIdentityUnknown:false,runs:[]}]};
  const result=await computeIssueCi([{pr,heads:[head]}],[],[],'2026-12-10T00:00:00Z',end,true,{
    status:async () => ({statuses:[],lastGoodAt:end,unknownFrom:null,error:null}),
    metadata:async () => {throw Error('HTTP 403');},
    jobs:async () => {throw Error('unexpected');},
  });
  expect(result.complete).toBe(false);
  expect(result.heads[0].ciIntervals.some(interval => interval.state === 'unknown' && interval.reason === 'attempt not recorded')).toBe(true);
});
