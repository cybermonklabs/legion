import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { reserveBudget, settleBudget, headsFromResponse, matchesIssue, readPrs, readPrsBatch, readLinkedPrsBatch, readHeads, GithubBudgetError, GithubReader, applyTranscriptPushes } from './github';

test('refuses a reservation beyond 150 points and learns each call kind cost', () => {
  const db = openStore(':memory:');
  const at = new Date('2026-12-10T12:00:00Z');
  const first = reserveBudget(db,'heads',2,at);
  expect(first).not.toBeNull();
  settleBudget(db,first!,7);
  const second = reserveBudget(db,'heads',2,at);
  expect(second).not.toBeNull();
  const row = db.query<{note:string}, [string]>('SELECT note FROM runs WHERE id = ?').get(second!);
  expect(row?.note).toBe('7');
  expect(reserveBudget(db,'large',137,at)).toBeNull();
  db.close();
});

test('finds a pull request by the exact worker head', async () => {
  const reader = {
    graphql: async <T>(_kind: string, _estimate: number, query: string, variables: Record<string, string | number | null>): Promise<T> => {
      expect(query).toContain('headRefName:$head');
      expect(variables.head).toBe('legion/ACME-12');
      return {repository:{pullRequests:{nodes:[{number:42,headRefName:'legion/ACME-12',body:'',createdAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null}],pageInfo:{hasNextPage:false,endCursor:null}}}} as T;
    },
  };
  expect((await readPrs(reader,'example/app','ACME-12')).map(pr => pr.number)).toEqual([42]);
});


test('batches exact-head queries and preserves each issue result', async () => {
  let calls = 0;
  const reader = {graphql: async <T>(_kind: string,_estimate: number,query:string): Promise<T> => {
    calls++;
    expect(query).toContain('p0: pullRequests(headRefName:');
    expect(query).toContain('p1: pullRequests(headRefName:');
    return {repository:{
      p0:{nodes:[{number:42,headRefName:'legion/ACME-1',body:'',createdAt:'2026-12-01',updatedAt:'2026-12-02',mergedAt:null,closedAt:null}],pageInfo:{hasNextPage:false,endCursor:null}},
      p1:{nodes:[],pageInfo:{hasNextPage:false,endCursor:null}},
    }} as T;
  }};
  const result = await readPrsBatch(reader,'example/app',[{key:'ACME-1',numbers:[]},{key:'ACME-2',numbers:[]}]);
  expect(calls).toBe(1);
  expect(result.get('ACME-1')?.map(pr => pr.number)).toEqual([42]);
  expect(result.get('ACME-2')).toEqual([]);
});
test('matches exact issue references', () => {
  expect(matchesIssue({headRefName:'legion/ACME-1',body:''},'ACME-1')).toBe(true);
  expect(matchesIssue({headRefName:'other',body:'Dispatch: ACME-1\n'},'ACME-1')).toBe(true);
  expect(matchesIssue({headRefName:'other',body:'Dispatch: ACME-12\n'},'ACME-1')).toBe(false);
});

test('force-push event takes precedence over first check creation', () => {
  const heads = headsFromResponse({commits:[{sha:'abc',suites:[{createdAt:'2026-12-10T01:00:00Z',completedAt:'2026-12-10T01:10:00Z',conclusion:'SUCCESS'}]}],forcePushes:[{sha:'abc',createdAt:'2026-12-10T00:50:00Z'}]}, []);
  expect(heads).toEqual([{sha:'abc',pushed_at:'2026-12-10T00:50:00Z',push_kind:'force',checks_started_at:'2026-12-10T01:00:00Z',checks_settled_at:'2026-12-10T01:10:00Z',checks_state:'complete',conclusion:'SUCCESS'}]);
});

test('records the measured point cost and remaining allowance', () => {
  const db = openStore(':memory:');
  const ticket = reserveBudget(db,'page',3);
  expect(ticket).not.toBeNull();
  settleBudget(db,ticket!,1,4999,5000,'2026-12-11T01:00:00Z');
  const row = db.query<{note:string;remaining:number;rate_limit:number;reset_at:string},[string]>('SELECT note,remaining,rate_limit,reset_at FROM runs WHERE id=?').get(ticket!);
  expect(row).toEqual({note:'1',remaining:4999,rate_limit:5000,reset_at:'2026-12-11T01:00:00Z'});
  db.close();
});

test('distinguishes pending checks from a completed suite without run timestamps', () => {
  const heads=headsFromResponse({commits:[
    {sha:'pending',suites:[{createdAt:'2026-12-10T01:00:00Z',completedAt:null,conclusion:null,status:'IN_PROGRESS'}]},
    {sha:'unknown',suites:[{createdAt:'2026-12-10T01:00:00Z',completedAt:null,conclusion:'SUCCESS',status:'COMPLETED'}]},
  ],forcePushes:[]},[]);
  expect(heads.map(head => head.checks_state)).toEqual(['pending','unknown']);
});

