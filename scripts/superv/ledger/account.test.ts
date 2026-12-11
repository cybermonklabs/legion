import { expect, test } from 'bun:test';
import { account, type Facts } from './account';

const t = (hour: number) => `2026-12-01T${String(hour).padStart(2,'0')}:00:00Z`;
const base: Facts = {steps:[{id:'s1',role:'implementer',session:'s',started_at:t(0),ended_at:t(6),returned_to:null,result:null}],statuses:[],turns:[],heads:[],asks:[],slots:null,prs:[],sessions:[],waits:[],awaitingChildren:[]};

test('missing slot source is unknown while hours take the next bucket and backlog is off clock', () => {
  const facts: Facts = {...base,statuses:[{status:'backlog',from:t(1),to:t(2)}],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:true},{session:'s',started_at:t(2),ended_at:t(3),made:false}]};
  const result = account('ACME-1',facts,new Date(t(6)));
  expect(result.clock).toBe(5);
  expect(result.buckets.slot_wait).toBe('unknown');
  expect(result.buckets.agent_work).toBe(1);
  expect(result.buckets.idle_wake).toBe(4);
  expect(Object.values(result.buckets).filter((n): n is number => typeof n === 'number').reduce((a,b) => a+b,0)).toBeCloseTo(5,2);
});

test('higher precedence wins overlapping spans', () => {
  const facts: Facts = {...base,slots:[{from:t(0),to:t(1)}],heads:[{ciIntervals:[{from:t(0),to:t(3),state:'pending',reason:'observed'}]}],turns:[{session:'s',started_at:t(0),ended_at:t(4),made:true}],asks:[{opened_at:t(0),answered_at:t(5)}]};
  const result = account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.slot_wait).toBe(1);
  expect(result.buckets.ci_wait).toBe(2);
  expect(result.buckets.agent_work).toBe(1);
  expect(result.buckets.person_wait).toBe(1);
  expect(result.buckets.unknown).toBe(1);
});

test('joins sessionless step by issue title and step window, extending idle wakes to the next change', () => {
  const facts: Facts = {...base,steps:[{...base.steps[0],session:''}],sessions:[{id:'s',title:'Legion implementer · ACME-1'}],turns:[{session:'s',started_at:t(1),ended_at:t(2),made:false},{session:'s',started_at:t(3),ended_at:t(4),made:true}]};
  const result = account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.idle_wake).toBe(2);
  expect(result.buckets.agent_work).toBe(1);
});

test('tags rework from a return to the end of the returning role next step', () => {
  const facts: Facts = {...base,steps:[base.steps[0],{id:'review',role:'reviewer',session:'r',started_at:t(2),ended_at:t(3),returned_to:1,result:'failed',cause:'conflict'}, {id:'next',role:'reviewer',session:'r',started_at:t(4),ended_at:t(5),returned_to:null,result:null}]};
  const result = account('ACME-1',facts,new Date(t(6)));
  expect(result.rework).toBe(2);
  expect(result.reworkCauses).toEqual(['conflict']);
});

test('uses the last merge or now, never a closed unmerged pull request', () => {
  expect(account('ACME-1',{...base,prs:[{merged_at:null,closed_at:t(3)}]},new Date(t(6))).clock).toBe(6);
  expect(account('ACME-1',{...base,prs:[{merged_at:t(3),closed_at:t(3)},{merged_at:t(5),closed_at:t(5)}]},new Date(t(6))).clock).toBe(5);
});

test('an unread pull request source makes the issue clock unknown', () => {
  const result = account('ACME-1',{...base,prs:null},new Date(t(6)));
  expect(result.clock).toBe('unknown');
  expect(result.buckets.ci_wait).toBe('unknown');
  expect(result.unknownReasons).toContain('pull requests not read (GitHub budget)');
});

test('an unread check source marks CI unknown and keeps the hours on the clock', () => {
  const result = account('ACME-1',{...base,heads:null},new Date(t(6)));
  expect(result.clock).toBe(6);
  expect(result.buckets.ci_wait).toBe('unknown');
  expect(result.buckets.unknown).toBe(6);
  expect(result.unknownReasons).toContain('checks not read');
});

test('splits agent work into tool classes without counting concurrent calls twice', () => {
  const facts: Facts = {...base,turns:[{session:'s',started_at:t(0),ended_at:t(2),made:true,calls:[
    {started_at:t(0),ended_at:t(1),class:'git_merge'},
    {started_at:t(0),ended_at:t(1),class:'local_test_build'},
    {started_at:t(1),ended_at:t(2),class:'remote_wait'},
  ]}]};
  const result = account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.agent_work).toBe(2);
  expect(result.agentClasses.git_merge).toBe(1);
  expect(result.agentClasses.local_test_build).toBe(0);
  expect(result.agentClasses.remote_wait).toBe(1);
});

