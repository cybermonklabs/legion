import { expect, test } from 'bun:test';
import { parseArguments, sessionsForSteps, orderBackfill, recordFailure, countBudgetUnknown, pullRequests } from './run';
import { openStore } from './store';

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
  const issue={key:'ACME-1',project:'ACME',repo:'example/app',status:'in_progress',parent:null,root:null,sessions:[],linkedPrs:[{repo:'example/other',number:42}],children:[],updatedAt:null};
  const result=await pullRequests(db,reader,[{issue,steps:[]}]);
  expect(result.values.get('ACME-1')?.map(entry => entry.pr.repo)).toEqual(['example/other']);
  const denied=await pullRequests(db,{graphql:async () => {throw new Error('access denied');}},[{issue,steps:[]}]);
  expect(denied.values.get('ACME-1')).toBeNull();
  expect(denied.errors.get('ACME-1')).toContain('access denied');
  expect(denied.errors.get('ACME-1')).not.toContain('GitHub budget');
  db.close();
});
