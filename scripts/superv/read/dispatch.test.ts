import { expect, test } from 'bun:test';
import { stepsFromResponse, statusSpansFromEvents, changesFromEvents, asksFromResponse } from './dispatch';
import { madeChange } from '../ledger/turns';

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

test('selects document versions and worker result comments, not acknowledgements', () => {
  expect(changesFromEvents('ACME-1',[
    {type:'artifact.version',created_at:'a'},
    {type:'comment.created',created_at:'b',actor:{kind:'session',id:'worker'},payload:{body:'Done: https://github.com/example/app/commit/abcdef123456'}},
    {type:'comment.created',created_at:'c',actor:{kind:'session',id:'worker'},payload:{body:'Thanks, I will take a look.'}},
    {type:'message.created',created_at:'d',actor:{kind:'session',id:'other'},payload:{body:'https://github.com/example/app/pull/42'}},
  ], ['worker']).map(row => row.at)).toEqual(['a','b']);
});

test('accepts each result reference and a worker step report', () => {
  const actor={kind:'session',id:'worker'};
  const events=[
    {type:'comment.created',created_at:'a',actor,payload:{body:'https://github.com/example/app/commit/abcdef123456'}},
    {type:'comment.created',created_at:'b',actor,payload:{body:'https://github.com/example/app/pull/42'}},
    {type:'message.created',created_at:'c',actor,payload:{body:'https://github.com/example/app/actions/runs/123'}},
    {type:'comment.created',created_at:'d',actor,payload:{body:'dispatch://ACME-1/result/result-id'}},
    {type:'comment.created',created_at:'e',actor,payload:{body:'dispatch://ACME-1/artifact/spec-md@v2'}},
    {type:'result.recorded',created_at:'g',actor,payload:{id:'result-one'}},
    {type:'handoff.recorded',created_at:'f',actor,payload:{handoff_id:'report-one'}},
  ];
  expect(changesFromEvents('ACME-1',events,['worker'],['report-one']).map(row=>row.at)).toEqual(['a','b','c','d','e','g','f']);
});

test('an acknowledgement inside a turn does not make it a change', () => {
  const events=[{type:'comment.created',created_at:'2026-12-10T12:00:30Z',actor:{kind:'session',id:'worker'},payload:{body:'Thanks, I will take a look.'}}];
  const changes=changesFromEvents('ACME-1',events,['worker']).map(event => ({at:event.at,kind:event.kind,session:event.actor}));
  const turn={session:'worker',started_at:'2026-12-10T12:00:00Z',ended_at:'2026-12-10T12:01:00Z',calls:[]};
  expect(madeChange(turn,changes,[]).made).toBe(false);
});

test('dates an ask from creation to answer or resolution', () => {
  const rows = asksFromResponse('ACME-1',[
    {id:'a',created_at:'2026-12-01T00:00:00Z',asked_of:'person',answer:{at:'2026-12-01T01:00:00Z'},resolution:null},
    {id:'b',created_at:'2026-12-01T02:00:00Z',asked_of:null,answer:null,resolution:{at:'2026-12-01T03:00:00Z'}},
  ]);
  expect(rows).toEqual([
    {issue:'ACME-1',id:'a',opened_at:'2026-12-01T00:00:00Z',answered_at:'2026-12-01T01:00:00Z',asked_of:'person'},
    {issue:'ACME-1',id:'b',opened_at:'2026-12-01T02:00:00Z',answered_at:'2026-12-01T03:00:00Z',asked_of:null},
  ]);
});
