import { expect, test } from 'bun:test';
import { callsFromRows } from './transcripts';

test('failed call gets a signature from its matching tool-result first line', () => {
  const calls = [{session_id:'s',call_id:'call-1',is_error:true,exit_code:1,command:'make',tool:'bash',started_at:'2026-12-10 12:00:00.000',duration_s:1}];
  const messages = [{session_id:'s',tool_call_id:'call-1',role:'toolResult',kind:'tool_result',text:'build failed at 1234 abcdef99\nextra detail'}];
  const [call] = callsFromRows(calls,messages);
  expect(call.error_sig).toBe('build failed at');
});
