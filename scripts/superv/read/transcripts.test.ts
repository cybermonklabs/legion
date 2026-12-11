import { expect, test } from 'bun:test';
import { callsFromRows, groupTranscripts, pushesFromTranscripts } from './transcripts';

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
