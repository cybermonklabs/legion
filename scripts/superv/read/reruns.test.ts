import { expect, test } from 'bun:test';
import { rerunsFromCalls } from './reruns';

const at='2026-12-10T12:00:00Z';
const call=(command:string,exit_code:number | null=0) => ({session_id:'s',call_id:'c',started_at:at,ended_at:'2026-12-10T12:00:01Z',exit_code,is_error:false,command,tool:'bash',duration_s:1});

test('reads a successful rerun request with environment and repository flags', () => {
  expect(rerunsFromCalls([call('GH_CONFIG_DIR=/tmp/x gh run rerun 123 --failed --repo example/app')])).toEqual([{runId:'123',repo:'example/app',at,callId:'c'}]);
});

test('ignores failed calls, dry runs, quoted text and skipped shell branches', () => {
  expect(rerunsFromCalls([call('gh run rerun 123',1),call('echo "gh run rerun 123"'),call('true || gh run rerun 123')])).toEqual([]);
});

test('does not confuse a job id with the run id', () => {
  expect(rerunsFromCalls([call('gh run rerun --job 99 123 --repo example/app')])).toEqual([{runId:'123',repo:'example/app',at,callId:'c'}]);
  expect(rerunsFromCalls([call('gh run rerun --job 99')])).toEqual([{jobId:'99',at,callId:'c'}]);
});

test('reads direct REST workflow and job rerun requests', () => {
  expect(rerunsFromCalls([call('gh api -X POST repos/example/app/actions/runs/123/rerun-failed-jobs'),call('gh api -X POST repos/example/app/actions/jobs/99/rerun')])).toEqual([
    {runId:'123',repo:'example/app',at,callId:'c'},
    {jobId:'99',repo:'example/app',at,callId:'c'},
  ]);
});