test('resumes a pull request after the budget ends without repeating successful pages', async () => {
  const db=openStore(':memory:');
  const successes:string[]=[];
  let exhausted=true;
  const reader={graphql:async <T>(kind:string,_estimate:number,_query:string,vars:Record<string,string | number | null>):Promise<T> => {
    const key=`${kind}:${vars.id ?? ''}`;
    if (key === 'check-runs:suite-two' && exhausted) throw new GithubBudgetError();
    successes.push(key);
    const pageInfo={hasNextPage:false,endCursor:null};
    const value=kind === 'pr-commits' ? {repository:{pullRequest:{commits:{nodes:[{commit:{oid:'sha-one'}}],pageInfo}}}}
      : kind === 'pr-force-pushes' ? {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}}
      : kind === 'check-suites' ? {repository:{object:{checkSuites:{nodes:[
        {id:'suite-one',createdAt:'2026-12-01T00:00:00Z',status:'COMPLETED',conclusion:'SUCCESS'},
        {id:'suite-two',createdAt:'2026-12-01T00:01:00Z',status:'COMPLETED',conclusion:'SUCCESS'},
      ],pageInfo}}}}
      : {node:{checkRuns:{nodes:[{completedAt:'2026-12-01T00:10:00Z'}],pageInfo}}};
    return value as T;
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null,updatedAt:'2026-12-01T00:00:00Z',state:'OPEN'};
  await expect(readHeads(reader,pr,[],db)).rejects.toThrow('GitHub budget');
  exhausted=false;
  const heads=await readHeads(reader,pr,[],db);
  expect(heads).toHaveLength(1);
  expect(successes).toEqual(['pr-commits:','pr-force-pushes:','check-suites:','check-runs:suite-one','check-runs:suite-two']);
  db.close();
});

test('reads linked pull requests from their own repository', async () => {
  const reader={graphql:async <T>(_kind:string,_estimate:number,query:string):Promise<T> => {
    expect(query).toContain('repository(owner:\"example\",name:\"other\")');
    return {repository:{p0:{number:42,headRefName:'feature',body:'',createdAt:'2026-12-01',updatedAt:'2026-12-02',state:'OPEN',mergedAt:null,closedAt:null}}} as T;
  }};
  const result=await readLinkedPrsBatch(reader,'example/other',[{key:'ACME-1',number:42}]);
  expect(result.get('ACME-1')?.[0].repo).toBe('example/other');
  expect(result.get('ACME-1')?.[0].number).toBe(42);
});

test('uses an earlier matching transcript push for an ordinary head but not a force push', () => {
  const response={commits:[
    {sha:'abcdef1234567890',suites:[{createdAt:'2026-12-01T02:00:00Z',completedAt:'2026-12-01T03:00:00Z',conclusion:'SUCCESS'}]},
    {sha:'fedcba6543210000',suites:[{createdAt:'2026-12-01T02:00:00Z',completedAt:'2026-12-01T03:00:00Z',conclusion:'SUCCESS'}]},
  ],forcePushes:[{sha:'fedcba6543210000',createdAt:'2026-12-01T01:30:00Z'}]};
  const heads=headsFromResponse(response,[{sha:'abcdef123456',at:'2026-12-01T01:00:00Z'},{sha:'fedcba654321',at:'2026-12-01T01:00:00Z'}]);
  expect(heads[0].pushed_at).toBe('2026-12-01T01:00:00Z');
  expect(heads[0].push_kind).toBe('ordinary');
  expect(heads[1].pushed_at).toBe('2026-12-01T01:30:00Z');
  expect(heads[1].push_kind).toBe('force');
  const adjusted=applyTranscriptPushes(heads,[{sha:'abcdef123456',at:'2026-12-01T00:30:00Z'},{sha:'fedcba654321',at:'2026-12-01T00:30:00Z'}]);
  expect(adjusted[0].pushed_at).toBe('2026-12-01T00:30:00Z');
  expect(adjusted[1].pushed_at).toBe('2026-12-01T01:30:00Z');
});

test('node lookups run with the node repository selected for the GitHub App', async () => {
  const db=openStore(':memory:');
  let selected:string | undefined;
  const reader=new GithubReader(db,async (_args,env) => {
    selected=env.GH_REPO;
    return JSON.stringify({data:{node:{},rateLimit:{cost:1,remaining:99,limit:100,resetAt:'2026-12-11T01:00:00Z'}}});
  });
  await reader.graphql('check-runs',2,'query { node(id:\"x\") { id } rateLimit { cost } }',{},'example/other');
  expect(selected).toBe('example/other');
  db.close();
});

test('the default GitHub executor refuses network access under the test runner', async () => {
  const db=openStore(':memory:');
  const reader=new GithubReader(db);
  await expect(reader.graphql('test',1,'query { rateLimit { cost } }',{},'example/app')).rejects.toThrow('real GitHub call in a test');
  db.close();
});
