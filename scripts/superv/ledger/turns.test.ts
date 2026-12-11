import { expect, test } from 'bun:test';
import fixture from './fixtures/idle-wakes.json';
import { turnsOf, madeChange } from './turns';
import { classify, patterns, segments } from './toolclass';

test('five wakes and 22 calls have no changes', () => {
  const turns = turnsOf(fixture.messages.filter(message => message.ts < '2026-12-10 18:00:00'),fixture.calls.filter(call => call.started_at < '2026-12-10 18:00:00'),[]);
  expect(turns).toHaveLength(5);
  expect(turns.flatMap(turn => turn.calls)).toHaveLength(22);
  expect(turns.map(turn => madeChange(turn,[],[]).made)).toEqual([false,false,false,false,false]);
  const matches = turns.flatMap(turn => turn.calls).filter(call => call.command?.includes('commit'));
  expect(matches).toHaveLength(6);
  expect(matches.every(call => !madeChange({calls:[call],started_at:call.started_at!,ended_at:call.ended_at!,session:call.session_id},[],[]).made)).toBe(true);
});

test('the later delivery opens a new turn that owns the push', () => {
  const turns=turnsOf(fixture.messages,fixture.calls,[]);
  expect(turns).toHaveLength(6);
  expect(turns.slice(-2).map(turn => madeChange(turn,[],[]).made)).toEqual([false,true]);
  expect(turns.at(-1)?.started_at).toBe('2026-12-10 18:09:41.047');
});

test('splits shell separators only outside quotes', () => {
  expect(segments("cd x && echo 'a;b || c' ; jj log")).toEqual(['cd x',"echo 'a;b || c'",'jj log']);
});

test('each tool pattern matches its positive and not its negative example', () => {
  for (const row of patterns) {
    expect(classify(row.match)).toBe(row.class);
    expect(classify(row.nonmatch)).not.toBe(row.class);
  }
  expect(classify('cd X && jj log')).toBe(classify('jj log'));
});

test('recognises successful commits and pushes but not failed ones', () => {
  const turn = {session:'s',started_at:'2026-12-10 12:00:00.000',ended_at:'2026-12-10 12:05:00.000',calls:[{session_id:'s',call_id:'c',started_at:'2026-12-10 12:01:00.000',ended_at:'2026-12-10 12:02:00.000',exit_code:0,command:'cd x && jj git push',is_error:false}]};
  expect(madeChange(turn,[],[]).made).toBe(true);
  expect(madeChange({...turn,calls:[{...turn.calls[0],exit_code:1}]},[],[]).made).toBe(false);
});

test('a skipped OR branch is not evidence of a push', () => {
  const turn = {session:'s',started_at:'2026-12-10T12:00:00Z',ended_at:'2026-12-10T12:01:00Z',calls:[{session_id:'s',call_id:'c',started_at:'2026-12-10T12:00:00Z',ended_at:'2026-12-10T12:01:00Z',exit_code:0,is_error:false,command:'true || git push'}]};
  expect(madeChange(turn,[],[]).made).toBe(false);
});

test('classifies repository inspection and merge commands as git work', () => {
  expect(classify('cd /work && jj -R . log')).toBe('git_merge');
  expect(classify('git -C /work show HEAD')).toBe('git_merge');
  expect(classify('git merge origin/main')).toBe('git_merge');
});

test('recognises a Kubernetes wait with an environment assignment and options', () => {
  expect(classify('KUBECONFIG=/tmp/config kubectl --context demo -n jobs wait --for=condition=complete job/example')).toBe('remote_wait');
  expect(classify('KUBECONFIG=/tmp/config kubectl --context demo -n jobs get job/example')).not.toBe('remote_wait');
});

test('classifies loop bodies, pipelines, substitutions and mixed commands by precedence', () => {
  expect(classify('for c in a b; do git show \"$c\"; done')).toBe('git_merge');
  expect(classify('echo ready | git log')).toBe('git_merge');
  expect(classify('echo \"$(git log)\"')).toBe('git_merge');
  expect(classify('(git show HEAD)')).toBe('git_merge');
  expect(classify('if true; then git show HEAD; else echo no; fi')).toBe('git_merge');
  expect(classify('kubectl wait --for=condition=complete job/demo && git log')).toBe('remote_wait');
  expect(classify('echo \"git show HEAD\"')).toBe('other');
});

test('does not classify commands written as heredoc data or quoted text', () => {
  expect(classify("cat <<'END'\ngit show HEAD\nEND")).toBe('other');
  expect(classify('echo \"git show HEAD\"')).toBe('other');
});

test('an idle Envoy delivery starts a new turn, but a delivery during a pending call does not', () => {
  const messages = [
    {session_id:'s',ts:'2026-12-10T17:37:31Z',role:'user',kind:'user'},
    {session_id:'s',ts:'2026-12-10T17:38:40Z',role:'assistant',kind:'assistant'},
    {session_id:'s',ts:'2026-12-10T18:09:40Z',role:'custom:legion-workspace-recreated',kind:'system'},
    {session_id:'s',ts:'2026-12-10T18:09:41Z',role:'custom:envoy-message',kind:'system'},
    {session_id:'s',ts:'2026-12-10T18:10:00Z',role:'assistant',kind:'assistant'},
    {session_id:'s',ts:'2026-12-10T18:11:00Z',role:'custom:envoy-message',kind:'system'},
    {session_id:'s',ts:'2026-12-10T18:20:00Z',role:'toolResult',kind:'tool_result'},
    {session_id:'s',ts:'2026-12-10T18:21:00Z',role:'assistant',kind:'assistant'},
  ];
  const calls=[{session_id:'s',call_id:'p',started_at:'2026-12-10T18:10:30Z',ended_at:'2026-12-10T18:20:00Z',exit_code:0,is_error:false,command:'git push'}];
  const turns=turnsOf(messages,calls,[]);
  expect(turns.map(turn => turn.started_at)).toEqual(['2026-12-10T17:37:31Z','2026-12-10T18:09:41Z']);
  expect(turns[0].ended_at).toBe('2026-12-10T17:38:40Z');
  expect(turns.map(turn => madeChange(turn,[],[]).made)).toEqual([false,true]);
});

test('a dry-run push does not make a change', () => {
  const turn={session:'s',started_at:'2026-12-10T12:00:00Z',ended_at:'2026-12-10T12:01:00Z',calls:[{session_id:'s',call_id:'p',started_at:'2026-12-10T12:00:00Z',ended_at:'2026-12-10T12:01:00Z',exit_code:0,is_error:false,command:'jj git push --dry-run'}]};
  expect(madeChange(turn,[],[]).made).toBe(false);
});

test('git commit -n still records a real commit', () => {
  const turn={session:'s',started_at:'2026-12-10T12:00:00Z',ended_at:'2026-12-10T12:01:00Z',calls:[{session_id:'s',call_id:'c',started_at:'2026-12-10T12:00:00Z',ended_at:'2026-12-10T12:01:00Z',exit_code:0,is_error:false,command:'git commit -n -m message'}]};
  expect(madeChange(turn,[],[]).made).toBe(true);
});
