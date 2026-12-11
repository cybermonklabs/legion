import { expect, test } from 'bun:test';
import { resolveReturnCause } from './causes';

const end='2026-12-10T12:00:00Z';

test('uses the first finding heading in a reviewer report', async () => {
  const cause=await resolveReturnCause({role:'reviewer',ended_at:end,report:'report-id'},[],async () => '# Review\n\n## Findings\n\n### Missing retry on failure\nDetails.');
  expect(cause).toEqual({cause:'Missing retry on failure',source:'reviewer report'});
});

test('uses a nearby daemon message for a tester or acceptance return', async () => {
  const events=[{type:'message.created',created_at:'2026-12-10T12:01:00Z',payload:{body:"Legion moved this issue from testing back to implementing at the tester's request: final forward merge onto main."}}];
  const cause=await resolveReturnCause({role:'tester',ended_at:end,report:null},events,async () => null);
  expect(cause).toEqual({cause:'final forward merge onto main.',source:'return message'});
});

test('says no cause recorded when neither record contains a finding', async () => {
  const cause=await resolveReturnCause({role:'reviewer',ended_at:end,report:'report-id'},[],async () => '{"head":"abc"}');
  expect(cause).toEqual({cause:'unknown (no cause recorded)',source:'unknown'});
});

test('uses the returning session latest comment before a daemon return message', async () => {
  const events=[
    {type:'comment.created',created_at:'2026-12-10T11:50:00Z',actor:{kind:'session',id:'worker'},payload:{body:'Earlier finding\nDetails'}},
    {type:'comment.created',created_at:'2026-12-10T11:59:00Z',actor:{kind:'session',id:'worker'},payload:{body:'A missing result caused failure\nDetails'}},
    {type:'message.created',created_at:'2026-12-10T12:01:00Z',payload:{body:"Legion moved this issue from testing back to implementing at the tester's request: retry work."}},
  ];
  const cause=await resolveReturnCause({role:'tester',session:'worker',started_at:'2026-12-10T11:00:00Z',ended_at:end,report:null},events,async () => null);
  expect(cause).toEqual({cause:'A missing result caused failure',source:'step comment'});
});

test('reads the first finding from a structured reviewer handoff', async () => {
  const cause=await resolveReturnCause({role:'reviewer',ended_at:end,report:'report-id'},[],async () => JSON.stringify({findings:[{title:'Missing rollback'}]}));
  expect(cause).toEqual({cause:'Missing rollback',source:'reviewer report'});
});
