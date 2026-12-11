import { expect, test } from 'bun:test';
import { ciIntervals, type CIHead } from './settlement';

const t0='2026-12-10T00:00:00.000Z', t1='2026-12-10T01:00:00.000Z', t2='2026-12-10T02:00:00.000Z';
const t3='2026-12-10T03:00:00.000Z', t4='2026-12-10T04:00:00.000Z', t5='2026-12-10T05:00:00.000Z';
const t6='2026-12-10T06:00:00.000Z', t8='2026-12-10T08:00:00.000Z';
const head:CIHead={pushedAt:t0,nextPushAt:t8,clockEnd:t8,readAt:t8,runs:[],statuses:[],attempts:[]};
const run=(name:string,startedAt:string,completedAt:string|null) => ({name,suiteCreatedAt:startedAt,startedAt,completedAt,attemptId:null,status:completedAt ? 'COMPLETED' : 'IN_PROGRESS'});
const job=(createdAt:string,startedAt:string | null,completedAt:string | null) => ({createdAt,startedAt,completedAt,status:completedAt ? 'completed' : 'in_progress'});

test('zero-run suites and checks that never report add no wait', () => {
  expect(ciIntervals(head)).toEqual([]);
  expect(ciIntervals({...head,runs:[run('build',t0,t2),run('test',t1,t3)]})).toEqual([
    {from:t0,to:t3,state:'pending',reason:'check run pending'},
  ]);
});

test('a pending commit status ends at the next final status in its context', () => {
  expect(ciIntervals({...head,statuses:[{context:'deploy',state:'pending',createdAt:t1},{context:'other',state:'success',createdAt:t2},{context:'deploy',state:'success',createdAt:t3}]})).toEqual([
    {from:t1,to:t3,state:'pending',reason:'commit status pending'},
  ]);
});

test('a late Actions attempt leaves the earlier gap outside CI wait', () => {
  expect(ciIntervals({...head,runs:[run('build',t0,t1)],attempts:[{id:'wf:1',runStartedAt:t3,status:'COMPLETED',jobs:[job(t3,t4,t5)],readAt:t8}]})).toEqual([
    {from:t0,to:t1,state:'pending',reason:'check run pending'},
    {from:t3,to:t5,state:'pending',reason:'Actions attempt pending'},
  ]);
});

test('an unreadable status history is unknown, not empty', () => {
  expect(ciIntervals({...head,statuses:null})).toEqual([{from:t0,to:t8,state:'unknown',reason:'status history unreadable'}]);
});

test('overlapping real runs are unioned', () => {
  expect(ciIntervals({...head,runs:[run('first',t1,t4),run('second',t2,t5)]})).toEqual([
    {from:t1,to:t5,state:'pending',reason:'check run pending'},
  ]);
});

test('a non-Actions run queued for forty minutes is unknown before it starts', () => {
  const started='2026-12-10T01:40:00.000Z';
  expect(ciIntervals({...head,runs:[{...run('build',started,t2),suiteCreatedAt:t1}]})).toEqual([
    {from:t1,to:started,state:'unknown',reason:'run queued time not recorded'},
    {from:started,to:t2,state:'pending',reason:'check run pending'},
  ]);
});

test('an unstarted non-Actions run has unknown timing through read time', () => {
  expect(ciIntervals({...head,runs:[{...run('build',t1,null),startedAt:null}]})).toEqual([
    {from:t1,to:t8,state:'unknown',reason:'run queued time not recorded'},
  ]);
});

test('an Actions attempt covers gaps between its jobs', () => {
  expect(ciIntervals({...head,attempts:[{id:'wf:1',runStartedAt:t0,status:'COMPLETED',jobs:[job(t0,t1,t2),job(t2,t3,t4)],readAt:t6}]})).toEqual([
    {from:t0,to:t4,state:'pending',reason:'Actions attempt pending'},
  ]);
});

test('an unfinished Actions attempt ends its observed wait at read time', () => {
  expect(ciIntervals({...head,attempts:[{id:'wf:1',runStartedAt:t0,status:'IN_PROGRESS',jobs:[job(t0,t1,null)],readAt:t5}]})).toEqual([
    {from:t0,to:t5,state:'pending',reason:'Actions attempt pending'},
  ]);
});

test('a skipped non-Actions run ending before it started adds no interval', () => {
  expect(ciIntervals({...head,runs:[run('skipped',t3,t2)]})).toEqual([]);
});

test('a rerun is a distinct attempt with a two-hour gap after the first', () => {
  const attempts=[{id:'wf:1',runStartedAt:t0,status:'COMPLETED',jobs:[job(t0,t0,t1)],readAt:t8},{id:'wf:2',runStartedAt:t3,status:'COMPLETED',jobs:[job(t3,t3,t4)],readAt:t8}];
  expect(ciIntervals({...head,attempts})).toEqual([
    {from:t0,to:t1,state:'pending',reason:'Actions attempt pending'},
    {from:t3,to:t4,state:'pending',reason:'Actions attempt pending'},
  ]);
});

