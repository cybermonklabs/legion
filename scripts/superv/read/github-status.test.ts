import { expect, test } from 'bun:test';
import { readStatusHistory } from './github-status';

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
