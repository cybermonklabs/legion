import { expect, test } from 'bun:test';
import { callsFromRows, groupTranscripts, pushesFromTranscripts, pushEvidenceFromTranscripts } from './transcripts';

test('failed call gets a signature from its matching tool-result first line', () => {
  const calls = [{session_id:'s',call_id:'call-1',is_error:true,exit_code:1,command:'make',tool:'bash',started_at:'2026-12-10 12:00:00.000',ended_at:'2026-12-10 12:00:01.000',duration_s:1}];
  const messages = [{session_id:'s',tool_call_id:'call-1',role:'toolResult',kind:'tool_result',text:'build failed at 1234 abcdef99\nextra detail',ts:'2026-12-10 12:00:01.000'}];
  const [call] = callsFromRows(calls,messages);
  expect(call.error_sig).toBe('build failed at');
});

test('groups message and call rows by session and keeps failed-call signatures', () => {
  const rows = groupTranscripts(
    [{session_id:'s1',ts:'2026-12-10 00:00:00.000',role:'user',kind:'user',tool_call_id:null,text:''},{session_id:'s2',ts:'2026-12-10 00:00:01.000',role:'toolResult',kind:'tool_result',tool_call_id:'c2',text:'network failed 123'}],
    [{session_id:'s2',call_id:'c2',is_error:true,exit_code:1,command:'x',tool:'bash',started_at:'2026-12-10 00:00:00.000',ended_at:'2026-12-10 00:00:01.000',duration_s:1}],
  );
  expect(rows.get('s1')?.messages).toHaveLength(1);
  expect(rows.get('s2')?.calls[0].error_sig).toBe('network failed');
});

test('reads the time and revision of a successful push to the exact issue bookmark', () => {
  const calls = [
    {session_id:'s',call_id:'p1',is_error:false,exit_code:0,command:'jj git push',tool:'bash',started_at:'2026-12-10 12:00:00.000',ended_at:'2026-12-10 12:00:01.000',duration_s:1},
    {session_id:'s',call_id:'p2',is_error:false,exit_code:1,command:'jj git push',tool:'bash',started_at:'2026-12-10 13:00:00.000',ended_at:'2026-12-10 13:00:01.000',duration_s:1},
  ];
  const messages = [
    {session_id:'s',tool_call_id:'p1',role:'toolResult',kind:'tool_result',ts:'2026-12-10 12:00:01.000',text:'Changes to push to origin:\n  bookmark: legion/ACME-1 [move forward from abcdef123456 to 012345abcdef]\n'},
    {session_id:'s',tool_call_id:'p2',role:'toolResult',kind:'tool_result',ts:'2026-12-10 13:00:01.000',text:'Changes to push to origin:\n  bookmark: legion/ACME-1 [move forward from abcdef123456 to 999999abcdef]\n'},
  ];
  expect(pushesFromTranscripts('ACME-1',calls,messages)).toEqual([{sha:'012345abcdef',at:'2026-12-10 12:00:00.000'}]);
});

test('extracts issue heads from git and jj push output and counts unreadable pushes', () => {
  const call=(id:string,command:string) => ({session_id:'s',call_id:id,is_error:false,exit_code:0,command,tool:'bash',started_at:'2026-12-10 12:00:00.000',ended_at:'2026-12-10 12:00:01.000',duration_s:1});
  const result=(id:string,text:string) => ({session_id:'s',tool_call_id:id,role:'toolResult',kind:'tool_result',ts:'2026-12-10 12:00:01.000',text});
  const calls=[call('git','git push origin legion/ACME-1'),call('jj','jj git push'),call('new','git push origin legion/ACME-1'),call('other','git push origin legion/ACME-2'),call('empty','git push origin legion/ACME-1')];
  const messages=[
    result('git','To github.com:example/app.git\n   abcdef1..1234567  legion/ACME-1 -> legion/ACME-1\n'),
    result('jj','Changes to push to origin:\n  bookmark: legion/ACME-1 [move sideways from abcdef123456 to 012345abcdef]\n'),
    result('new','To github.com:example/app.git\n * [new branch] legion/ACME-1 -> legion/ACME-1\n'),
    result('other','To github.com:example/app.git\n   abcdef1..7654321 legion/ACME-2 -> legion/ACME-2\n'),
  ];
  expect(pushEvidenceFromTranscripts('ACME-1',calls,messages)).toEqual({
    pushes:[{sha:'1234567',at:'2026-12-10 12:00:00.000'},{sha:'012345abcdef',at:'2026-12-10 12:00:00.000'}],
    unresolved:2,
  });
});

test('reads porcelain git pushes and jj additions without treating deletions as heads', () => {
  const calls=['git','jj','delete'].map(id => ({session_id:'s',call_id:id,is_error:false,exit_code:0,command:id === 'jj' ? 'jj git push' : 'git push --porcelain',tool:'bash',started_at:'2026-12-10 12:00:00.000',ended_at:'2026-12-10 12:00:01.000',duration_s:1}));
  const messages=[
    {session_id:'s',tool_call_id:'git',role:'toolResult',kind:'tool_result',ts:null,text:'To origin\n+\trefs/heads/legion/ACME-1:refs/heads/legion/ACME-1\tabcdef1...1234567 (forced update)\nDone'},
    {session_id:'s',tool_call_id:'jj',role:'toolResult',kind:'tool_result',ts:null,text:'Changes to push to origin:\n  bookmark: legion/ACME-1 [add to fedcba987654]\n'},
    {session_id:'s',tool_call_id:'delete',role:'toolResult',kind:'tool_result',ts:null,text:'To origin\n - [deleted] legion/ACME-1\n'},
  ];
  expect(pushEvidenceFromTranscripts('ACME-1',calls,messages)).toEqual({pushes:[
    {sha:'1234567',at:'2026-12-10 12:00:00.000'},
    {sha:'fedcba987654',at:'2026-12-10 12:00:00.000'},
  ],unresolved:0});
});
