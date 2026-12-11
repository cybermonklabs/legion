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
  const heads = headsFromResponse({commits:[{sha:'abc',suites:[{createdAt:'2026-12-10T01:00:00Z'}]}],forcePushes:[{sha:'abc',createdAt:'2026-12-10T00:50:00Z'}]}, []);
  expect(heads).toEqual([{sha:'abc',pushed_at:'2026-12-10T00:50:00Z',push_kind:'force',checks_started_at:null,suites:null,latestStatusContexts:null}]);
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

test('suite timestamps alone do not manufacture check-run start times', () => {
  const heads=headsFromResponse({commits:[
    {sha:'one',suites:[{createdAt:'2026-12-10T01:00:00Z',status:'IN_PROGRESS'}]},
    {sha:'two',suites:[{createdAt:'2026-12-10T01:00:00Z',status:'COMPLETED'}]},
  ],forcePushes:[]},[]);
  expect(heads.map(head => head.checks_started_at)).toEqual([null,null]);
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
      : kind === 'heads-batch' ? {repository:{h0:{status:null,checkSuites:{nodes:[
        {id:'suite-one',createdAt:'2026-12-01T00:00:00Z',status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'example-ci'},checkRuns:{totalCount:2,nodes:[],pageInfo:{hasNextPage:true,endCursor:'next'}}},
        {id:'suite-two',createdAt:'2026-12-01T00:01:00Z',status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'example-ci'},checkRuns:{totalCount:2,nodes:[],pageInfo:{hasNextPage:true,endCursor:'next'}}},
      ],pageInfo}}}}
      : {node:{checkRuns:{nodes:[{completedAt:'2026-12-01T00:10:00Z'}],pageInfo}}};
    return value as T;
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null,updatedAt:'2026-12-01T00:00:00Z',state:'OPEN'};
  await expect(readHeads(reader,pr,[],db)).rejects.toThrow('GitHub budget');
  exhausted=false;
  const heads=await readHeads(reader,pr,[],db);
  expect(heads).toHaveLength(1);
  expect(successes).toEqual(['pr-commits:','pr-force-pushes:','heads-batch:','check-runs:suite-one','check-runs:suite-two']);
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
    if (kind === 'heads-batch') {
      const aliases=[...query.matchAll(/h(\d+):object\(oid:"([0-9a-f]+)"\)/g)];
      return {repository:Object.fromEntries(aliases.map(match => [`h${match[1]}`,{status:null,checkSuites:{nodes:match[2] === recovered ? [{id:'recovered-suite',createdAt:'2026-12-10T00:01:00Z',status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'example-ci'},checkRuns:{totalCount:1,nodes:[{completedAt:'2026-12-10T00:05:00Z'}],pageInfo}}] : [],pageInfo}}]))} as T;
    }
    if (kind === 'check-runs') return {node:{checkRuns:{nodes:[{completedAt:'2026-12-10T00:05:00Z'}],pageInfo}}} as T;
    throw new Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/fork',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null,updatedAt:'2026-12-10T00:00:00Z',state:'OPEN'};
  const heads=await readHeads(reader,pr,[{sha:'abcdef123456',at:'2026-12-10T00:00:00Z'}],db);
  expect(heads.find(head => head.sha === recovered)).toMatchObject({pushed_at:'2026-12-10T00:00:00Z'});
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
    if (kind === 'heads-batch') return {repository:{h0:null}} as T;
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

const sourceSha='a'.repeat(40);
const sourcePr={repo:'example/app',number:77,headRefName:'legion/ACME-2',headRefOid:sourceSha,body:'',openedAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null,updatedAt:'2026-12-10T00:00:00Z',state:'OPEN'};
const sourcePage={hasNextPage:false,endCursor:null};

