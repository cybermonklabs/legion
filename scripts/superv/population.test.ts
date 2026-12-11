import { expect, test } from 'bun:test';
import { populationFromRows, projectsFromRows, configuredProjects } from './population';
import { openStore } from './store';

const projects = [{key:'ACME',host:'worker-one',repo:'example/app'},{key:'DEMO',host:'worker-two',repo:'example/app'}];
const rows = [
  { host: 'worker-one', title: 'Legion implementer · ACME-12', session_id: 'one' },
  { host: 'worker-two', title: 'Legion reviewer · DEMO-20', session_id: 'two' },
  { host: 'worker-one', title: 'Legion controller', session_id: 'three' },
  { host: 'other', title: 'Legion implementer · ACME-1', session_id: 'four' },
];

test('maps configured hosts to project keys even when sessions are controllers', () => {
  expect(projectsFromRows(rows,projects)).toEqual(['ACME', 'DEMO']);
});

test('joins keyed session titles to issue metadata without controller sessions', async () => {
  const found = await populationFromRows(rows,projects, async key => ({
    key, project: key.split('-')[0], status: 'in_progress', parent: null, resolved_repo: 'example/app',
  }));
  expect(found.map(({ key, project, repo }) => ({ key, project, repo }))).toEqual([
    { key: 'ACME-12', project: 'ACME', repo: 'example/app' },
    { key: 'DEMO-20', project: 'DEMO', repo: 'example/app' },
  ]);
});

test('opens ledger tables', () => {
  const store = openStore(':memory:');
  const tables = store.query<{name: string}, []>("SELECT name FROM sqlite_master WHERE type='table'").all();
  expect(tables.map(row => row.name)).toContain('accounts');
  expect(tables.map(row => row.name)).toContain('outcome');
  expect(tables.map(row => row.name)).toContain('runs');
  store.close();
});

test('keeps sessions and linked pull request numbers for each issue', async () => {
  const found = await populationFromRows(rows,projects, async key => ({
    key,project:key.split('-')[0],status:'in_progress',parent:null,resolved_repo:'example/app',
    pull_request:{repo:'example/other',number:42}, external_links:[{url:'https://github.com/example/app/pull/43'}],
  }));
  expect(found[0].sessions.map(row => row.session_id)).toEqual(['one']);
  expect(found[0].linkedPrs).toEqual([{repo:'example/other',number:42},{repo:'example/app',number:43}]);
});

test('head rows preserve repository and push/check provenance', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO heads(issue,repo,pr,sha,push_kind,checks_state) VALUES('ACME-1','example/app',42,'abc','force','complete')");
  const row=db.query<{repo:string;push_kind:string;checks_state:string},[]>("SELECT repo,push_kind,checks_state FROM heads").get();
  expect(row).toEqual({repo:'example/app',push_kind:'force',checks_state:'complete'});
  db.close();
});

test('retains current child keys for wait-history discovery', async () => {
  const found=await populationFromRows(rows,projects,async key => ({
    key,project:key.split('-')[0],status:'in_progress',parent:null,children:[{key:'ACME-2',status:'todo'}],
  }));
  expect(found[0].children).toEqual(['ACME-2']);
});

test('turn rows retain gated-start evidence', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO turns(issue,session,input_role,gated_start) VALUES('ACME-1','session','user',1)");
  expect(db.query<{input_role:string;gated_start:number},[]>("SELECT input_role,gated_start FROM turns").get()).toEqual({input_role:'user',gated_start:1});
  db.close();
});

test('does not silently omit a discovered host with no project configuration', () => {
  const observed=[{host:'worker-one',title:null,session_id:'s1'},{host:'worker-extra',title:null,session_id:'s2'}];
  expect(() => configuredProjects(observed,projects)).toThrow('worker-extra');
  expect(() => configuredProjects([],projects)).toThrow('no observed hosts');
});

test('head rows retain the observed CI intervals and source facts', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO heads(issue,repo,pr,sha,ci_intervals,ci_sources) VALUES('ACME-1','example/app',42,'abc','[]','{}')");
  expect(db.query<{ci_intervals:string;ci_sources:string},[]>("SELECT ci_intervals,ci_sources FROM heads").get()).toEqual({ci_intervals:'[]',ci_sources:'{}'});
  db.close();
});
