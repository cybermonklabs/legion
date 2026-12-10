import { expect, test } from 'bun:test';
import { account, type Facts } from './account';

const t = (hour: number) => `2026-12-01T${String(hour).padStart(2,'0')}:00:00Z`;
const base: Facts = {steps:[{id:'s1',role:'implementer',session:'s',started_at:t(0),ended_at:t(6),returned_to:null,result:null}],statuses:[],turns:[],heads:[],asks:[],slots:null,prs:[],sessions:[]};

test('missing slot source is unknown while hours take the next bucket and backlog is off clock', () => {
  const facts: Facts = {...base,statuses:[{status:'backlog',from:t(1),to:t(2)}],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:true},{session:'s',started_at:t(2),ended_at:t(3),made:false}]};
  const result = account('ACME-1',facts,new Date(t(6)));
  expect(result.clock).toBe(5);
  expect(result.buckets.slot_wait).toBe('unknown');
  expect(result.buckets.agent_work).toBe(1);
  expect(result.buckets.idle_wake).toBe(4);
  expect(Object.values(result.buckets).filter((n): n is number => typeof n === 'number').reduce((a,b) => a+b,0)).toBeCloseTo(result.clock,2);
});

test('higher precedence wins overlapping spans', () => {
  const facts: Facts = {...base,slots:[{from:t(0),to:t(1)}],heads:[{checks_started_at:t(0),checks_settled_at:t(3)}],turns:[{session:'s',started_at:t(0),ended_at:t(4),made:true}],asks:[{opened_at:t(0),answered_at:t(5)}]};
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
  const facts: Facts = {...base,steps:[base.steps[0],{id:'review',role:'reviewer',session:'r',started_at:t(2),ended_at:t(3),returned_to:1,result:'conflict'}, {id:'next',role:'reviewer',session:'r',started_at:t(4),ended_at:t(5),returned_to:null,result:null}]};
  const result = account('ACME-1',facts,new Date(t(6)));
  expect(result.rework).toBe(2);
  expect(result.reworkCauses).toEqual(['conflict']);
});

test('uses the last merge or now, never a closed unmerged pull request', () => {
  expect(account('ACME-1',{...base,prs:[{merged_at:null,closed_at:t(3)}]},new Date(t(6))).clock).toBe(6);
  expect(account('ACME-1',{...base,prs:[{merged_at:t(3),closed_at:t(3)},{merged_at:t(5),closed_at:t(5)}]},new Date(t(6))).clock).toBe(5);
});
