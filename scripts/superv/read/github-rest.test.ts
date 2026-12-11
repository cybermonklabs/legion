import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { GithubRestClient, parseIncludedResponse } from './github-rest';

test('parses the status, headers and JSON body from gh api --include', () => {
  expect(parseIncludedResponse('HTTP/2.0 200 OK\r\nLink: <https://api.github.com/x?page=2>; rel="next"\r\nX-RateLimit-Remaining: 42\r\n\r\n[{"state":"pending"}]')).toEqual({status:200,headers:{link:'<https://api.github.com/x?page=2>; rel="next"','x-ratelimit-remaining':'42'},body:[{state:'pending'}]});
});

test('records each REST request without charging GraphQL points', async () => {
  const db=openStore(':memory:');
  const reset=Math.floor(Date.now()/1000)+3600;
  const client=new GithubRestClient(db,async (_args,env) => {
    expect(env.GH_REPO).toBe('example/app');
    return {stdout:`HTTP/2.0 200 OK\r\nX-RateLimit-Remaining: 6000\r\nX-RateLimit-Reset: ${reset}\r\n\r\n[]`,stderr:'',exit:0};
  });
  await client.request('/repos/example/app/commits/abc/statuses?per_page=100','example/app');
  const rows=db.query<{kind:string;note:string},[]>('SELECT kind,note FROM runs').all();
  expect(rows).toHaveLength(1);
  expect(rows[0].kind).toBe('github_rest');
  expect(JSON.parse(rows[0].note).status).toBe(200);
  db.close();
});

test('the default REST transport cannot reach GitHub from bun test', async () => {
  const db=openStore(':memory:');
  const client=new GithubRestClient(db);
  await expect(client.request('/repos/example/app/commits/abc/statuses','example/app')).rejects.toThrow('real GitHub call in a test');
  db.close();
});

test('a saved remaining value below the reserve stops without a request', async () => {
  const db=openStore(':memory:');
  db.run('CREATE TABLE IF NOT EXISTS rest_budget (org TEXT PRIMARY KEY, remaining INTEGER, reset_at TEXT, observed_at TEXT)');
  db.query('INSERT INTO rest_budget(org,remaining,reset_at,observed_at) VALUES(?,?,?,?)').run('example',4999,new Date(Date.now()+3600_000).toISOString(),new Date().toISOString());
  let calls=0;
  const client=new GithubRestClient(db,async () => {calls++;throw Error('should not run');});
  await expect(client.request('/repos/example/app/test','example/app')).rejects.toThrow('REST budget');
  expect(calls).toBe(0);
  db.close();
});

test('learns an unknown budget alone and permits at most four requests in flight', async () => {
  const db=openStore(':memory:');
  let active=0,max=0,calls=0;
  const first=Promise.withResolvers<void>(),four=Promise.withResolvers<void>(),all=Promise.withResolvers<void>();
  const release:(()=>void)[]=[];
  const reset=Math.floor(Date.now()/1000)+3600;
  const client=new GithubRestClient(db,async () => {
    calls++; active++; max=Math.max(max,active);
    if (calls===1) first.resolve();
    if (calls===5) four.resolve();
    if (calls===8) all.resolve();
    const gate=Promise.withResolvers<void>(); release.push(gate.resolve);
    await gate.promise;
    active--;
    return {stdout:`HTTP/2.0 200 OK\r\nX-RateLimit-Remaining: 6000\r\nX-RateLimit-Reset: ${reset}\r\n\r\n[]`,stderr:'',exit:0};
  });
  const requests=Array.from({length:8},()=>client.request('/repos/example/app/test','example/app'));
  await first.promise;
  expect(calls).toBe(1);
  release.shift()!();
  await four.promise;
  expect(active).toBe(4);
  for (const done of release.splice(0)) done();
  await all.promise;
  for (const done of release.splice(0)) done();
  await Promise.all(requests);
  expect(max).toBeLessThanOrEqual(4);
  db.close();
});

test('a response below the reserve stops later requests', async () => {
  const db=openStore(':memory:');
  const reset=Math.floor(Date.now()/1000)+3600;
  let calls=0;
  const client=new GithubRestClient(db,async () => {
    calls++;
    return {stdout:`HTTP/2.0 200 OK\r\nX-RateLimit-Remaining: 4999\r\nX-RateLimit-Reset: ${reset}\r\n\r\n[]`,stderr:'',exit:0};
  });
  await client.request('/repos/example/app/test','example/app');
  await expect(client.request('/repos/example/app/test','example/app')).rejects.toThrow('REST budget');
  expect(calls).toBe(1);
  expect(db.query<{n:number},[]>("SELECT count(*) AS n FROM runs WHERE kind='github_rest_stop'").get()?.n).toBe(1);
  db.close();
});
