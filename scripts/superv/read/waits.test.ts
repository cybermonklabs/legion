import { expect, test } from 'bun:test';
import { dependencyKeys, waitsFromEvents } from './waits';

const t=(h:number) => `2026-12-01T${String(h).padStart(2,'0')}:00:00Z`;
const event=(type:string,h:number,payload:Record<string,unknown>) => ({type,created_at:t(h),payload});

test('uses blocker link and blocker status histories to identify the wait', () => {
  const parent=[event('issue.created',0,{blocked_by:[],status:'in_progress'}),event('issue.updated',1,{blocked_by:['ACME-2'],changed:['blocked_by']}),event('issue.updated',5,{blocked_by:[],changed:['blocked_by']})];
  const blocker=[event('issue.created',0,{status:'in_progress',parent:null}),event('issue.updated',3,{status:'done',changed:['status']})];
  expect(dependencyKeys(parent,[])).toEqual(['ACME-2']);
  expect(waitsFromEvents('ACME-1',parent,[{key:'ACME-2',events:blocker}],[])).toEqual([{from:t(1),to:t(3),reason:'blocker: ACME-2'}]);
});

test('starts an open child wait at the child creation, not its first parent notification', () => {
  const parent=[event('issue.created',0,{blocked_by:[],status:'in_progress'}),event('child.status',2,{child_key:'ACME-2',from:'triage',to:'todo'})];
  const child=[event('issue.created',1,{status:'triage',parent:'ACME-1'}),event('issue.updated',3,{status:'done',changed:['status']})];
  expect(dependencyKeys(parent,['ACME-2'])).toEqual(['ACME-2']);
  expect(waitsFromEvents('ACME-1',parent,[{key:'ACME-2',events:child}],['ACME-2'])).toEqual([{from:t(1),to:t(3),reason:'child: ACME-2'}]);
});

test('fails rather than inventing an empty dependency history', () => {
  const parent=[event('issue.created',0,{blocked_by:['ACME-2'],status:'in_progress'})];
  expect(() => waitsFromEvents('ACME-1',parent,[],[])).toThrow('dependency history missing');
});

test('starts a child wait at reparenting and ends it when the link moves away', () => {
  const parent=[event('issue.created',0,{blocked_by:[],status:'in_progress'}),event('child.status',4,{child_key:'ACME-2',from:'todo',to:'testing'})];
  const child=[event('issue.created',0,{status:'todo',parent:null}),event('issue.updated',2,{parent:'ACME-1',changed:['parent']}),event('issue.updated',5,{parent:'ACME-3',changed:['parent']})];
  expect(waitsFromEvents('ACME-1',parent,[{key:'ACME-2',events:child}],[])).toEqual([{from:t(2),to:t(5),reason:'child: ACME-2'}]);
});

test('an issue.closed event ends a child wait', () => {
  const parent=[event('issue.created',0,{blocked_by:[],status:'in_progress'}),event('child.status',2,{child_key:'ACME-2',from:'todo',to:'testing'})];
  const child=[event('issue.created',1,{status:'todo',parent:'ACME-1'}),event('issue.closed',3,{status:'done'})];
  expect(waitsFromEvents('ACME-1',parent,[{key:'ACME-2',events:child}],['ACME-2'])).toEqual([{from:t(1),to:t(3),reason:'child: ACME-2'}]);
});

test('a parent child.status notification can close a child wait', () => {
  const parent=[event('issue.created',0,{blocked_by:[],status:'in_progress'}),event('child.status',2,{child_key:'ACME-2',from:'todo',to:'testing'}),event('child.status',4,{child_key:'ACME-2',from:'testing',to:'done'})];
  const child=[event('issue.created',1,{status:'todo',parent:'ACME-1'})];
  expect(waitsFromEvents('ACME-1',parent,[{key:'ACME-2',events:child}],['ACME-2'])).toEqual([{from:t(1),to:t(4),reason:'child: ACME-2'}]);
});
