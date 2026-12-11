import { expect, test } from 'bun:test';
import { account, type Facts } from './account';

const t=(hour:number) => `2026-12-01T${String(hour).padStart(2,'0')}:00:00.000Z`;
const step=(id:string,role:string,session:string,start:number,end:number,returned_to:number | null = null) => ({id,role,session,started_at:t(start),ended_at:t(end),returned_to,result:null});
const base:Facts={steps:[step('one','implementer','s',0,2),step('two','reviewer','r',4,6)],statuses:[],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:false,phaseTask:true},{session:'r',started_at:t(5),ended_at:t(6),made:false,phaseTask:true}],sessions:[],heads:[],asks:[],slots:null,prs:[],waits:[],awaitingChildren:[]};

test('a phase task with no release proves held slot for subsequent hours', () => {
  const result=account('ACME-1',base,new Date(t(6)));
  expect(result.slotUnknownHours).toBe(0);
  expect(result.buckets.idle_wake).toBe(3);
});

test('a blocker wait and the gap until the next new step first turn are unknown', () => {
  const result=account('ACME-1',{...base,waits:[{from:t(1),to:t(3),reason:'blocker'}],heads:[{ciIntervals:[{from:t(1),to:t(3),state:'pending',reason:'observed'}]}]},new Date(t(6)));
  expect(result.slotUnknownHours).toBe(4);
  expect(result.buckets.ci_wait).toBe(0);
  expect(result.slotIdleEvidenceHours).toBe(1);
  expect(result.slotUnknownSpans).toEqual([{from:t(1),to:t(2),idleWake:true},{from:t(2),to:t(5),idleWake:false}]);
});

test('an open child wait remains unknown through its end and until a new step first turn', () => {
  const result=account('ACME-1',{...base,waits:[{from:t(1),to:t(3),reason:'child'}]},new Date(t(6)));
  expect(result.slotUnknownHours).toBe(4);
});

test('a slotless merging step is not slot wait', () => {
  const facts:Facts={...base,steps:[step('one','implementer','s',0,1),step('merge','merger','m',1,3)],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:true,phaseTask:true}],waits:[]};
  const result=account('ACME-1',facts,new Date(t(3)));
  expect(result.slotUnknownHours).toBe(0);
});

test('an open child remains unknown even if a slotless phase may overlap it', () => {
  const facts:Facts={...base,steps:[step('one','implementer','s',0,1),step('merge','merger','m',1,3)],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:true,phaseTask:true}],waits:[{from:t(1),to:t(2),reason:'child'}]};
  const result=account('ACME-1',facts,new Date(t(3)));
  expect(result.slotUnknownHours).toBe(2);
  expect(result.buckets.slot_wait).toBe('unknown');
});

test('a return from merging is unknown until the next implementer first turn', () => {
  const facts:Facts={...base,steps:[step('one','implementer','s',0,1),step('merge','merger','m',1,3,1),step('next','implementer','s',3,6)],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:true,phaseTask:true},{session:'s',started_at:t(4),ended_at:t(5),made:false,phaseTask:false},{session:'s',started_at:t(5),ended_at:t(6),made:false,phaseTask:true}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.slotUnknownHours).toBe(2);
  expect(result.slotUnknownSpans).toEqual([{from:t(3),to:t(4),idleWake:false},{from:t(4),to:t(5),idleWake:true}]);
});

test('unknown wait history cannot be treated as an empty wait list', () => {
  const result=account('ACME-1',{...base,waits:null},new Date(t(6)));
  expect(result.slotUnknownHours).toBe(6);
  expect(result.unknownReasons).toContain('dependency history unavailable');
});

test('an Envoy-started turn does not prove a slot after a return', () => {
  const facts:Facts={...base,steps:[step('one','implementer','s',0,1),step('merge','merger','m',1,3,1),step('next','implementer','s',3,6)],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:true,phaseTask:true},{session:'s',started_at:t(4),ended_at:t(6),made:false,phaseTask:false}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.slotUnknownHours).toBe(3);
  expect(result.slotIdleEvidenceHours).toBe(2);
});

test('a phase task during a wait and a resume after it do not prove a held slot', () => {
  const facts:Facts={...base,steps:[step('one','implementer','s',0,6)],turns:[
    {session:'s',started_at:t(0),ended_at:t(1),made:false,phaseTask:true},
    {session:'s',started_at:t(2),ended_at:t(3),made:false,phaseTask:true},
    {session:'s',started_at:t(4),ended_at:t(5),made:false,phaseTask:false},
    {session:'s',started_at:t(5),ended_at:t(6),made:false,phaseTask:true},
  ],waits:[{from:t(1),to:t(3),reason:'blocker'}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.slotUnknownHours).toBe(4);
});

test('unread dependency history carries its source error', () => {
  const result=account('ACME-1',{...base,waits:null,waitsReason:'dependency read failed: access denied'},new Date(t(6)));
  expect(result.unknownReasons).toContain('dependency read failed: access denied');
  expect(result.slotUnknownHours).toBe(6);
});

test('leaving awaiting-children stays unknown until a gated start', () => {
  const facts:Facts={...base,steps:[step('one','implementer','s',0,1),step('next','implementer','s',3,6)],turns:[{session:'s',started_at:t(0),ended_at:t(1),made:true,phaseTask:true},{session:'s',started_at:t(5),ended_at:t(6),made:true,phaseTask:true}],awaitingChildren:[{from:t(1),to:t(3)}]};
  const result=account('ACME-1',facts,new Date(t(6)));
  expect(result.slotUnknownHours).toBe(2);
});