function sourceReader(suites:unknown[], pages:Record<string,unknown[]>, status:unknown = null) {
  return {graphql:async <T>(kind:string,_estimate:number,query:string,vars:Record<string,string | number | null>):Promise<T> => {
    if (kind === 'pr-commits') return {repository:{pullRequest:{commits:{nodes:[{commit:{oid:sourceSha}}],totalCount:1,pageInfo:sourcePage}}}} as T;
    if (kind === 'pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo:sourcePage}}}} as T;
    if (kind === 'heads-batch') {
      expect(query).toContain(`h0:object(oid:"${sourceSha}")`);
      if (!query.includes('contexts') || !query.includes('createdAt')) throw new Error('status facts not requested');
      if (!query.includes('workflowRun') || !query.includes('runAttempt') || !query.includes('url') || !query.includes('app') || !query.includes('checkSuites(first:10)')) throw new Error('suite facts not requested');
      const withRuns=suites.map(value => {
        const suite=value as {id:string};
        const all=pages[suite.id] ?? [];
        return {...suite,checkRuns:{totalCount:all.length,nodes:all.slice(0,1),pageInfo:{hasNextPage:all.length>1,endCursor:all.length>1?'next':null}}};
      });
      return {repository:{h0:{status,checkSuites:{nodes:withRuns,pageInfo:sourcePage}}}} as T;
    }
    if (kind === 'check-runs') {
      if (!query.includes('name') || !query.includes('startedAt') || !query.includes('completedAt') || !query.includes('status')) throw new Error('run facts not requested');
      const all=pages[String(vars.id)];
      if (!all) throw new Error(`unexpected check-runs for ${vars.id}`);
      const second=vars.cursor === 'next';
      return {node:{checkRuns:{nodes:second ? all.slice(1) : all.slice(0,1),pageInfo:{hasNextPage:!second && all.length > 1,endCursor:!second && all.length > 1 ? 'next' : null}}}} as T;
    }
    throw new Error(`unexpected ${kind}`);
  }};
}

test('preserves Actions workflow identity and paginated non-Actions check facts', async () => {
  const reader=sourceReader([
    {id:'actions',createdAt:'2026-12-10T00:00:00Z',status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'github-actions'},workflowRun:{url:'https://github.com/example/app/actions/runs/12345',runAttempt:2}},
    {id:'other',createdAt:'2026-12-10T00:01:00Z',status:'IN_PROGRESS',conclusion:null,app:{slug:'example-ci'},workflowRun:null},
  ],{
    other:[{name:'external',status:'QUEUED',startedAt:null,completedAt:null},{name:'external-test',status:'IN_PROGRESS',startedAt:'2026-12-10T00:04:00Z',completedAt:null}],
  });
  const [head]=await readHeads(reader,sourcePr);
  expect(head.suites).toEqual([
    {createdAt:'2026-12-10T00:00:00Z',appSlug:'github-actions',workflowRun:{url:'https://github.com/example/app/actions/runs/12345',runId:12345,runAttempt:2},workflowIdentityUnknown:false,runs:[]},
    {createdAt:'2026-12-10T00:01:00Z',appSlug:'example-ci',workflowRun:null,workflowIdentityUnknown:false,runs:[{name:'external',status:'QUEUED',startedAt:null,completedAt:null},{name:'external-test',status:'IN_PROGRESS',startedAt:'2026-12-10T00:04:00Z',completedAt:null}]},
  ]);
});

test('preserves latest status contexts without treating them as history', async () => {
  const reader=sourceReader([],{}, {contexts:[{context:'example/ci',state:'SUCCESS',createdAt:'2026-12-10T00:08:00Z'}]});
  const [head]=await readHeads(reader,sourcePr);
  expect(head.latestStatusContexts).toEqual([{context:'example/ci',state:'SUCCESS',createdAt:'2026-12-10T00:08:00Z'}]);
});

test('missing Actions workflow identity and unreadable source fields remain unknown', async () => {
  const reader=sourceReader([
    {id:'actions',createdAt:null,status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'github-actions'},workflowRun:{url:'https://github.com/example/app/actions/runs/not-a-number',runAttempt:null}},
    {id:'other',createdAt:null,status:'IN_PROGRESS',app:{slug:'example-ci'},workflowRun:null},
  ],{other:[{name:null,status:null,startedAt:null,completedAt:null}]},{contexts:null});
  const [head]=await readHeads(reader,sourcePr);
  expect(head.latestStatusContexts).toBeNull();
  expect(head.suites).toEqual([
    {createdAt:null,appSlug:'github-actions',workflowRun:{url:'https://github.com/example/app/actions/runs/not-a-number',runId:null,runAttempt:null},workflowIdentityUnknown:true,runs:[]},
    {createdAt:null,appSlug:'example-ci',workflowRun:null,workflowIdentityUnknown:false,runs:[{name:null,status:null,startedAt:null,completedAt:null}]},
  ]);
});

