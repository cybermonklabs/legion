import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { cachedAttemptJobs, cachedAttemptJobsWithReadAt, cachedAttemptMetadata, readAttemptJobs, readAttemptMetadata } from './github-attempts';
import { GithubRestBudgetError } from './github-rest';

const complete={created_at:'2026-12-10T12:00:00Z',started_at:'2026-12-10T12:01:00Z',completed_at:'2026-12-10T12:05:00Z',status:'completed'} as const;

test('reads all job pages for the requested repository and attempt', async () => {
  const paths:string[]=[];
  const jobs=await readAttemptJobs('example/app',123,2,async (path,repo):Promise<{body:unknown;headers:Record<string,string>}> => {
    expect(repo).toBe('example/app');
    paths.push(path);
    if (paths.length === 1) return {body:{total_count:2,jobs:[complete]},headers:{link:'<https://api.github.com/repos/example/app/actions/runs/123/attempts/2/jobs?per_page=100&page=2>; rel="next"'}};
    if (paths.length === 2) return {body:{total_count:2,jobs:[{...complete,started_at:null,completed_at:null,status:'queued'}]},headers:{}};
    throw new Error('unexpected page');
  });
  expect(paths).toEqual(['/repos/example/app/actions/runs/123/attempts/2/jobs?per_page=100','/repos/example/app/actions/runs/123/attempts/2/jobs?per_page=100&page=2']);
  expect(jobs).toEqual([complete,{...complete,started_at:null,completed_at:null,status:'queued'}]);
});

test('a denied or incomplete job read is not an empty answer', async () => {
  await expect(readAttemptJobs('example/app',123,1,async () => { throw new Error('HTTP 403'); })).rejects.toThrow('403');
  await expect(readAttemptJobs('example/app',123,1,async () => ({body:{total_count:1,jobs:[]},headers:{}}))).rejects.toThrow('incomplete');
  await expect(readAttemptJobs('example/app',123,1,async () => ({body:{total_count:1,jobs:[{...complete,created_at:null}]},headers:{}}))).rejects.toThrow('malformed');
});

test('a failed later job page does not return or cache the earlier jobs', async () => {
  const db=openStore(':memory:');
  let calls=0;
  const execute=async () => {
    calls++;
    if (calls === 1) return {body:{total_count:2,jobs:[complete]},headers:{link:'</repos/example/app/actions/runs/123/attempts/1/jobs?per_page=100&page=2>; rel="next"'}};
    throw new Error('HTTP 403');
  };
  await expect(cachedAttemptJobs(db,'example/app',123,1,execute)).rejects.toThrow('403');
  await expect(cachedAttemptJobs(db,'example/app',123,1,execute)).rejects.toThrow('403');
  expect(calls).toBe(3);
  db.close();
});

test('a complete attempt is cached per repository, run and attempt', async () => {
  const db=openStore(':memory:');
  let calls=0;
  const execute=async () => { calls++; return {body:{total_count:1,jobs:[complete]},headers:{}}; };
  expect(await cachedAttemptJobs(db,'example/app',123,1,execute,true)).toEqual([complete]);
  expect(await cachedAttemptJobs(db,'example/app',123,1,execute,true)).toEqual([complete]);
  expect(await cachedAttemptJobs(db,'example/app',123,2,execute,true)).toEqual([complete]);
  expect(calls).toBe(2);
  db.close();
});

test('an unfinished attempt is read again', async () => {
  const db=openStore(':memory:');
  let calls=0;
  const execute=async () => { calls++; return calls === 1 ? {body:{total_count:1,jobs:[{...complete,completed_at:null,status:'in_progress'}]},headers:{}} : {body:{total_count:1,jobs:[complete]},headers:{}}; };
  await cachedAttemptJobs(db,'example/app',123,1,execute,true);
  await cachedAttemptJobs(db,'example/app',123,1,execute,true);
  expect(calls).toBe(2);
  db.close();
});

test('keeps job identifiers for matching direct job rerun requests', async () => {
  const result=await readAttemptJobs('example/app',123,2,async () => ({body:{total_count:1,jobs:[{...complete,id:99}]},headers:{}}));
  expect(result[0].id).toBe('99');
});

const attemptRecord={run_started_at:'2026-12-10T12:00:00Z',status:'completed',run_attempt:2} as const;

test('reads attempt metadata from the requested attempt with its observation time', async () => {
  const before=Date.now();
  const result=await readAttemptMetadata('example/app',123,2,async (path,repo) => {
    expect(path).toBe('/repos/example/app/actions/runs/123/attempts/2');
    expect(repo).toBe('example/app');
    return {body:attemptRecord,headers:{}};
  });
  expect(result.runStartedAt).toBe('2026-12-10T12:00:00Z');
  expect(result.status).toBe('completed');
  expect(result.runAttempt).toBe(2);
  expect(Date.parse(result.readAt)).toBeGreaterThanOrEqual(before);
  expect(Date.parse(result.readAt)).toBeLessThanOrEqual(Date.now());
});

