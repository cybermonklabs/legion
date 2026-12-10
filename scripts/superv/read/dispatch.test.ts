import { expect, test } from 'bun:test';
import { stepsFromResponse, statusSpansFromEvents, changesFromEvents } from './dispatch';

test('keeps returned-to step numbers from the response', () => {
  expect(stepsFromResponse({issue:'ACME-1', tasks:[{steps:[{id:'s',task:'work',step:3,role:'reviewer',returned_to:1}]}]})[0].returned_to).toBe(1);
});

test('makes backlog and resumed status spans', () => {
  const events = [
    { type:'issue.created', created_at:'2026-12-01T00:00:00Z', payload:{status:'in_progress'} },
    { type:'issue.updated', created_at:'2026-12-01T01:00:00Z', payload:{status:'backlog',changed:['status']} },
    { type:'issue.updated', created_at:'2026-12-01T03:00:00Z', payload:{status:'in_progress',changed:['status']} },
  ];
  expect(statusSpansFromEvents('ACME-1',events)).toEqual([
    {issue:'ACME-1',status:'in_progress',from:'2026-12-01T00:00:00Z',to:'2026-12-01T01:00:00Z'},
    {issue:'ACME-1',status:'backlog',from:'2026-12-01T01:00:00Z',to:'2026-12-01T03:00:00Z'},
    {issue:'ACME-1',status:'in_progress',from:'2026-12-01T03:00:00Z',to:null},
  ]);
});

test('selects document versions and worker-session comments', () => {
  expect(changesFromEvents('ACME-1',[
    {type:'artifact.version',created_at:'a'},
    {type:'comment.created',created_at:'b',actor:{kind:'session',id:'worker'}},
    {type:'message.created',created_at:'c',actor:{kind:'session',id:'other'}},
  ], ['worker']).map(row => row.at)).toEqual(['a','b']);
});