test('does not reuse old suite-only checkpoint rows', async () => {
  const db=openStore(':memory:');
  db.query('INSERT INTO head_checkpoint(scope,sha,data) VALUES(?,?,?)').run(JSON.stringify([sourcePr.repo,sourcePr.number,sourcePr.updatedAt,sourcePr.state]),sourceSha,JSON.stringify([{createdAt:'old',completedAt:null,conclusion:null}]));
  db.query('INSERT INTO suite_checkpoint(id,data) VALUES(?,?)').run('actions',JSON.stringify({createdAt:'old',completedAt:null,conclusion:null}));
  const reader=sourceReader([{id:'actions',createdAt:'2026-12-10T00:00:00Z',status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'github-actions'},workflowRun:{url:'https://github.com/example/app/actions/runs/9',runAttempt:1}}],{});
  const [head]=await readHeads(reader,{...sourcePr,headRefOid:null},[],db);
  expect(head.suites?.[0]).toMatchObject({createdAt:'2026-12-10T00:00:00Z',workflowRun:{runId:9,runAttempt:1},runs:[]});
  db.close();
});

test('missing workflow object for an Actions run is unknown', async () => {
  const reader=sourceReader([{id:'actions',createdAt:'2026-12-10T00:00:00Z',status:'IN_PROGRESS',conclusion:null,app:{slug:'github-actions'},workflowRun:null}],{});
  const [head]=await readHeads(reader,sourcePr);
  expect(head.suites?.[0]).toMatchObject({workflowRun:null,workflowIdentityUnknown:true});
});

test('an unreadable check-run page refuses to report an empty list', async () => {
  const base=sourceReader([{id:'other',createdAt:'2026-12-10T00:00:00Z',status:'IN_PROGRESS',conclusion:null,app:{slug:'example-ci'},workflowRun:null}],{other:[{name:'one'},{name:'two'}]});
  const reader={graphql:async <T>(kind:string,estimate:number,query:string,vars:Record<string,string | number | null>):Promise<T> =>
    kind === 'check-runs' ? {node:null} as T : base.graphql<T>(kind,estimate,query,vars)};
  await expect(readHeads(reader,sourcePr)).rejects.toThrow('check runs unreadable');
});

test('latest contexts are refreshed even when completed suites are checkpointed', async () => {
  const db=openStore(':memory:');
  let state='PENDING';
  const suites=[{id:'actions',createdAt:'2026-12-10T00:00:00Z',status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'github-actions'},workflowRun:{url:'https://github.com/example/app/actions/runs/9',runAttempt:1}}];
  const reader={graphql:async <T>(kind:string,estimate:number,query:string,vars:Record<string,string | number | null>):Promise<T> =>
    sourceReader(suites,{}, {contexts:[{context:'example/ci',state,createdAt:'2026-12-10T00:08:00Z'}]}).graphql<T>(kind,estimate,query,vars)};
  const [first]=await readHeads(reader,sourcePr,[],db);
  state='SUCCESS';
  const [second]=await readHeads(reader,sourcePr,[],db);
  expect(first.latestStatusContexts?.[0].state).toBe('PENDING');
  expect(second.latestStatusContexts?.[0].state).toBe('SUCCESS');
  expect(second.suites?.[0]).toMatchObject({workflowRun:{runId:9,runAttempt:1},runs:[]});
  db.close();
});

test('a current head refreshes a completed Actions suite when the workflow reruns', async () => {
  const db=openStore(':memory:');
  const suite={id:'actions',createdAt:'2026-12-10T00:00:00Z',status:'COMPLETED',app:{slug:'github-actions'},workflowRun:{url:'https://github.com/example/app/actions/runs/9',runAttempt:1}};
  const reader=sourceReader([suite],{});
  const [first]=await readHeads(reader,sourcePr,[],db);
  suite.workflowRun.runAttempt=2;
  const [second]=await readHeads(reader,sourcePr,[],db);
  expect(first.suites?.[0]).toMatchObject({workflowRun:{runId:9,runAttempt:1},runs:[]});
  expect(second.suites?.[0]).toMatchObject({workflowRun:{runId:9,runAttempt:2},runs:[]});
  db.close();
});

