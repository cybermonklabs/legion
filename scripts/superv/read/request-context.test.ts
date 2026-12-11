import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { GithubRestClient } from './github-rest';
import { GithubReader } from './github';
import { requestContext } from './request-context';

test('concurrent REST reads retain their own issue and run attribution', async () => {
  const db=openStore(':memory:');
  const reset=Math.floor(Date.now()/1000)+3600;
  const client=new GithubRestClient(db,async () => ({stdout:`HTTP/2.0 200 OK\r\nX-RateLimit-Remaining: 6000\r\nX-RateLimit-Reset: ${reset}\r\n\r\n[]`,stderr:'',exit:0}));
  await Promise.all(['ACME-1','ACME-2'].map(issue => requestContext.run({runId:'run',issue},() => client.request('/repos/example/app/test','example/app'))));
  expect(db.query<{run_id:string;issue:string},[]>("SELECT run_id,issue FROM runs WHERE kind='github_rest' ORDER BY issue").all()).toEqual([{run_id:'run',issue:'ACME-1'},{run_id:'run',issue:'ACME-2'}]);
  db.close();
});

test('GraphQL budget reservations retain their issue attribution', async () => {
  const db=openStore(':memory:');
  const client=new GithubReader(db,async () => JSON.stringify({data:{rateLimit:{cost:1,remaining:9000,limit:10000,resetAt:'2026-12-11T03:00:00Z'}}}));
  await requestContext.run({runId:'run',issue:'ACME-1'},() => client.graphql('test',1,'query { rateLimit { cost } }',{},'example/app'));
  expect(db.query<{run_id:string;issue:string},[]>("SELECT run_id,issue FROM runs WHERE kind='github:test'").get()).toEqual({run_id:'run',issue:'ACME-1'});
  db.close();
});
