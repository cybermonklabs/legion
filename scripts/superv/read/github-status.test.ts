import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { GithubRestBudgetError } from './github-rest';
import { ciIntervals } from './settlement';
import { readStatusHistory, cachedStatusHistory } from './github-status';

test('reads every linked status page in chronological order with the repository selected', async () => {
  const calls:{path:string;repo:string}[]=[];
  const result=await readStatusHistory('example/app','abcdef1234567890abcdef1234567890abcdef12',async (path,repo):Promise<{body:unknown;headers:Record<string,string>}> => {
    calls.push({path,repo});
    if (path === '/repos/example/app/commits/abcdef1234567890abcdef1234567890abcdef12/statuses?per_page=100') return {
      body:[{context:'ci',state:'success',created_at:'2026-12-10T12:04:00Z',id:1}],
      headers:{Link:'<https://api.github.com/repos/example/app/commits/abcdef1234567890abcdef1234567890abcdef12/statuses?per_page=100&page=2>; rel="next", <https://api.github.com/repos/example/app/commits/abcdef1234567890abcdef1234567890abcdef12/statuses?per_page=100&page=2>; rel="last"'},
    };
    if (path === '/repos/example/app/commits/abcdef1234567890abcdef1234567890abcdef12/statuses?per_page=100&page=2') return {
      body:[{context:'ci',state:'pending',created_at:'2026-12-10T12:00:00Z'}],headers:{},
    };
    throw new Error(`unexpected request ${path}`);
  });
  expect(result).toEqual([
    {context:'ci',state:'pending',created_at:'2026-12-10T12:00:00Z'},
    {context:'ci',state:'success',created_at:'2026-12-10T12:04:00Z'},
  ]);
  expect(calls).toEqual([
    {path:'/repos/example/app/commits/abcdef1234567890abcdef1234567890abcdef12/statuses?per_page=100',repo:'example/app'},
    {path:'/repos/example/app/commits/abcdef1234567890abcdef1234567890abcdef12/statuses?per_page=100&page=2',repo:'example/app'},
  ]);
});

test('a failed later page fails the whole status history', async () => {
  let calls=0;
  await expect(readStatusHistory('example/app','abc',async () => {
    calls++;
    if (calls === 1) return {body:[{context:'ci',state:'success',created_at:'2026-12-10T12:00:00Z'}],headers:{link:'</repos/example/app/commits/abc/statuses?page=2>; rel="next"'}};
    throw new Error('HTTP 503');
  })).rejects.toThrow('status history');
  expect(calls).toBe(2);
});

test('rejects malformed status pages rather than returning a partial history', async () => {
  for (const body of [null,{},[{context:'ci',state:'success'}],[{context:'ci',state:'bogus',created_at:'2026-12-10T12:00:00Z'}],[{context:'ci',state:'success',created_at:'not-a-time'}]]) {
    await expect(readStatusHistory('example/app','abc',async () => ({body,headers:{}}))).rejects.toThrow('status history');
  }
});

test('rejects malformed, looping and cross-repository pagination links', async () => {
  for (const link of ['not a Link header','</repos/other/app/commits/abc/statuses?page=2>; rel="next"','</repos/example/app/commits/abc/statuses?per_page=100>; rel="next"']) {
    await expect(readStatusHistory('example/app','abc',async () => ({body:[],headers:{link}}))).rejects.toThrow('status history');
  }
});

test('a last-page link without a next link cannot pass as a complete history', async () => {
  await expect(readStatusHistory('example/app','abc',async () => ({
    body:[],
    headers:{link:'</repos/example/app/commits/abc/statuses?per_page=100&page=3>; rel="last"'},
  }))).rejects.toThrow('status history');
});

test('a current open head is reread and a later pending status is retained', async () => {
  const db=openStore(':memory:');
  let reads=0;
  const execute=async () => ({headers:{},body:++reads === 1 ? [{context:'ci',state:'success',created_at:'2026-12-10T01:00:00Z'}] : [{context:'ci',state:'pending',created_at:'2026-12-10T02:00:00Z'},{context:'ci',state:'success',created_at:'2026-12-10T01:00:00Z'}]});
  const first=await cachedStatusHistory(db,'example/app','abc',true,execute);
  const second=await cachedStatusHistory(db,'example/app','abc',true,execute);
  expect(reads).toBe(2);
  expect(first.statuses?.map(row => row.state)).toEqual(['success']);
  expect(second.statuses?.map(row => row.state)).toEqual(['success','pending']);
  db.close();
});

test('a failed refresh marks history unknown from the last good read', async () => {
  const db=openStore(':memory:');
  const first=await cachedStatusHistory(db,'example/app','abc',true,async () => ({body:[{context:'ci',state:'success',created_at:'2026-12-10T01:00:00Z'}],headers:{}}));
  const failed=await cachedStatusHistory(db,'example/app','abc',true,async () => {throw Error('HTTP 403');});
  expect(failed.statuses).toEqual(first.statuses);
  expect(failed.unknownFrom).toBe(first.lastGoodAt);
  expect(failed.error).toContain('403');
  db.close();
});