test('reads check suites on subsequent pages', async () => {
  const base=sourceReader([],{first:[],second:[]});
  const reader={graphql:async <T>(kind:string,estimate:number,query:string,vars:Record<string,string | number | null>):Promise<T> => {
    if (kind === 'heads-batch') return {repository:{h0:{status:null,checkSuites:{nodes:[{id:'first',createdAt:'2026-12-10T00:00:00Z',status:'IN_PROGRESS',conclusion:null,app:{slug:'example-ci'},workflowRun:null,checkRuns:{totalCount:0,nodes:[],pageInfo:sourcePage}}],pageInfo:{hasNextPage:true,endCursor:'next-suite'}}}}} as T;
    if (kind === 'check-suites') {
      expect(vars.cursor).toBe('next-suite');
      return {repository:{object:{checkSuites:{nodes:[{id:'second',createdAt:'2026-12-10T00:01:00Z',status:'IN_PROGRESS',conclusion:null,app:{slug:'example-ci'},workflowRun:null,checkRuns:{totalCount:0,nodes:[],pageInfo:sourcePage}}],pageInfo:sourcePage}}}} as T;
    }
    return base.graphql<T>(kind,estimate,query,vars);
  }};
  const [head]=await readHeads(reader,sourcePr);
  expect(head.suites?.map(suite => suite.createdAt)).toEqual(['2026-12-10T00:00:00Z','2026-12-10T00:01:00Z']);
});

test('an unreadable latest status remains unknown without losing readable check facts', async () => {
  const base=sourceReader([{id:'other',createdAt:'2026-12-10T00:00:00Z',status:'IN_PROGRESS',conclusion:null,app:{slug:'example-ci'},workflowRun:null}],{other:[{name:'build',status:'QUEUED',startedAt:null,completedAt:null}]});
  const reader={graphql:async <T>(kind:string,estimate:number,query:string,vars:Record<string,string | number | null>):Promise<T> => {
    if (kind === 'heads-batch') return {repository:{h0:{checkSuites:{nodes:[{id:'other',createdAt:'2026-12-10T00:00:00Z',status:'IN_PROGRESS',conclusion:null,app:{slug:'example-ci'},workflowRun:null,checkRuns:{totalCount:1,nodes:[{name:'build',status:'QUEUED',startedAt:null,completedAt:null}],pageInfo:sourcePage}}],pageInfo:sourcePage}}}} as T;
    return base.graphql<T>(kind,estimate,query,vars);
  }};
  const [head]=await readHeads(reader,sourcePr);
  expect(head.latestStatusContexts).toBeNull();
  expect(head.suites?.[0].runs?.[0].name).toBe('build');
});

