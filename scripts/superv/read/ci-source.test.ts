import { expect, test } from 'bun:test';
import { readCiForHead } from './ci-source';
import type { HeadRecord,PullRequest } from './github';
import { rerunKey } from './reruns';

const pr:PullRequest={repo:'example/app',number:42,headRefName:'legion/ACME-1',headRefOid:'a'.repeat(40),body:'',openedAt:'2026-12-10T00:00:00Z',updatedAt:'2026-12-10T00:00:00Z',state:'OPEN',mergedAt:null,closedAt:null};
const head:HeadRecord={sha:'a'.repeat(40),pushed_at:'2026-12-10T00:00:00Z',push_kind:'ordinary',checks_started_at:'2026-12-10T00:00:00Z',latestStatusContexts:[],suites:[{createdAt:'2026-12-10T00:00:00Z',appSlug:'github-actions',workflowRun:{url:'https://github.com/example/app/actions/runs/123',runId:123,runAttempt:2},workflowIdentityUnknown:false,runs:[{name:'build',status:'COMPLETED',startedAt:'2026-12-10T03:01:00Z',completedAt:'2026-12-10T04:00:00Z'}]}]};
const clockEnd='2026-12-10T08:00:00Z';

test('joins each attempt record, jobs and rerun request without filling the settled gap', async () => {
  const result=await readCiForHead(pr,head,null,clockEnd,true,[{runId:'123',at:'2026-12-10T02:55:00Z',callId:'r'}],{
    status:async () => ({statuses:[],lastGoodAt:clockEnd,unknownFrom:null,error:null}),
    metadata:async (_repo,_run,n) => ({runStartedAt:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:00:00Z',status:'completed',runAttempt:n,readAt:clockEnd}),
    jobs:async (_repo,_run,n) => ({jobs:[{id:String(n),created_at:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:00:00Z',started_at:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:01:00Z',completed_at:n===1?'2026-12-10T01:00:00Z':'2026-12-10T04:00:00Z',status:'completed'}],readAt:clockEnd}),
  });
  expect(result.intervals).toEqual([
    {from:'2026-12-10T00:00:00.000Z',to:'2026-12-10T01:00:00.000Z',state:'pending',reason:'Actions attempt pending'},
    {from:'2026-12-10T02:55:00.000Z',to:'2026-12-10T03:00:00.000Z',state:'unknown',reason:'rerun start uncertain'},
    {from:'2026-12-10T03:00:00.000Z',to:'2026-12-10T04:00:00.000Z',state:'pending',reason:'Actions attempt pending'},
  ]);
});

test('a refused status history stays unknown instead of becoming zero CI', async () => {
  const result=await readCiForHead(pr,{...head,suites:[]},null,clockEnd,true,[],{
    status:async () => ({statuses:null,lastGoodAt:null,unknownFrom:null,error:'HTTP 403'}),
    metadata:async () => {throw Error('unexpected');},jobs:async () => {throw Error('unexpected');},
  });
  expect(result.intervals).toEqual([{from:'2026-12-10T00:00:00.000Z',to:'2026-12-10T08:00:00.000Z',state:'unknown',reason:'status history unreadable'}]);
});

test('a non-Actions run is unknown while queued and pending after it starts', async () => {
  const other:HeadRecord={...head,suites:[{createdAt:'2026-12-10T00:10:00Z',appSlug:'external-check',workflowRun:null,workflowIdentityUnknown:false,runs:[{name:'external',status:'COMPLETED',startedAt:'2026-12-10T00:40:00Z',completedAt:'2026-12-10T01:00:00Z'}]}]};
  const result=await readCiForHead(pr,other,null,clockEnd,true,[],{status:async () => ({statuses:[],lastGoodAt:clockEnd,unknownFrom:null,error:null}),metadata:async () => {throw Error('unexpected');},jobs:async () => {throw Error('unexpected');}});
  expect(result.intervals).toEqual([
    {from:'2026-12-10T00:10:00.000Z',to:'2026-12-10T00:40:00.000Z',state:'unknown',reason:'run queued time not recorded'},
    {from:'2026-12-10T00:40:00.000Z',to:'2026-12-10T01:00:00.000Z',state:'pending',reason:'check run pending'},
  ]);
});

test('a successful rerun request with no recorded next attempt leaves the tail unknown', async () => {
  const one:HeadRecord={...head,suites:[{...head.suites![0],workflowRun:{url:'https://github.com/example/app/actions/runs/123',runId:123,runAttempt:1}}]};
  const result=await readCiForHead(pr,one,null,clockEnd,true,[{runId:'123',at:'2026-12-10T02:00:00Z',callId:'r'}],{
    status:async () => ({statuses:[],lastGoodAt:clockEnd,unknownFrom:null,error:null}),
    metadata:async (_repo,_run,n) => ({runStartedAt:'2026-12-10T00:00:00Z',status:'completed',runAttempt:n,readAt:clockEnd}),
    jobs:async () => ({jobs:[{id:'1',created_at:'2026-12-10T00:00:00Z',started_at:'2026-12-10T00:00:00Z',completed_at:'2026-12-10T01:00:00Z',status:'completed'}],readAt:clockEnd}),
  });
  expect(result.intervals).toContainEqual({from:'2026-12-10T02:00:00.000Z',to:'2026-12-10T08:00:00.000Z',state:'unknown',reason:'rerun start uncertain'});
});

test('an unreadable latest status cross-check cannot establish complete status history', async () => {
  const result=await readCiForHead(pr,{...head,suites:[],latestStatusContexts:null},null,clockEnd,true,[],{
    status:async () => ({statuses:[],lastGoodAt:clockEnd,unknownFrom:null,error:null}),
    metadata:async () => {throw Error('unexpected');},jobs:async () => {throw Error('unexpected');},
  });
  expect(result.intervals).toEqual([{from:'2026-12-10T00:00:00.000Z',to:'2026-12-10T08:00:00.000Z',state:'unknown',reason:'status history unreadable'}]);
});

test('does not read attempt jobs for a head ending before the issue clock', async () => {
  let calls=0;
  const result=await readCiForHead(pr,head,'2026-12-10T01:00:00Z',clockEnd,false,[],{
    status:async () => {calls++;throw Error('unexpected');},
    metadata:async () => {calls++;throw Error('unexpected');},
    jobs:async () => {calls++;throw Error('unexpected');},
  },'2026-12-10T02:00:00Z');
  expect(result.intervals).toEqual([]);
  expect(calls).toBe(0);
});

test('an Actions workflow with no check runs still reads its unfinished empty attempt', async () => {
  const empty:HeadRecord={...head,suites:[{...head.suites![0],workflowRun:{url:'https://github.com/example/app/actions/runs/123',runId:123,runAttempt:1},runs:[]}]};
  const result=await readCiForHead(pr,empty,null,clockEnd,true,[],{
    status:async () => ({statuses:[],lastGoodAt:clockEnd,unknownFrom:null,error:null}),
    metadata:async (_repo,_run,n) => ({runStartedAt:'2026-12-10T01:00:00Z',status:'in_progress',runAttempt:n,readAt:clockEnd}),
    jobs:async () => ({jobs:[],readAt:clockEnd}),
  });
  expect(result.intervals).toEqual([{from:'2026-12-10T01:00:00.000Z',to:'2026-12-10T08:00:00.000Z',state:'pending',reason:'Actions attempt pending'}]);
});

test('reports which rerun call was associated with this workflow', async () => {
  const result=await readCiForHead(pr,head,null,clockEnd,true,[{runId:'123',at:'2026-12-10T02:55:00Z',callId:'matched'},{runId:'999',at:'2026-12-10T02:55:00Z',callId:'other'}],{
    status:async () => ({statuses:[],lastGoodAt:clockEnd,unknownFrom:null,error:null}),
    metadata:async (_repo,_run,n) => ({runStartedAt:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:00:00Z',status:'completed',runAttempt:n,readAt:clockEnd}),
    jobs:async (_repo,_run,n) => ({jobs:[{id:String(n),created_at:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:00:00Z',started_at:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:00:00Z',completed_at:n===1?'2026-12-10T01:00:00Z':'2026-12-10T04:00:00Z',status:'completed'}],readAt:clockEnd}),
  });
  expect(result.matchedRerunKeys).toEqual([rerunKey({runId:'123',at:'2026-12-10T02:55:00Z',callId:'matched'})]);
});

test('does not match a same-numbered rerun from another repository', async () => {
  const result=await readCiForHead(pr,head,null,clockEnd,true,[{runId:'123',repo:'example/other',at:'2026-12-10T02:55:00Z',callId:'other'}],{
    status:async () => ({statuses:[],lastGoodAt:clockEnd,unknownFrom:null,error:null}),
    metadata:async (_repo,_run,n) => ({runStartedAt:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:00:00Z',status:'completed',runAttempt:n,readAt:clockEnd}),
    jobs:async (_repo,_run,n) => ({jobs:[{id:String(n),created_at:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:00:00Z',started_at:n===1?'2026-12-10T00:00:00Z':'2026-12-10T03:00:00Z',completed_at:n===1?'2026-12-10T01:00:00Z':'2026-12-10T04:00:00Z',status:'completed'}],readAt:clockEnd}),
  });
  expect(result.matchedRerunKeys).toEqual([]);
});

test('a stale status history makes source completeness false after its last good read', async () => {
  const result=await readCiForHead(pr,{...head,suites:[]},null,clockEnd,false,[],{
    status:async () => ({statuses:[],lastGoodAt:'2026-12-10T02:00:00Z',unknownFrom:'2026-12-10T02:00:00Z',error:null}),
    metadata:async () => {throw Error('unexpected');},jobs:async () => {throw Error('unexpected');},
  });
  expect(result.errors).toContain('status history not read through head end');
  expect(result.intervals).toContainEqual({from:'2026-12-10T02:00:00.000Z',to:'2026-12-10T08:00:00.000Z',state:'unknown',reason:'status history unreadable'});
});
