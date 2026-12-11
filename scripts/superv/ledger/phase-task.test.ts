import { expect, test } from 'bun:test';
import { isPhaseTask } from './phase-task';

test('accepts the phase-task input and rejects a pod wake and a delivery', () => {
  const task='Working copy: branch legion/ACME-1, directory /work.\nContinue Implement the feature. Issue: ACME-1. Phase: implementing. Task: work.';
  const wake="Your issue's pod had been released while it was idle, and this wake brought it back.";
  const resume=`${task} Resume the existing phase work.`;
  const cancelled=`The idle release was cancelled.\n${task}`;
  expect(isPhaseTask('user',task,'ACME-1','implementer')).toBe(true);
  expect(isPhaseTask('user',wake,'ACME-1','implementer')).toBe(false);
  expect(isPhaseTask('custom:envoy-message',task,'ACME-1','implementer')).toBe(false);
  expect(isPhaseTask('user',task,'ACME-2','implementer')).toBe(false);
  expect(isPhaseTask('user',resume,'ACME-1','implementer')).toBe(false);
  expect(isPhaseTask('user',cancelled,'ACME-1','implementer')).toBe(false);
  expect(isPhaseTask('user',task,'ACME-1','tester')).toBe(false);
});

test('does not mistake a resumed phase task for a gated start', () => {
  const start='Working copy: branch legion/ACME-1, directory /work.\nContinue Work. Issue: ACME-1. Phase: implementing.';
  expect(isPhaseTask('user',start,'ACME-1','implementer')).toBe(true);
  expect(isPhaseTask('user',`${start} Resume the existing phase work.`,'ACME-1','implementer')).toBe(false);
});