test('a readable null commit status means an empty latest-context list', async () => {
  const pageInfo={hasNextPage:false,endCursor:null};
  const sha='1'.repeat(40);
  const reader={graphql:async <T>(kind:string):Promise<T> => {
    if (kind==='pr-commits') return {repository:{pullRequest:{commits:{nodes:[{commit:{oid:sha}}],totalCount:1,pageInfo}}}} as T;
    if (kind==='pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind==='heads-batch') return {repository:{h0:{status:null,checkSuites:{nodes:[],pageInfo}}}} as T;
    throw Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01',updatedAt:'2026-12-02',state:'OPEN',mergedAt:null,closedAt:null};
  const heads=await readHeads(reader,pr);
  expect(heads[0].latestStatusContexts).toEqual([]);
});

test('pull request reads preserve the current head SHA for status refresh', async () => {
  const sha='a'.repeat(40);
  const reader={graphql:async <T>(_kind:string,_estimate:number,query:string):Promise<T> => {
    expect(query).toContain('headRefOid');
    return {repository:{p0:{nodes:[{number:42,headRefName:'legion/ACME-1',headRefOid:sha,body:'',createdAt:'2026-12-01',updatedAt:'2026-12-02',state:'OPEN',mergedAt:null,closedAt:null}],pageInfo:{hasNextPage:false,endCursor:null}}}} as T;
  }};
  const result=await readPrsBatch(reader,'example/app',[{key:'ACME-1',numbers:[]}]);
  expect(result.get('ACME-1')?.[0].headRefOid).toBe(sha);
});

test('a current open head refreshes suite discovery when a later check appears', async () => {
  const db=openStore(':memory:'),sha='1'.repeat(40),pageInfo={hasNextPage:false,endCursor:null};
  let suiteReads=0;
  const reader={graphql:async <T>(kind:string):Promise<T> => {
    if (kind==='pr-commits') return {repository:{pullRequest:{commits:{nodes:[{commit:{oid:sha}}],totalCount:1,pageInfo}}}} as T;
    if (kind==='pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind==='heads-batch') {suiteReads++;return {repository:{h0:{status:null,checkSuites:{nodes:[{id:'suite-a',createdAt:'2026-12-01T00:00:00Z',status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'other'},workflowRun:null,checkRuns:{totalCount:0,nodes:[],pageInfo}},...(suiteReads>1?[{id:'suite-b',createdAt:'2026-12-02T00:00:00Z',status:'COMPLETED',conclusion:'SUCCESS',app:{slug:'other'},workflowRun:null,checkRuns:{totalCount:0,nodes:[],pageInfo}}]:[])],pageInfo}}}} as T;}
    if (kind==='check-runs') return {node:{checkRuns:{nodes:[{name:'check',status:'COMPLETED',startedAt:'2026-12-01T00:00:00Z',completedAt:'2026-12-01T00:01:00Z'}],pageInfo}}} as T;
    throw Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',headRefOid:sha,body:'',openedAt:'2026-12-01',updatedAt:'2026-12-02',state:'OPEN',mergedAt:null,closedAt:null};
  const [first]=await readHeads(reader,pr,[],db);
  const [second]=await readHeads(reader,pr,[],db);
  expect(first.suites).toHaveLength(1);
  expect(second.suites).toHaveLength(2);
  expect(suiteReads).toBe(2);
  db.close();
});

test('reads 26 heads in 25-head batches and never queries Actions check runs', async () => {
  const pageInfo={hasNextPage:false,endCursor:null};
  const shas=Array.from({length:26},(_,index)=>(index+1).toString(16).padStart(40,'0'));
  const batches:number[]=[];
  const reader={graphql:async <T>(kind:string,_estimate:number,query:string):Promise<T> => {
    if (kind==='pr-commits') return {repository:{pullRequest:{commits:{nodes:shas.map(oid=>({commit:{oid}})),totalCount:26,pageInfo}}}} as T;
    if (kind==='pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind==='heads-batch') {
      expect(query).toContain('checkSuites(first:10)');
      const aliases=[...query.matchAll(/h(\d+):object\(oid:"([0-9a-f]+)"\)/g)];
      batches.push(aliases.length);
      return {repository:Object.fromEntries(aliases.map((match,index) => [`h${match[1]}`,{status:null,checkSuites:{nodes:index === 0 ? [{id:`suite-${match[1]}`,createdAt:'2026-12-01T00:00:00Z',status:'IN_PROGRESS',app:{slug:'github-actions'},workflowRun:{url:'https://github.com/example/app/actions/runs/123',runAttempt:1}}] : [],pageInfo}}]))} as T;
    }
    if (kind==='check-runs') throw Error('Actions check runs must use REST jobs');
    throw Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',headRefOid:shas[25],body:'',openedAt:'2026-12-01',updatedAt:'2026-12-02',state:'MERGED',mergedAt:'2026-12-02',closedAt:'2026-12-02'};
  await readHeads(reader,pr);
  expect(batches).toEqual([25,1]);
});

test('25 heads with empty non-Actions suites need only one head query', async () => {
  const pageInfo={hasNextPage:false,endCursor:null};
  const shas=Array.from({length:25},(_,index)=>(index+1).toString(16).padStart(40,'0'));
  const kinds:string[]=[];
  const reader={graphql:async <T>(kind:string,_estimate:number,query:string):Promise<T> => {
    kinds.push(kind);
    if (kind==='pr-commits') return {repository:{pullRequest:{commits:{nodes:shas.map(oid=>({commit:{oid}})),totalCount:25,pageInfo}}}} as T;
    if (kind==='pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind==='heads-batch') {
      expect(query).toContain('checkRuns(first:20)');
      const aliases=[...query.matchAll(/h(\d+):object\(oid:"([0-9a-f]+)"\)/g)];
      return {repository:Object.fromEntries(aliases.map(match => [`h${match[1]}`,{status:null,checkSuites:{nodes:[{id:`suite-${match[1]}`,createdAt:'2026-12-01T00:00:00Z',status:'COMPLETED',app:{slug:'external-ci'},workflowRun:null,checkRuns:{totalCount:0,nodes:[],pageInfo}}],pageInfo}}]))} as T;
    }
    if (kind==='check-runs') return {node:{checkRuns:{nodes:[],pageInfo}}} as T;
    throw Error(`unexpected ${kind}`);
  }};
  const pr={...sourcePr,headRefOid:shas[0],state:'MERGED',mergedAt:'2026-12-02',closedAt:'2026-12-02'};
  const heads=await readHeads(reader,pr);
  expect(heads).toHaveLength(25);
  expect(heads.every(head => head.suites?.[0].runs?.length===0)).toBe(true);
  expect(kinds.filter(kind => kind==='heads-batch')).toHaveLength(1);
  expect(kinds.filter(kind => kind==='check-runs')).toHaveLength(0);
});

test('records head batch size beside the measured GraphQL cost', async () => {
  const db=openStore(':memory:');
  const pageInfo={hasNextPage:false,endCursor:null};
  const shas=['a'.repeat(40),'b'.repeat(40)];
  const reader=new GithubReader(db,async args => {
    const query=args.find(arg => arg.startsWith('query=')) ?? '';
    const rateLimit={cost:3,remaining:99,limit:100,resetAt:'2026-12-11T01:00:00Z'};
    if (query.includes('commits(first:100')) return JSON.stringify({data:{repository:{pullRequest:{commits:{nodes:shas.map(oid=>({commit:{oid}})),totalCount:2,pageInfo}}},rateLimit}});
    if (query.includes('timelineItems')) return JSON.stringify({data:{repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}},rateLimit}});
    return JSON.stringify({data:{repository:{h0:{status:null,checkSuites:{nodes:[],pageInfo}},h1:{status:null,checkSuites:{nodes:[],pageInfo}}},rateLimit}});
  });
  await readHeads(reader,{...sourcePr,state:'MERGED',mergedAt:'2026-12-02',closedAt:'2026-12-02'});
  expect(db.query('SELECT note,batch_size FROM runs WHERE kind=?').get('github:heads-batch')).toEqual({note:'3',batch_size:2});
  db.close();
});

test('non-Actions suite check runs use 50-item pages', async () => {
  const pageInfo={hasNextPage:false,endCursor:null},sha='a'.repeat(40);
  let reads=0;
  const reader={graphql:async <T>(kind:string,_estimate:number,query:string):Promise<T> => {
    if (kind==='pr-commits') return {repository:{pullRequest:{commits:{nodes:[{commit:{oid:sha}}],totalCount:1,pageInfo}}}} as T;
    if (kind==='pr-force-pushes') return {repository:{pullRequest:{timelineItems:{nodes:[],pageInfo}}}} as T;
    if (kind==='heads-batch') return {repository:{h0:{status:null,checkSuites:{nodes:[{id:'external',createdAt:'2026-12-01T00:00:00Z',status:'COMPLETED',app:{slug:'external-ci'},workflowRun:null,checkRuns:{totalCount:21,nodes:Array.from({length:20},(_,i)=>({name:`run-${i}`})),pageInfo:{hasNextPage:true,endCursor:'next'}}}],pageInfo}}}} as T;
    if (kind==='check-runs') {reads++;expect(query).toContain('checkRuns(first:50');return {node:{checkRuns:{nodes:[{name:'last'}],pageInfo}}} as T;}
    throw Error(`unexpected ${kind}`);
  }};
  const pr={repo:'example/app',number:42,headRefName:'legion/ACME-1',body:'',openedAt:'2026-12-01',updatedAt:'2026-12-02',state:'MERGED',mergedAt:'2026-12-02',closedAt:'2026-12-02'};
  const [head]=await readHeads(reader,pr);
  expect(head.suites?.[0].runs).toHaveLength(21);
  expect(reads).toBe(1);
});
