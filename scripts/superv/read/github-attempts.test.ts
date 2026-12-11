import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { cachedAttemptJobs, readAttemptJobs } from './github-attempts';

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
  expect(await cachedAttemptJobs(db,'example/app',123,1,execute)).toEqual([complete]);
  expect(await cachedAttemptJobs(db,'example/app',123,1,execute)).toEqual([complete]);
  expect(await cachedAttemptJobs(db,'example/app',123,2,execute)).toEqual([complete]);
  expect(calls).toBe(2);
  db.close();
});

test('an unfinished or empty attempt is read again', async () => {
  const db=openStore(':memory:');
  let calls=0;
  const execute=async () => { calls++; return calls === 1 ? {body:{total_count:1,jobs:[{...complete,completed_at:null,status:'in_progress'}]},headers:{}} : {body:{total_count:1,jobs:[complete]},headers:{}}; };
  await cachedAttemptJobs(db,'example/app',123,1,execute);
  await cachedAttemptJobs(db,'example/app',123,1,execute);
  expect(calls).toBe(2);
  let emptyCalls=0;
  const empty=async () => { emptyCalls++; return {body:{total_count:0,jobs:[]},headers:{}}; };
  await cachedAttemptJobs(db,'example/app',124,1,empty);
  await cachedAttemptJobs(db,'example/app',124,1,empty);
  expect(emptyCalls).toBe(2);
  db.close();
});