test('an observed pending check consumes CI wait through the current clock', () => {
  const facts:Facts = {...base,heads:[{ciIntervals:[{from:t(1),to:t(6),state:'pending',reason:'observed'}]}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.ci_wait).toBe(5);
});

test('preserves a non-budget pull request failure as its own unknown reason', () => {
  const result=account('ACME-1',{...base,prs:null,prsReason:'pull request read failed: access denied'},new Date(t(6)));
  expect(result.clock).toBe('unknown');
  expect(result.unknownReasons).toContain('pull request read failed: access denied');
  expect(result.unknownReasons).not.toContain('pull requests not read (GitHub budget)');
});

test('a return without a later step of that role remains rework through the clock end', () => {
  const facts:Facts = {...base,steps:[base.steps[0],{id:'review',role:'reviewer',session:'r',started_at:t(1),ended_at:t(2),returned_to:1,result:'failed'}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.rework).toBe(4);
  expect(result.reworkOpen).toEqual([{since:t(2),role:'reviewer'}]);
});

test('an unknown clock makes the rework total unknown', () => {
  const result=account('ACME-1',{...base,prs:null},new Date(t(6)));
  expect(result.rework).toBe('unknown');
});

test('rework tags stay on their buckets without counting the same hour twice', () => {
  const facts:Facts = {...base,steps:[base.steps[0],{id:'r',role:'reviewer',session:'r',started_at:t(0),ended_at:t(1),returned_to:1,result:'failed'}],turns:[{session:'s',started_at:t(1),ended_at:t(3),made:true}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.rework).toBe(5);
  expect(result.reworkByBucket.agent_work).toBe(2);
  expect(result.reworkByBucket.unknown).toBe(3);
});

test('reports the source error when check data could not be read', () => {
  const result=account('ACME-1',{...base,heads:null,headsReason:'check read failed: permission denied'},new Date(t(6)));
  expect(result.buckets.ci_wait).toBe('unknown');
  expect(result.unknownReasons).toContain('check read failed: permission denied');
});

test('does not mistake a failed verdict for a recorded return cause', () => {
  const facts:Facts = {...base,steps:[base.steps[0],{id:'r',role:'reviewer',session:'r',started_at:t(0),ended_at:t(1),returned_to:1,result:'failed'}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.reworkCauses).toEqual(['unknown (no cause recorded)']);
});

test('clips agent work at the end of the joined step', () => {
  const facts:Facts={...base,steps:[{...base.steps[0],ended_at:t(2)},{id:'review',role:'reviewer',session:'r',started_at:t(4),ended_at:t(5),returned_to:null,result:null}],turns:[{session:'s',started_at:t(1),ended_at:t(3),made:true}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.agent_work).toBe(1);
  expect(result.buckets.handoff_wait).toBe(2);
});

test('unreadable status intervals remain unknown instead of becoming CI or idle wake', () => {
  const facts:Facts={...base,heads:[{ciIntervals:[{from:t(0),to:t(2),state:'pending',reason:'observed workflow'},{from:t(2),to:t(4),state:'unknown',reason:'status history unreadable'}]}],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:false}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.ci_wait).toBe(2);
  expect(result.buckets.unknown).toBe(2);
  expect(result.buckets.idle_wake).toBe(2);
  expect(result.unknownReasons).toContain('status history unreadable');
  expect(result.unknownReasons).not.toContain('no source covers these hours');
});

test('observed slot wait outranks an unknown CI interval', () => {
  const facts:Facts={...base,slots:[{from:t(1),to:t(2)}],heads:[{ciIntervals:[{from:t(1),to:t(2),state:'unknown',reason:'status history unreadable'}]}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.slot_wait).toBe(1);
});

test('suite-only timestamps never create CI wait without observed CI intervals', () => {
  const facts:Facts={...base,heads:[{}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.ci_wait).toBe('unknown');
  expect(result.buckets.unknown).toBe(6);
});

test('unread CI makes an open worker turn unknown rather than agent work', () => {
  const facts:Facts={...base,heads:null,headsReason:'head checks unreadable',turns:[{session:'s',started_at:t(1),ended_at:t(5),made:true}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.buckets.agent_work).toBe(0);
  expect(result.buckets.ci_wait).toBe('unknown');
  expect(result.buckets.unknown).toBe(6);
  expect(result.unknownReasons).toContain('head checks unreadable');
});