test('a superseded head uses its stored history instead of fetching again', async () => {
  const db=openStore(':memory:');
  let reads=0;
  const execute=async () => {reads++;return {body:[],headers:{}};};
  await cachedStatusHistory(db,'example/app','abc',false,execute);
  await cachedStatusHistory(db,'example/app','abc',false,execute);
  expect(reads).toBe(1);
  db.close();
});

test('a refresh that omits cached history is unreadable, not an empty success', async () => {
  const db=openStore(':memory:');
  const first=await cachedStatusHistory(db,'example/app','abc',true,async () => ({body:[{context:'ci',state:'success',created_at:'2026-12-10T01:00:00Z'}],headers:{}}));
  const second=await cachedStatusHistory(db,'example/app','abc',true,async () => ({body:[],headers:{}}));
  expect(second.unknownFrom).toBe(first.lastGoodAt);
  expect(second.error).toContain('omitted');
  db.close();
});

test('a latest GraphQL context mismatch is an unreadable refresh', async () => {
  const db=openStore(':memory:');
  const result=await cachedStatusHistory(db,'example/app','abc',true,async () => ({body:[{context:'ci',state:'success',created_at:'2026-12-10T01:00:00Z'}],headers:{}}),[{context:'ci',state:'pending',created_at:'2026-12-10T02:00:00Z'}]);
  expect(result.statuses).toBeNull();
  expect(result.error).toContain('disagrees');
  db.close();
});

test('preserves a shared REST budget stop for the caller', async () => {
  const error=new GithubRestBudgetError('example',4999,'2026-12-11T03:00:00Z');
  await expect(readStatusHistory('example/app','abc',async () => {throw error;})).rejects.toBe(error);
});

test('a new pending status on a current head reopens CI', async () => {
  const db=openStore(':memory:');
  let reads=0;
  const execute=async () => ({headers:{},body:++reads === 1 ? [{context:'ci',state:'success',created_at:'2026-12-10T01:00:00Z'}] : [{context:'ci',state:'pending',created_at:'2026-12-10T02:00:00Z'},{context:'ci',state:'success',created_at:'2026-12-10T01:00:00Z'}]});
  const first=await cachedStatusHistory(db,'example/app','abc',true,execute);
  const second=await cachedStatusHistory(db,'example/app','abc',true,execute);
  const head={pushedAt:'2026-12-10T00:00:00Z',nextPushAt:null,clockEnd:'2026-12-10T03:00:00Z',readAt:'2026-12-10T03:00:00Z',runs:[],attempts:[]};
  const convert=(rows:typeof first.statuses) => rows?.map(row => ({context:row.context,state:row.state,createdAt:row.created_at})) ?? null;
  expect(ciIntervals({...head,statuses:convert(first.statuses)})).toEqual([]);
  expect(ciIntervals({...head,statuses:convert(second.statuses)})).toEqual([{from:'2026-12-10T02:00:00.000Z',to:'2026-12-10T03:00:00.000Z',state:'pending',reason:'commit status pending'}]);
  db.close();
});

test('a superseded head not reread after its last observation is unknown to its end', async () => {
  const db=openStore(':memory:');
  let reads=0;
  const execute=async () => {reads++;return {body:[],headers:{}};};
  const first=await cachedStatusHistory(db,'example/app','abc',false,execute);
  const end=new Date(Date.parse(first.lastGoodAt!)+60_000).toISOString();
  const second=await cachedStatusHistory(db,'example/app','abc',false,execute,undefined,end);
  expect(reads).toBe(1);
  expect(second.unknownFrom).toBe(first.lastGoodAt);
  db.close();
});

test('GraphQL uppercase and REST lowercase status states cross-check as equal', async () => {
  const db=openStore(':memory:');
  const result=await cachedStatusHistory(db,'example/app','abc',true,async () => ({body:[{context:'ci',state:'success',created_at:'2026-12-10T01:00:00Z'}],headers:{}}),[{context:'ci',state:'SUCCESS',created_at:'2026-12-10T01:00:00Z'}]);
  expect(result.error).toBeNull();
  expect(result.statuses?.[0].state).toBe('success');
  db.close();
});

test('a REST context missing from the GraphQL snapshot is not treated as cross-checked', async () => {
  const db=openStore(':memory:');
  const result=await cachedStatusHistory(db,'example/app','abc',true,async () => ({body:[{context:'ci',state:'pending',created_at:'2026-12-10T01:00:00Z'}],headers:{}}),[]);
  expect(result.statuses).toBeNull();
  expect(result.error).toContain('disagrees');
  db.close();
});