test('an attempt whose jobs cannot be read is unknown over its known span', () => {
  expect(ciIntervals({...head,attempts:[{id:'wf:1',runStartedAt:null,status:null,jobs:null,previousEnd:t1,readAt:t3}]})).toEqual([
    {from:t1,to:t3,state:'unknown',reason:'attempt not recorded'},
  ]);
});

test('an unbounded unreadable attempt makes the observed head interval unknown', () => {
  expect(ciIntervals({...head,attempts:[{id:'wf:1',runStartedAt:null,status:null,jobs:null,readAt:t8}]})).toEqual([
    {from:t0,to:t8,state:'unknown',reason:'attempt not recorded'},
  ]);
});

test('an attempt includes the concurrency wait before its first job', () => {
  const later='2026-12-10T00:15:00.000Z';
  const attempts=[{id:'wf:1',runStartedAt:t0,status:'COMPLETED',jobs:[job(later,later,t1)],readAt:t8}];
  expect(ciIntervals({...head,attempts})).toEqual([{from:t0,to:t1,state:'pending',reason:'Actions attempt pending'}]);
});

test('an unfinished attempt with no jobs is pending through its read time', () => {
  const attempts=[{id:'wf:1',runStartedAt:t1,status:'IN_PROGRESS',jobs:[],readAt:t3}];
  expect(ciIntervals({...head,attempts})).toEqual([{from:t1,to:t3,state:'pending',reason:'Actions attempt pending'}]);
});

test('a carried-over job cannot start a rerun before the attempt start', () => {
  const attempts=[{id:'wf:2',runStartedAt:t3,status:'COMPLETED',jobs:[job(t0,t0,t1),job(t3,t3,t4)],readAt:t8}];
  expect(ciIntervals({...head,attempts})).toEqual([{from:t3,to:t4,state:'pending',reason:'Actions attempt pending'}]);
});

test('a rerun request over a minute before attempt start leaves the gap unknown', () => {
  const request='2026-12-10T02:55:00.000Z';
  const attempts=[{id:'wf:2',runStartedAt:t3,status:'COMPLETED',jobs:[job(t3,t3,t4)],rerunRequestedAt:request,readAt:t8}];
  expect(ciIntervals({...head,attempts})).toEqual([{from:request,to:t3,state:'unknown',reason:'rerun start uncertain'},{from:t3,to:t4,state:'pending',reason:'Actions attempt pending'}]);
});

test('an unreadable attempt starts its unknown interval at the prior attempt end', () => {
  const attempts=[{id:'wf:2',runStartedAt:null,status:null,jobs:null,previousEnd:t2,readAt:t5}];
  expect(ciIntervals({...head,attempts})).toEqual([{from:t2,to:t5,state:'unknown',reason:'attempt not recorded'}]);
});

test('a rerun requested exactly one minute before start adds no uncertainty', () => {
  const request='2026-12-10T02:59:00.000Z';
  const attempts=[{id:'wf:2',runStartedAt:t3,status:'COMPLETED',jobs:[job(t3,t3,t4)],rerunRequestedAt:request,readAt:t8}];
  expect(ciIntervals({...head,attempts})).toEqual([{from:t3,to:t4,state:'pending',reason:'Actions attempt pending'}]);
});

test('a completed attempt with an unfinished current job is unknown', () => {
  const attempts=[{id:'wf:1',runStartedAt:t1,status:'COMPLETED',jobs:[job(t1,t1,t2),job(t1,t1,null)],readAt:t4}];
  expect(ciIntervals({...head,attempts})).toEqual([{from:t1,to:t4,state:'unknown',reason:'attempt completion unreadable'}]);
});

test('an unreadable refresh makes status time unknown only after the last good read', () => {
  const statuses=[{context:'ci',state:'success',createdAt:t1}];
  expect(ciIntervals({...head,statuses,statusUnknownFrom:t3})).toEqual([{from:t3,to:t8,state:'unknown',reason:'status history unreadable'}]);
});

test('an unreadable attempt ends at the next recorded attempt start', () => {
  const attempts=[
    {id:'wf:1',runStartedAt:null,status:null,jobs:null,readAt:t8},
    {id:'wf:2',runStartedAt:t3,status:'COMPLETED',jobs:[job(t3,t3,t4)],readAt:t8},
  ];
  expect(ciIntervals({...head,attempts})).toEqual([
    {from:t0,to:t3,state:'unknown',reason:'attempt not recorded'},
    {from:t3,to:t4,state:'pending',reason:'Actions attempt pending'},
  ]);
});