test('refused and malformed attempt metadata remains unknown', async () => {
  const db=openStore(':memory:');
  const refusal=new GithubRestBudgetError('example',0,'2026-12-10T13:00:00Z');
  await expect(cachedAttemptMetadata(db,'example/app',123,2,async () => { throw refusal; })).rejects.toBe(refusal);
  await expect(cachedAttemptMetadata(db,'example/app',123,2,async () => { throw new Error('HTTP 403'); })).rejects.toThrow('403');
  const malformed=[
    {status:'completed',run_attempt:2},
    {...attemptRecord,run_started_at:null},
    {...attemptRecord,run_started_at:'not a date'},
    {run_started_at:attemptRecord.run_started_at,run_attempt:2},
    {...attemptRecord,status:'unknown'},
    {run_started_at:attemptRecord.run_started_at,status:'completed'},
    {...attemptRecord,run_attempt:1},
    {...attemptRecord,run_attempt:'2'},
  ];
  for (const body of malformed) {
    await expect(cachedAttemptMetadata(db,'example/app',123,2,async () => ({body,headers:{}}))).rejects.toThrow('malformed');
  }
  db.close();
});

test('finished attempt metadata is cached with the original read time per attempt', async () => {
  const db=openStore(':memory:');
  let calls=0;
  const execute=async () => { calls++; return {body:attemptRecord,headers:{}}; };
  const first=await cachedAttemptMetadata(db,'example/app',123,2,execute);
  const second=await cachedAttemptMetadata(db,'example/app',123,2,execute);
  expect(second).toEqual(first);
  expect(calls).toBe(1);
  await cachedAttemptMetadata(db,'example/app',124,2,execute);
  expect(calls).toBe(2);
  db.close();
});

test('unfinished attempt metadata is refreshed until completed', async () => {
  const db=openStore(':memory:');
  let calls=0;
  const execute=async () => ({body:{...attemptRecord,status:++calls === 1 ? 'in_progress' : 'completed'},headers:{}});
  expect((await cachedAttemptMetadata(db,'example/app',123,2,execute)).status).toBe('in_progress');
  expect((await cachedAttemptMetadata(db,'example/app',123,2,execute)).status).toBe('completed');
  expect((await cachedAttemptMetadata(db,'example/app',123,2,execute)).status).toBe('completed');
  expect(calls).toBe(2);
  db.close();
});

test('completed jobs are not cached while their attempt is unfinished', async () => {
  const db=openStore(':memory:');
  let calls=0;
  const execute=async () => {
    calls++;
    return {body:{total_count:1,jobs:[{...complete,id:99}]},headers:{}};
  };
  const first=await cachedAttemptJobsWithReadAt(db,'example/app',123,2,execute,false);
  expect(first.jobs[0].id).toBe('99');
  expect(Number.isFinite(Date.parse(first.readAt))).toBe(true);
  await cachedAttemptJobsWithReadAt(db,'example/app',123,2,execute,false);
  expect(calls).toBe(2);
  const finished=await cachedAttemptJobsWithReadAt(db,'example/app',123,2,execute,true);
  expect(await cachedAttemptJobsWithReadAt(db,'example/app',123,2,execute,true)).toEqual(finished);
  expect(calls).toBe(3);
  db.close();
});

test('legacy job cache without an observation time is refreshed for timed reads', async () => {
  const db=openStore(':memory:');
  db.exec('CREATE TABLE attempt_jobs_checkpoint (repo TEXT NOT NULL, run_id TEXT NOT NULL, attempt INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(repo,run_id,attempt))');
  db.query('INSERT INTO attempt_jobs_checkpoint VALUES(?,?,?,?)').run('example/app','123',2,JSON.stringify([complete]));
  let calls=0;
  const result=await cachedAttemptJobsWithReadAt(db,'example/app',123,2,async () => {
    calls++;
    return {body:{total_count:1,jobs:[{...complete,id:99}]},headers:{}};
  },true);
  expect(calls).toBe(1);
  expect(result.jobs[0].id).toBe('99');
  expect(Number.isFinite(Date.parse(result.readAt))).toBe(true);
  db.close();
});

test('job reads propagate a budget refusal without caching', async () => {
  const db=openStore(':memory:');
  const refusal=new GithubRestBudgetError('example',0,'2026-12-10T13:00:00Z');
  await expect(cachedAttemptJobsWithReadAt(db,'example/app',123,2,async () => { throw refusal; },true)).rejects.toBe(refusal);
  const result=await cachedAttemptJobsWithReadAt(db,'example/app',123,2,async () => ({body:{total_count:1,jobs:[{...complete,id:99}]},headers:{}}),true);
  expect(result.jobs[0].id).toBe('99');
  db.close();
});

test('a completed attempt with a complete empty jobs response is cached', async () => {
  const db=openStore(':memory:');
  let calls=0;
  const execute=async () => {calls++;return {body:{total_count:0,jobs:[]},headers:{}};};
  expect(await cachedAttemptJobs(db,'example/app',123,2,execute,true)).toEqual([]);
  expect(await cachedAttemptJobs(db,'example/app',123,2,execute,true)).toEqual([]);
  expect(calls).toBe(1);
  db.close();
});
