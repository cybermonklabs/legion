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
    const value=kind === 'pr-commits' ? {repository:{pullRequest:{commits:{nodes:[{commit:{oid:'sha-one'}}],totalCount:1,pageInfo}}}}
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

test('recovers a transcript-only head beyond the 250 commit connection cap', async () => {
  const db=openStore(':memory:');
  const pageInfo={hasNextPage:false,endCursor:null};
  const recovered='abcdef1234567890abcdef1234567890abcdef12';
  const repos:string[]=[];
  const reader={graphql:async <T>(kind:string,_estimate:number,query:string,vars:Record<string,string | number | null>,repo?:string):Promise<T> => {
    repos.push(repo ?? '');
    if (kind === 'pr-commits') {
      if (!query.includes('totalCount')) throw new Error('missing totalCount');
      const start=vars.cursor === null ? 0 : vars.cursor === '100' ? 100 : 200;
      const count=start === 200 ? 50 : 100;
      return {repository:{pullRequest:{commits:{nodes:Array.from({length:count},(_,i) => ({commit:{oid:(start+i).toString(16).padStart(40,'0')}})),totalCount:251,pageInfo:{hasNextPage:start < 200,endCursor:start < 200 ? String(start+100) : null}}}}} as T;
    }
    if (kind === 'pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind === 'resolve-push') return {repository:{object:{oid:recovered}}} as T;
    if (kind === 'check-suites') return {repository:{object:{checkSuites:{nodes:vars.oid === recovered ? [{id:'recovered-suite',createdAt:'2026-12-10T00:01:00Z',status:'COMPLETED',conclusion:'SUCCESS'}] : [],pageInfo}}}} as T;
    if (kind === 'check-runs') return {node:{checkRuns:{nodes:[{completedAt:'2026-12-10T00:05:00Z'}],pageInfo}}} as T;
    throw new Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/fork',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null,updatedAt:'2026-12-10T00:00:00Z',state:'OPEN'};
  const heads=await readHeads(reader,pr,[{sha:'abcdef123456',at:'2026-12-10T00:00:00Z'}],db);
  expect(heads.find(head => head.sha === recovered)).toMatchObject({pushed_at:'2026-12-10T00:00:00Z',checks_state:'complete',conclusion:'SUCCESS'});
  expect(repos.every(repo => repo === 'example/fork')).toBe(true);
  db.close();
});

test('a truncated commit connection with an unresolved push refuses a partial CI result', async () => {
  const pageInfo={hasNextPage:false,endCursor:null};
  const reader={graphql:async <T>(kind:string):Promise<T> => {
    if (kind === 'pr-commits') return {repository:{pullRequest:{commits:{nodes:[{commit:{oid:'a'.repeat(40)}}],totalCount:2,pageInfo}}}} as T;
    throw new Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null};
  await expect(readHeads(reader,pr,[],undefined,1)).rejects.toThrow('unresolved push');
});

test('an abbreviated transcript head that GitHub cannot resolve is unknown', async () => {
  const pageInfo={hasNextPage:false,endCursor:null};
  const reader={graphql:async <T>(kind:string):Promise<T> => {
    if (kind === 'pr-commits') return {repository:{pullRequest:{commits:{nodes:[{commit:{oid:'a'.repeat(40)}}],totalCount:2,pageInfo}}}} as T;
    if (kind === 'pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind === 'resolve-push') return {repository:{object:null}} as T;
    throw new Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null};
  await expect(readHeads(reader,pr,[{sha:'abcdef1',at:'2026-12-10T00:00:00Z'}])).rejects.toThrow('cannot resolve pushed head');
});

test('an ambiguous abbreviated pushed head reports an unknown settlement', async () => {
  const pageInfo={hasNextPage:false,endCursor:null};
  const reader={graphql:async <T>(kind:string):Promise<T> => {
    if (kind === 'pr-commits') return {repository:{pullRequest:{commits:{nodes:[],totalCount:1,pageInfo}}}} as T;
    if (kind === 'pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind === 'resolve-push') throw new Error('ambiguous object name');
    throw new Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null};
  await expect(readHeads(reader,pr,[{sha:'abcdef1',at:'2026-12-10T00:00:00Z'}])).rejects.toThrow('cannot resolve pushed head abcdef1');
});

test('a recovered full pushed head that GitHub cannot read leaves CI unknown', async () => {
  const pageInfo={hasNextPage:false,endCursor:null};
  const missing='abcdef1234567890abcdef1234567890abcdef12';
  const reader={graphql:async <T>(kind:string):Promise<T> => {
    if (kind === 'pr-commits') return {repository:{pullRequest:{commits:{nodes:[],totalCount:1,pageInfo}}}} as T;
    if (kind === 'pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind === 'check-suites') return {repository:{object:null}} as T;
    throw new Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null};
  await expect(readHeads(reader,pr,[{sha:missing,at:'2026-12-10T00:00:00Z'}])).rejects.toThrow('cannot read pushed head');
});

test('a truncated commit connection with no transcript push evidence is unknown', async () => {
  const reader={graphql:async <T>() => ({repository:{pullRequest:{commits:{totalCount:251,nodes:Array.from({length:250},(_,n)=>({commit:{oid:n.toString(16).padStart(40,'0')}})),pageInfo:{hasNextPage:false,endCursor:null}}}}} as T)};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null,updatedAt:'2026-12-01T00:00:00Z',state:'OPEN'};
  await expect(readHeads(reader,pr,[],undefined,0)).rejects.toThrow('CI settlement unknown');
});
