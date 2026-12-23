package telemetry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// repositoryCIVersion is the migration of the repository CI views.
const repositoryCIVersion = 20261222110830

// repositoryCIFixture is one day, 2026-12-10, of acme/widgets' CI, with a run and a job of
// 2026-12-11 and a run of acme/gadgets the day's reads must leave out. Pull request 7's head aaaa
// has two required runs, CI (build, then test, then ci-ok, with lint beside build) and PR title
// (pr-title), a run of the workflow Slow that no required check names, and a second attempt of CI;
// its merge group bbbb runs build, test and ci-ok. Head dddd of pull request 8 is still queued.
// Head eeee of pull request 9 has a job written before its steps were read. Head ffff of pull
// request 10 runs PR title, then CI ten minutes later. Run 600 was cancelled with no job, and run 700
// of a push holds a job cancelled at 360 minutes, one cancelled after 1, and one no runner took.
// Pull request 7 entered the merge queue twice, left it once on CI_FAILURE and merged 0.5 s after
// its last removal; 9 merged on its removal of reason MERGE; 8 was dropped by hand; 11 merged into
// release, and 14 closed unmerged. A queue delivery's updated_at is hours before its receipt.
// In acme/edits, head 5555 of pull request 21 has a CI run its push started and, 20 minutes later,
// a PR title run its edit started: each run is made just after the delivery that started it, and an
// edit was received 100 ms after the push. In acme/later, head 6666 of pull request 31 has a CI run
// its push started on 2026-12-10 and another a label started on 2026-12-12, on a self-hosted pool
// whose label names no cores and a GitHub-hosted runner; on 2026-12-12 CI also ran by hand, and a
// push's Lint run completed while its job's last delivery says it is still running. Its workflow
// Check ran on pull request 32 on 2026-12-10 and by hand on 2026-12-12; on 2026-12-12 the store
// also holds a job of a run it does not hold, and a marker. In acme/forks, the build job of pull
// request 41 ran 300 s and 600 s on it and 2,400 s on a fork's run that names no pull request, then
// 300 s in its merge group.
const repositoryCIFixture = `INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, status, conclusion, name, path, event, head_branch, head_sha, pull_requests, created_at, run_started_at, updated_at, delivery_id, received_at, written_at) VALUES
('acme/widgets', 100, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', [7], '2026-12-10 10:00:00', '2026-12-10 10:00:05', '2026-12-10 10:26:05', 'r100', '2026-12-10 10:26:05', now64(3)),
('acme/widgets', 101, 1, 'completed', 3, 'completed', 'success', 'PR title', '.github/workflows/pr-title.yml', 'pull_request_target', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', [7], '2026-12-10 10:00:02', '2026-12-10 10:00:03', '2026-12-10 10:00:45', 'r101', '2026-12-10 10:00:45', now64(3)),
('acme/widgets', 102, 1, 'completed', 3, 'completed', 'success', 'Slow', '.github/workflows/slow.yml', 'pull_request', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', [7], '2026-12-10 10:00:00', '2026-12-10 10:00:01', '2026-12-10 11:00:00', 'r102', '2026-12-10 11:00:00', now64(3)),
('acme/widgets', 100, 2, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', [7], '2026-12-10 10:00:00', '2026-12-10 11:00:00', '2026-12-10 11:05:15', 'r100b', '2026-12-10 11:05:15', now64(3)),
('acme/widgets', 200, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'merge_group', 'gh-readonly-queue/main/pr-7-cccccccccccccccccccccccccccccccccccccccc', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', [], '2026-12-10 12:00:00', '2026-12-10 12:00:01', '2026-12-10 12:21:05', 'r200', '2026-12-10 12:21:05', now64(3)),
('acme/widgets', 300, 1, 'in_progress', 2, 'in_progress', '', 'CI', '.github/workflows/ci.yml', 'pull_request', 'other', 'dddddddddddddddddddddddddddddddddddddddd', [8], '2026-12-10 13:00:00', '2026-12-10 13:00:01', '2026-12-10 13:00:01', 'r300', '2026-12-10 13:00:01', now64(3)),
('acme/widgets', 400, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'third', 'eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee', [9], '2026-12-10 14:00:00', '2026-12-10 14:00:01', '2026-12-10 14:05:05', 'r400', '2026-12-10 14:05:05', now64(3)),
('acme/widgets', 500, 1, 'completed', 3, 'completed', 'success', 'PR title', '.github/workflows/pr-title.yml', 'pull_request_target', 'fourth', 'ffffffffffffffffffffffffffffffffffffffff', [10], '2026-12-10 15:00:00', '2026-12-10 15:00:01', '2026-12-10 15:00:35', 'r500', '2026-12-10 15:00:35', now64(3)),
('acme/widgets', 501, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'fourth', 'ffffffffffffffffffffffffffffffffffffffff', [10], '2026-12-10 15:10:00', '2026-12-10 15:10:01', '2026-12-10 15:50:05', 'r501', '2026-12-10 15:50:05', now64(3)),
('acme/widgets', 600, 1, 'completed', 3, 'completed', 'cancelled', 'CI', '.github/workflows/ci.yml', 'pull_request', 'fifth', '1111111111111111111111111111111111111111', [12], '2026-12-10 16:00:00', '2026-12-10 16:00:01', '2026-12-10 16:00:30', 'r600', '2026-12-10 16:00:30', now64(3)),
('acme/widgets', 700, 1, 'completed', 3, 'completed', 'cancelled', 'Deploy', '.github/workflows/deploy.yml', 'push', 'main', '2222222222222222222222222222222222222222', [], '2026-12-10 01:00:00', '2026-12-10 01:00:01', '2026-12-10 07:02:00', 'r700', '2026-12-10 07:02:00', now64(3)),
('acme/widgets', 800, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'late', '3333333333333333333333333333333333333333', [13], '2026-12-11 01:00:00', '2026-12-11 01:00:01', '2026-12-11 01:10:00', 'r800', '2026-12-11 01:10:00', now64(3)),
('acme/gadgets', 900, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', [7], '2026-12-10 10:00:00', '2026-12-10 10:00:05', '2026-12-10 10:20:00', 'r900', '2026-12-10 10:20:00', now64(3));

INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, status, conclusion, name, workflow_name, head_branch, head_sha, labels, runner_name, created_at, started_at, completed_at, delivery_id, received_at, written_at, runner_group_name, default_branch, steps, steps_read) VALUES
('acme/widgets', 100, 1, 1001, 'completed', 4, 'completed', 'success', 'build', 'CI', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ['ubuntu-24.04'], 'GitHub Actions 1', '2026-12-10 10:00:10', '2026-12-10 10:01:10', '2026-12-10 10:11:10', 'j1001', '2026-12-10 10:11:10', now64(3), 'GitHub Actions', 'main', [(1, 'Set up job', 'completed', 'success', '2026-12-10 10:01:10', '2026-12-10 10:01:20'), (2, 'compile', 'completed', 'success', '2026-12-10 10:01:20', '2026-12-10 10:10:20'), (3, 'Complete job', 'completed', 'success', '2026-12-10 10:11:00', '2026-12-10 10:11:10')], 1),
('acme/widgets', 100, 1, 1002, 'completed', 4, 'completed', 'success', 'lint', 'CI', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ['ubuntu-24.04'], 'GitHub Actions 3', '2026-12-10 10:00:10', '2026-12-10 10:00:20', '2026-12-10 10:05:00', 'j1002', '2026-12-10 10:05:00', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/widgets', 100, 1, 1003, 'completed', 4, 'completed', 'success', 'test', 'CI', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ['linux-4cpu'], 'linux-4cpu-runner-x', '2026-12-10 10:11:15', '2026-12-10 10:13:15', '2026-12-10 10:25:15', 'j1003', '2026-12-10 10:25:15', now64(3), 'Default', 'main', [(1, 'run tests', 'completed', 'success', '2026-12-10 10:13:15', '2026-12-10 10:25:15')], 1),
('acme/widgets', 100, 1, 1004, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ['ubuntu-24.04'], 'GitHub Actions 2', '2026-12-10 10:25:20', '2026-12-10 10:25:30', '2026-12-10 10:26:00', 'j1004', '2026-12-10 10:26:00', now64(3), 'GitHub Actions', 'main', [(1, 'check', 'completed', 'success', '2026-12-10 10:25:30', '2026-12-10 10:26:00')], 1),
('acme/widgets', 101, 1, 1101, 'completed', 4, 'completed', 'success', 'pr-title', 'PR title', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ['ubuntu-24.04'], 'GitHub Actions 4', '2026-12-10 10:00:04', '2026-12-10 10:00:10', '2026-12-10 10:00:40', 'j1101', '2026-12-10 10:00:40', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/widgets', 102, 1, 1201, 'completed', 4, 'completed', 'success', 'slow', 'Slow', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ['ubuntu-24.04-16core'], 'ubuntu-24.04-16core-1', '2026-12-10 10:00:01', '2026-12-10 10:00:02', '2026-12-10 11:00:00', 'j1201', '2026-12-10 11:00:00', now64(3), 'proofs', 'main', [], 1),
('acme/widgets', 100, 2, 1005, 'completed', 4, 'completed', 'success', 'build', 'CI', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ['ubuntu-24.04'], 'GitHub Actions 5', '2026-12-10 11:00:05', '2026-12-10 11:00:10', '2026-12-10 11:05:10', 'j1005', '2026-12-10 11:05:10', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/widgets', 200, 1, 2001, 'completed', 4, 'completed', 'success', 'build', 'CI', 'gh-readonly-queue/main/pr-7-cccccccccccccccccccccccccccccccccccccccc', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', ['ubuntu-24.04'], 'GitHub Actions 6', '2026-12-10 12:00:05', '2026-12-10 12:00:35', '2026-12-10 12:20:35', 'j2001', '2026-12-10 12:20:35', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/widgets', 200, 1, 2003, 'completed', 4, 'completed', 'success', 'test', 'CI', 'gh-readonly-queue/main/pr-7-cccccccccccccccccccccccccccccccccccccccc', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', ['linux-4cpu'], 'linux-4cpu-runner-y', '2026-12-10 12:00:05', '2026-12-10 12:00:06', '2026-12-10 12:05:06', 'j2003', '2026-12-10 12:05:06', now64(3), 'Default', 'main', [], 1),
('acme/widgets', 200, 1, 2002, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'gh-readonly-queue/main/pr-7-cccccccccccccccccccccccccccccccccccccccc', 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', ['ubuntu-24.04'], 'GitHub Actions 7', '2026-12-10 12:20:40', '2026-12-10 12:20:50', '2026-12-10 12:21:00', 'j2002', '2026-12-10 12:21:00', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/widgets', 300, 1, 3001, 'queued', 1, 'queued', '', 'ci-ok', 'CI', 'other', 'dddddddddddddddddddddddddddddddddddddddd', ['ubuntu-24.04'], '', '2026-12-10 13:00:05', NULL, NULL, 'j3001', '2026-12-10 13:00:05', now64(3), '', 'main', [], 1),
('acme/widgets', 400, 1, 4001, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'third', 'eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee', ['ubuntu-24.04'], 'GitHub Actions 8', '2026-12-10 14:00:01', '2026-12-10 14:00:02', '2026-12-10 14:05:00', 'j4001', '2026-12-10 14:05:00', now64(3), '', '', [], 0),
('acme/widgets', 500, 1, 5001, 'completed', 4, 'completed', 'success', 'pr-title', 'PR title', 'fourth', 'ffffffffffffffffffffffffffffffffffffffff', ['ubuntu-24.04'], 'GitHub Actions 9', '2026-12-10 15:00:05', '2026-12-10 15:00:06', '2026-12-10 15:00:30', 'j5001', '2026-12-10 15:00:30', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/widgets', 501, 1, 5011, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'fourth', 'ffffffffffffffffffffffffffffffffffffffff', ['ubuntu-24.04'], 'GitHub Actions 10', '2026-12-10 15:10:10', '2026-12-10 15:10:20', '2026-12-10 15:50:00', 'j5011', '2026-12-10 15:50:00', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/widgets', 700, 1, 7001, 'completed', 4, 'completed', 'cancelled', 'apply', 'Deploy', 'main', '2222222222222222222222222222222222222222', ['linux-4cpu'], 'linux-4cpu-runner-z', '2026-12-10 01:00:05', '2026-12-10 01:00:10', '2026-12-10 07:00:10', 'j7001', '2026-12-10 07:00:10', now64(3), 'Default', 'main', [], 1),
('acme/widgets', 700, 1, 7002, 'completed', 4, 'completed', 'cancelled', 'notify', 'Deploy', 'main', '2222222222222222222222222222222222222222', ['ubuntu-24.04'], 'GitHub Actions 11', '2026-12-10 01:00:05', '2026-12-10 01:00:10', '2026-12-10 01:01:10', 'j7002', '2026-12-10 01:01:10', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/widgets', 700, 1, 7003, 'completed', 4, 'completed', 'cancelled', 'later', 'Deploy', 'main', '2222222222222222222222222222222222222222', ['ubuntu-24.04'], '', '2026-12-10 01:00:05', '2026-12-10 01:00:05', '2026-12-10 07:02:00', 'j7003', '2026-12-10 07:02:00', now64(3), '', 'main', [], 1),
('acme/widgets', 800, 1, 8001, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'late', '3333333333333333333333333333333333333333', ['ubuntu-24.04'], 'GitHub Actions 12', '2026-12-11 01:00:05', '2026-12-11 01:00:10', '2026-12-11 01:09:00', 'j8001', '2026-12-11 01:09:00', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/gadgets', 900, 1, 9001, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'work', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ['ubuntu-24.04'], 'GitHub Actions 13', '2026-12-10 10:00:10', '2026-12-10 10:00:20', '2026-12-10 10:19:00', 'j9001', '2026-12-10 10:19:00', now64(3), 'GitHub Actions', 'main', [], 1);

INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, written_at) VALUES
('github.q1', 'q1', 'e1', 'acme/widgets', 'pr', 'enqueued', 7, '2026-12-10 11:40:00', '{"action":"enqueued","number":7,"base_ref":"main","updated_at":"2026-12-10T09:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q2', 'q2', 'e2', 'acme/widgets', 'pr', 'dequeued', 7, '2026-12-10 11:50:00', '{"action":"dequeued","number":7,"base_ref":"main","reason":"CI_FAILURE","updated_at":"2026-12-10T09:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q3', 'q3', 'e3', 'acme/widgets', 'pr', 'enqueued', 7, '2026-12-10 11:55:00', '{"action":"enqueued","number":7,"base_ref":"main","updated_at":"2026-12-10T09:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q4', 'q4', 'e4', 'acme/widgets', 'pr', 'dequeued', 7, '2026-12-10 12:21:01.500', '{"action":"dequeued","number":7,"base_ref":"main","reason":"","updated_at":"2026-12-10T09:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q5', 'q5', 'e5', 'acme/widgets', 'pr', 'closed', 7, '2026-12-10 12:21:03', '{"action":"closed","number":7,"base_ref":"main","merged":"true","merged_at":"2026-12-10T12:21:02Z","updated_at":"2026-12-10T12:21:02Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q6', 'q6', 'e6', 'acme/widgets', 'pr', 'enqueued', 9, '2026-12-10 14:30:00', '{"action":"enqueued","number":9,"base_ref":"main","updated_at":"2026-12-10T14:06:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q7', 'q7', 'e7', 'acme/widgets', 'pr', 'dequeued', 9, '2026-12-10 14:40:00', '{"action":"dequeued","number":9,"base_ref":"main","reason":"MERGE","updated_at":"2026-12-10T14:06:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q8', 'q8', 'e8', 'acme/widgets', 'pr', 'closed', 9, '2026-12-10 14:40:02', '{"action":"closed","number":9,"base_ref":"main","merged":"true","merged_at":"2026-12-10T14:40:01Z","updated_at":"2026-12-10T14:40:01Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q9', 'q9', 'e9', 'acme/widgets', 'pr', 'enqueued', 8, '2026-12-10 13:20:00', '{"action":"enqueued","number":8,"base_ref":"main","updated_at":"2026-12-10T13:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q10', 'q10', 'e10', 'acme/widgets', 'pr', 'dequeued', 8, '2026-12-10 13:30:00', '{"action":"dequeued","number":8,"base_ref":"main","reason":"MANUAL","updated_at":"2026-12-10T13:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q11', 'q11', 'e11', 'acme/widgets', 'pr', 'closed', 11, '2026-12-10 18:00:01', '{"action":"closed","number":11,"base_ref":"release","merged":"true","merged_at":"2026-12-10T18:00:00Z","updated_at":"2026-12-10T18:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q12', 'q12', 'e12', 'acme/widgets', 'pr', 'closed', 14, '2026-12-10 19:00:01', '{"action":"closed","number":14,"base_ref":"main","merged":"false","updated_at":"2026-12-10T19:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q13', 'q13', 'e13', 'acme/gadgets', 'pr', 'closed', 7, '2026-12-10 12:00:01', '{"action":"closed","number":7,"base_ref":"main","merged":"true","merged_at":"2026-12-10T12:00:00Z","updated_at":"2026-12-10T12:00:00Z"}', 'notifications.github.acme.gadgets.pull_request', now64(3));;
INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, status, conclusion, name, path, event, head_branch, head_sha, pull_requests, created_at, run_started_at, updated_at, delivery_id, received_at, written_at) VALUES
('acme/edits', 2100, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'edit', '5555555555555555555555555555555555555555', [21], '2026-12-10 09:00:01', '2026-12-10 09:00:02', '2026-12-10 09:10:05', 'r2100', '2026-12-10 09:10:05', now64(3)),
('acme/edits', 2101, 1, 'completed', 3, 'completed', 'success', 'PR title', '.github/workflows/pr-title.yml', 'pull_request_target', 'edit', '5555555555555555555555555555555555555555', [21], '2026-12-10 09:20:00', '2026-12-10 09:20:01', '2026-12-10 09:20:40', 'r2101', '2026-12-10 09:20:40', now64(3));
INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, status, conclusion, name, workflow_name, head_branch, head_sha, labels, runner_name, created_at, started_at, completed_at, delivery_id, received_at, written_at, runner_group_name, default_branch, steps, steps_read) VALUES
('acme/edits', 2100, 1, 21001, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'edit', '5555555555555555555555555555555555555555', ['ubuntu-24.04'], 'GitHub Actions 21', '2026-12-10 09:00:05', '2026-12-10 09:00:10', '2026-12-10 09:10:00', 'j21001', '2026-12-10 09:10:00', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/edits', 2101, 1, 21011, 'completed', 4, 'completed', 'success', 'pr-title', 'PR title', 'edit', '5555555555555555555555555555555555555555', ['ubuntu-24.04'], 'GitHub Actions 22', '2026-12-10 09:20:02', '2026-12-10 09:20:05', '2026-12-10 09:20:35', 'j21011', '2026-12-10 09:20:35', now64(3), 'GitHub Actions', 'main', [], 1);
INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, written_at) VALUES
('github.e1', 'e1', 'ee1', 'acme/edits', 'pr', 'synchronize', 21, '2026-12-10 09:00:00.200', '{"action":"synchronize","number":21,"head_sha":"5555555555555555555555555555555555555555"}', 'notifications.github.acme.edits.pull_request', now64(3)),
('github.e2', 'e2', 'ee2', 'acme/edits', 'pr', 'edited', 21, '2026-12-10 09:20:00.100', '{"action":"edited","number":21,"head_sha":"5555555555555555555555555555555555555555"}', 'notifications.github.acme.edits.pull_request', now64(3)),
('github.e3', 'e3', 'ee3', 'acme/edits', 'pr', 'edited', 21, '2026-12-10 09:00:00.300', '{"action":"edited","number":21,"head_sha":"5555555555555555555555555555555555555555"}', 'notifications.github.acme.edits.pull_request', now64(3)),
('github.l1', 'l1', 'el1', 'acme/later', 'pr', 'synchronize', 31, '2026-12-10 09:00:00.200', '{"action":"synchronize","number":31,"head_sha":"6666666666666666666666666666666666666666"}', 'notifications.github.acme.later.pull_request', now64(3)),
('github.l2', 'l2', 'el2', 'acme/later', 'pr', 'labeled', 31, '2026-12-12 09:00:00.500', '{"action":"labeled","number":31,"head_sha":"6666666666666666666666666666666666666666"}', 'notifications.github.acme.later.pull_request', now64(3));
INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, status, conclusion, name, path, event, head_branch, head_sha, pull_requests, created_at, run_started_at, updated_at, delivery_id, received_at, written_at) VALUES
('acme/later', 2200, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'later', '6666666666666666666666666666666666666666', [31], '2026-12-10 09:00:01', '2026-12-10 09:00:02', '2026-12-10 09:10:05', 'r2200', '2026-12-10 09:10:05', now64(3)),
('acme/later', 2201, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'later', '6666666666666666666666666666666666666666', [31], '2026-12-12 09:00:01', '2026-12-12 09:00:02', '2026-12-12 09:10:05', 'r2201', '2026-12-12 09:10:05', now64(3)),
('acme/later', 2202, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'workflow_dispatch', 'main', '7777777777777777777777777777777777777777', [], '2026-12-12 10:00:00', '2026-12-12 10:00:01', '2026-12-12 10:05:05', 'r2202', '2026-12-12 10:05:05', now64(3)),
('acme/later', 2203, 1, 'completed', 3, 'completed', 'success', 'Lint', '.github/workflows/lint.yml', 'push', 'main', '7777777777777777777777777777777777777777', [], '2026-12-12 10:00:00', '2026-12-12 10:00:01', '2026-12-12 10:02:00', 'r2203', '2026-12-12 10:02:00', now64(3)),
('acme/later', 2210, 1, 'completed', 3, 'completed', 'success', 'Check', '.github/workflows/check.yml', 'pull_request', 'check', '8888888888888888888888888888888888888888', [32], '2026-12-10 10:00:00', '2026-12-10 10:00:01', '2026-12-10 10:01:00', 'r2210', '2026-12-10 10:01:00', now64(3)),
('acme/later', 2211, 1, 'completed', 3, 'completed', 'success', 'Check', '.github/workflows/check.yml', 'workflow_dispatch', 'main', '7777777777777777777777777777777777777777', [], '2026-12-12 13:00:00', '2026-12-12 13:00:01', '2026-12-12 13:01:00', 'r2211', '2026-12-12 13:01:00', now64(3));
INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, status, conclusion, name, workflow_name, head_branch, head_sha, labels, runner_name, created_at, started_at, completed_at, delivery_id, received_at, written_at, runner_group_name, default_branch, steps, steps_read) VALUES
('acme/later', 2200, 1, 22001, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'later', '6666666666666666666666666666666666666666', ['linux-ci-lane'], 'linux-ci-lane-runner-a', '2026-12-10 09:00:05', '2026-12-10 09:00:10', '2026-12-10 09:10:00', 'j22001', '2026-12-10 09:10:00', now64(3), 'Default', 'main', [], 1),
('acme/later', 2201, 1, 22011, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'later', '6666666666666666666666666666666666666666', ['ubuntu-24.04'], 'GitHub Actions 31', '2026-12-12 09:00:05', '2026-12-12 09:00:10', '2026-12-12 09:10:00', 'j22011', '2026-12-12 09:10:00', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/later', 2202, 1, 22021, 'completed', 4, 'completed', 'success', 'ci-ok', 'CI', 'main', '7777777777777777777777777777777777777777', ['ubuntu-24.04'], 'GitHub Actions 32', '2026-12-12 10:00:05', '2026-12-12 10:00:10', '2026-12-12 10:05:00', 'j22021', '2026-12-12 10:05:00', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/later', 2203, 1, 22031, 'in_progress', 3, 'in_progress', '', 'lint', 'Lint', 'main', '7777777777777777777777777777777777777777', ['ubuntu-24.04'], 'GitHub Actions 33', '2026-12-12 10:00:05', '2026-12-12 10:00:10', NULL, 'j22031', '2026-12-12 10:00:10', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/later', 2299, 1, 22991, 'completed', 4, 'completed', 'success', 'lost', 'Lost', 'main', '7777777777777777777777777777777777777777', ['ubuntu-24.04'], 'GitHub Actions 34', '2026-12-12 11:00:05', '2026-12-12 11:00:10', '2026-12-12 11:01:00', 'j22991', '2026-12-12 11:01:00', now64(3), 'GitHub Actions', 'main', [], 1);
INSERT INTO events.ci_markers (repository, delivery_id, event, object_id, action, head_sha, body_bytes, reason, received_at, written_at) VALUES
('acme/later', 'm1', 'workflow_job', 22992, 'completed', '7777777777777777777777777777777777777777', 2000000, 'too large to publish whole', '2026-12-12 12:00:01', now64(3));;
INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, status, conclusion, name, path, event, head_branch, head_sha, pull_requests, created_at, run_started_at, updated_at, delivery_id, received_at, written_at) VALUES
('acme/forks', 4100, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'one', 'abababababababababababababababababababab', [41], '2026-12-10 10:00:00', '2026-12-10 10:00:01', '2026-12-10 10:05:10', 'r4100', '2026-12-10 10:05:10', now64(3)),
('acme/forks', 4101, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'one', 'acacacacacacacacacacacacacacacacacacacac', [41], '2026-12-10 11:00:00', '2026-12-10 11:00:01', '2026-12-10 11:10:10', 'r4101', '2026-12-10 11:10:10', now64(3)),
('acme/forks', 4102, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'pull_request', 'fork', 'adadadadadadadadadadadadadadadadadadadad', [], '2026-12-10 12:00:00', '2026-12-10 12:00:01', '2026-12-10 12:40:10', 'r4102', '2026-12-10 12:40:10', now64(3)),
('acme/forks', 4103, 1, 'completed', 3, 'completed', 'success', 'CI', '.github/workflows/ci.yml', 'merge_group', 'gh-readonly-queue/main/pr-41-afafafafafafafafafafafafafafafafafafafaf', 'aeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeae', [], '2026-12-10 13:00:00', '2026-12-10 13:00:01', '2026-12-10 13:05:10', 'r4103', '2026-12-10 13:05:10', now64(3));
INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, status, conclusion, name, workflow_name, head_branch, head_sha, labels, runner_name, created_at, started_at, completed_at, delivery_id, received_at, written_at, runner_group_name, default_branch, steps, steps_read) VALUES
('acme/forks', 4100, 1, 41001, 'completed', 4, 'completed', 'success', 'build', 'CI', 'one', 'abababababababababababababababababababab', ['ubuntu-24.04'], 'GitHub Actions 41', '2026-12-10 10:00:05', '2026-12-10 10:00:05', '2026-12-10 10:05:05', 'j41001', '2026-12-10 10:05:05', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/forks', 4101, 1, 41011, 'completed', 4, 'completed', 'success', 'build', 'CI', 'one', 'acacacacacacacacacacacacacacacacacacacac', ['ubuntu-24.04'], 'GitHub Actions 42', '2026-12-10 11:00:05', '2026-12-10 11:00:05', '2026-12-10 11:10:05', 'j41011', '2026-12-10 11:10:05', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/forks', 4102, 1, 41021, 'completed', 4, 'completed', 'success', 'build', 'CI', 'fork', 'adadadadadadadadadadadadadadadadadadadad', ['ubuntu-24.04'], 'GitHub Actions 43', '2026-12-10 12:00:05', '2026-12-10 12:00:05', '2026-12-10 12:40:05', 'j41021', '2026-12-10 12:40:05', now64(3), 'GitHub Actions', 'main', [], 1),
('acme/forks', 4103, 1, 41031, 'completed', 4, 'completed', 'success', 'build', 'CI', 'gh-readonly-queue/main/pr-41-afafafafafafafafafafafafafafafafafafafaf', 'aeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeae', ['ubuntu-24.04'], 'GitHub Actions 44', '2026-12-10 13:00:05', '2026-12-10 13:00:05', '2026-12-10 13:05:05', 'j41031', '2026-12-10 13:05:05', now64(3), 'GitHub Actions', 'main', [], 1);`

// repositoryCIDay is the window of the fixture's day, the arguments of a read of a view.
const repositoryCIDay = "repository = 'Acme/Widgets', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00'"

// repositoryCIRequired names the fixture's required checks.
const repositoryCIRequired = repositoryCIDay + ", required = ['ci-ok', 'pr-title']"

// loadRepositoryCIFixture inserts the fixture's rows as the admin login.
func loadRepositoryCIFixture(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	for _, statement := range strings.Split(repositoryCIFixture, ";\n") {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("load the repository CI fixture: %v", err)
		}
	}
}

// repositoryCIQuery answers sql as the admin login. The repository CI views are read by
// legion_reader, whose role sets no read limit; under legion_dispatch_reader's 5 s a read of the
// nested views on a loaded machine can time out before it reads a row, which would test the
// machine, not the figure. TestTheReaderRolesReadTheStoreUnderTheirLimits reads each view as both
// reader roles.
func repositoryCIQuery(t *testing.T, store *telemetrytest.Store, sql string) string {
	t.Helper()
	return store.Query(t, telemetrytest.Admin, sql)
}

// replaceRepositoryCIView makes view again from its statement in the migration with old replaced
// by new, and makes it as the migration wrote it when the test ends.
func replaceRepositoryCIView(t *testing.T, store *telemetrytest.Store, view, old, new string) {
	t.Helper()
	text, err := telemetry.SchemaFiles.ReadFile(fmt.Sprintf("schema/%d_repository_ci.up.sql", repositoryCIVersion))
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	var original string
	for _, statement := range statements {
		if strings.Contains(statement, "CREATE OR REPLACE VIEW events."+view+"\n") {
			original = statement
		}
	}
	if !strings.Contains(original, old) {
		t.Fatalf("control: events.%s's statement does not hold %q", view, old)
	}
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), strings.Replace(original, old, new, 1)); err != nil {
		t.Fatalf("control: make events.%s with %q in place of %q: %v", view, new, old, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := schema.Exec(ctx, original); err != nil {
			t.Errorf("make events.%s again as the migration writes it: %v", view, err)
		}
	})
}

// ciJobDelivery is GitHub's workflow_job body of job id of run 61 of Acme/Steps at action, with
// steps, runner group and default branch where the action carries them.
func ciJobDelivery(t *testing.T, id int, action string) telemetrytest.Publish {
	t.Helper()
	job := map[string]any{"id": id, "run_id": 61, "run_attempt": 1, "name": fmt.Sprintf("build-%d", id), "workflow_name": "CI",
		"head_branch": "work", "head_sha": "abcdefabcdefabcdefabcdefabcdefabcdefabcd", "labels": []string{"ubuntu-24.04"},
		"created_at": "2026-12-10T10:00:00Z", "status": "queued", "conclusion": nil, "runner_name": nil, "runner_group_name": nil, "steps": []any{}}
	if action == "completed" {
		job["status"], job["conclusion"] = "completed", "success"
		job["runner_name"], job["runner_group_name"] = "GitHub Actions 7", "GitHub Actions"
		job["started_at"], job["completed_at"] = "2026-12-10T10:00:30Z", "2026-12-10T10:10:30Z"
		job["steps"] = []map[string]any{
			{"name": "Set up job", "status": "completed", "conclusion": "success", "number": 1, "started_at": "2026-12-10T10:00:30Z", "completed_at": "2026-12-10T10:00:35Z"},
			{"name": "Build", "status": "completed", "conclusion": "success", "number": 2, "started_at": "2026-12-10T10:00:35Z", "completed_at": "2026-12-10T10:10:20Z"},
			{"name": "Deploy", "status": "completed", "conclusion": "skipped", "number": 3, "started_at": nil, "completed_at": nil},
		}
	}
	body, err := json.Marshal(map[string]any{"action": action, "workflow_job": job,
		"repository": map[string]any{"full_name": "Acme/Steps", "default_branch": "main"}})
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_job"`),
		Delivery: fmt.Sprintf("00000000-0000-4000-8000-%012d", id*10+len(action)), Body: body}
}

// insertBusIn inserts each message of the publishes into events.bus_in, as the reader does.
func insertBusIn(t *testing.T, store *telemetrytest.Store, publishes ...telemetrytest.Publish) {
	t.Helper()
	var rows strings.Builder
	for _, publish := range publishes {
		messages, err := publish.Messages()
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range messages {
			row, err := json.Marshal(map[string]string{"stream": "ENVOY_CI_EVENTS", "subject": message.Subject, "body": string(message.Data)})
			if err != nil {
				t.Fatal(err)
			}
			rows.Write(row)
			rows.WriteByte('\n')
		}
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+rows.String()); err != nil {
		t.Fatalf("insert into events.bus_in: %v", err)
	}
}

// A job's steps, runner group and repository default branch reach events.ci_jobs from its
// workflow_job delivery through events.bus_in, from the job's newest action: job 72, delivered
// completed and then queued again, holds its three steps, the skipped one with no times, and
// events.ci_job_steps gives each step's time. Job 71, delivered before the migration, is a row of
// steps_read 0 with no step, and events.repository_ci_jobs reads its runner kind not collected.
// Job 71 is the control: the same deliveries through the view before the migration type nothing of
// them, so the check of job 72 can fail.
func TestTheCIJobsTableTypesEachJobsStepsRunnerGroupAndDefaultBranch(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	if _, err := telemetry.MigrateBefore(t.Context(), schema, repositoryCIVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", repositoryCIVersion, err)
	}
	insertBusIn(t, store, ciJobDelivery(t, 71, "queued"), ciJobDelivery(t, 71, "completed"))
	if _, err := telemetry.Migrate(t.Context(), schema, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }); err != nil {
		t.Fatalf("apply the repository CI migration: %v", err)
	}
	insertBusIn(t, store, ciJobDelivery(t, 72, "completed"), ciJobDelivery(t, 72, "queued"))
	insertBusIn(t, store, telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_run"`), Delivery: "00000000-0000-4000-8000-000000000611",
		Body: json.RawMessage(`{"action":"completed","repository":{"full_name":"Acme/Steps","default_branch":"main"},"workflow_run":{"id":61,"run_attempt":1,"name":"CI","path":".github/workflows/ci.yml","event":"push","status":"completed","conclusion":"success","head_branch":"work","head_sha":"abcdefabcdefabcdefabcdefabcdefabcdefabcd","pull_requests":[],"created_at":"2026-12-10T09:59:58Z","run_started_at":"2026-12-10T09:59:59Z","updated_at":"2026-12-10T10:10:40Z"}}`)})

	const jobs = "SELECT job_id, action, steps_read, runner_group_name, default_branch, length(steps), steps[2].number, steps[2].name, steps[2].conclusion, " +
		"ifNull(toString(steps[2].started_at), 'null'), ifNull(toString(steps[2].completed_at), 'null') FROM events.ci_jobs FINAL WHERE repository = 'acme/steps' ORDER BY job_id"
	want := "71\tcompleted\t0\t\t\t0\t0\t\t\tnull\tnull\n" +
		"72\tcompleted\t1\tGitHub Actions\tmain\t3\t2\tBuild\tsuccess\t2026-12-10 10:00:35.000\t2026-12-10 10:10:20.000"
	if got := store.Query(t, telemetrytest.Admin, jobs); got != want {
		t.Errorf("events.ci_jobs:\n%s\nwant:\n%s", got, want)
	} else {
		t.Log("control: job 71, delivered through the view before the migration, holds no step, runner group or default branch; job 72 holds them")
	}
	const steps = "SELECT job_id, number, step, conclusion, ifNull(toString(seconds), 'null') FROM events.ci_job_steps WHERE repository = 'acme/steps' ORDER BY job_id, number"
	if got, want := store.Query(t, telemetrytest.Admin, steps), "72\t1\tSet up job\tsuccess\t5\n72\t2\tBuild\tsuccess\t585\n72\t3\tDeploy\tskipped\tnull"; got != want {
		t.Errorf("events.ci_job_steps:\n%s\nwant:\n%s", got, want)
	}
	const kinds = "SELECT job_id, runner_kind, ran, job_seconds, runner_minutes FROM events.repository_ci_jobs(repository = 'Acme/Steps', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00') ORDER BY job_id"
	if got, want := store.Query(t, telemetrytest.Admin, kinds), "71\tnot collected\t1\t600\t10\n72\tGitHub-hosted standard\t1\t600\t10"; got != want {
		t.Errorf("events.repository_ci_jobs:\n%s\nwant:\n%s", got, want)
	}
}

// The wait of each pull-request head and merge group of the fixture's day, from its first required
// run's creation to its required runs' last job's end, first attempts only: 1,560 s for head aaaa,
// whose Slow run and second attempt of CI end later and count for nothing; 1,260 s for merge group
// bbbb; 300 s for eeee; 3,000 s for ffff, whose CI run starts 600 s after its PR title run; and dddd
// open. The median and 90th percentile by nearest rank of the three ended pull-request waits are
// 1,560 and 3,000 s. Each wait's critical path is in parts that add up to it: aaaa's runs build, test
// and ci-ok of CI, lint off the path, each job's runner wait, steps and the rest of its time, with
// the 5 s between jobs; eeee's job, whose steps were not collected, is one part; ffff's path starts
// with the 600 s its CI run was made later. The ranks over the heads at or above the 90th percentile
// put ffff's ci-ok first. In acme/edits, head 5555 waits 599 s, to its push run's end, and its
// later run, which an edit started, is its one edit run of 40 s. Controls: with no required check
// the summary reads "no required check";
// with Slow's job as the required check aaaa waits 3,600 s; and with a path rule that takes every
// earlier job of the run, lint joins aaaa's path, so its parts are not the ones above; and with no
// run typed edit-triggered, 5555's wait ends at its edit run's end, 1,234 s.
func TestRepositoryCIWaitsSplitIntoTheirCriticalPaths(t *testing.T) {
	store := migratedStore(t)
	store.StopReader(t)
	loadRepositoryCIFixture(t, store)
	query := func(sql string) string { return repositoryCIQuery(t, store, sql) }

	waits := "SELECT kind, substring(head_sha, 1, 4), pull_request, ifNull(toString(wait_seconds), 'open'), is_open, runs FROM events.repository_ci_waits(" + repositoryCIRequired + ") ORDER BY first_run_at"
	if got, want := query(waits), "pull_request\taaaa\t7\t1560\t0\t2\nmerge_group\tbbbb\t7\t1260\t0\t1\npull_request\tdddd\t8\topen\t1\t1\npull_request\teeee\t9\t300\t0\t1\npull_request\tffff\t10\t3000\t0\t2"; got != want {
		t.Errorf("events.repository_ci_waits:\n%s\nwant:\n%s", got, want)
	}
	summary := "SELECT kind, state, waits, open, median_seconds, p90_seconds, max_seconds, reaches_bar FROM events.repository_ci_wait_summary(" + repositoryCIRequired + ") ORDER BY kind"
	if got, want := query(summary), "merge_group\tmeasured\t1\t0\t1260\t1260\t1260\t0\npull_request\tmeasured\t3\t1\t1560\t3000\t3000\t1"; got != want {
		t.Errorf("events.repository_ci_wait_summary:\n%s\nwant:\n%s", got, want)
	}
	parts := "SELECT part, path, job, step, seconds FROM events.repository_ci_wait_parts(" + repositoryCIRequired + ") WHERE head_sha LIKE '%s%%' ORDER BY part_index"
	aaaa := "run queue\t.github/workflows/ci.yml\t\t\t10\nrunner wait\t.github/workflows/ci.yml\tbuild\t\t60\nstep\t.github/workflows/ci.yml\tbuild\tSet up job\t10\nstep\t.github/workflows/ci.yml\tbuild\tcompile\t540\nstep\t.github/workflows/ci.yml\tbuild\tComplete job\t10\n" +
		"outside steps\t.github/workflows/ci.yml\tbuild\t\t40\nbetween jobs\t.github/workflows/ci.yml\ttest\t\t5\nrunner wait\t.github/workflows/ci.yml\ttest\t\t120\nstep\t.github/workflows/ci.yml\ttest\trun tests\t720\noutside steps\t.github/workflows/ci.yml\ttest\t\t0\n" +
		"between jobs\t.github/workflows/ci.yml\tci-ok\t\t5\nrunner wait\t.github/workflows/ci.yml\tci-ok\t\t10\nstep\t.github/workflows/ci.yml\tci-ok\tcheck\t30\noutside steps\t.github/workflows/ci.yml\tci-ok\t\t0"
	for _, head := range []struct{ prefix, want string }{
		{"aaaa", aaaa},
		{"eeee", "run queue\t.github/workflows/ci.yml\t\t\t1\nrunner wait\t.github/workflows/ci.yml\tci-ok\t\t1\njob\t.github/workflows/ci.yml\tci-ok\t\t298"},
		{"ffff", "later run\t\t\t\t600\nrun queue\t.github/workflows/ci.yml\t\t\t10\nrunner wait\t.github/workflows/ci.yml\tci-ok\t\t10\noutside steps\t.github/workflows/ci.yml\tci-ok\t\t2380"},
	} {
		if got := query(fmt.Sprintf(parts, head.prefix)); got != head.want {
			t.Errorf("events.repository_ci_wait_parts of %s:\n%s\nwant:\n%s", head.prefix, got, head.want)
		}
	}
	sums := "SELECT countIf(abs(total - wait) > 0.001), count() FROM (SELECT head_sha, sum(seconds) AS total, any(wait_seconds) AS wait FROM events.repository_ci_wait_parts(" + repositoryCIRequired + ") GROUP BY kind, head_sha)"
	if got := query(sums); got != "0\t4" {
		t.Errorf("heads whose parts do not add up to the wait, of all ended heads: %s, want 0 of 4", got)
	}
	ranks := "SELECT kind, rank, part, job, round(mean_minutes, 3), heads, heads_with_part FROM events.repository_ci_wait_part_ranks(" + repositoryCIRequired + ") WHERE rank <= 2 ORDER BY kind, rank"
	if got, want := query(ranks), "merge_group\t1\toutside steps\tbuild\t20\t1\t1\nmerge_group\t2\trunner wait\tbuild\t0.5\t1\t1\npull_request\t1\toutside steps\tci-ok\t39.667\t1\t1\npull_request\t2\tlater run\t\t10\t1\t1"; got != want {
		t.Errorf("events.repository_ci_wait_part_ranks:\n%s\nwant:\n%s", got, want)
	}

	const edits = "SELECT head_sha, wait_seconds, runs, edit_runs, edit_run_seconds FROM events.repository_ci_waits(repository = 'acme/edits', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00', required = ['ci-ok', 'pr-title'])"
	const pushOnly = "5555555555555555555555555555555555555555\t599\t1\t1\t40"
	if got := query(edits); got != pushOnly {
		t.Errorf("the head with an edit-triggered run: %q, want its wait to end at its push run's end: %q", got, pushOnly)
	}
	const typed = "SELECT run_id, edit_triggered FROM events.repository_ci_runs(repository = 'acme/edits', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00') ORDER BY run_id"
	if got, want := query(typed), "2100\t0\n2101\t1"; got != want {
		t.Errorf("acme/edits' runs typed:\n%s\nwant:\n%s", got, want)
	}

	none := "SELECT kind, state, ifNull(toString(waits), 'null'), ifNull(toString(p90_seconds), 'null') FROM events.repository_ci_wait_summary(" + repositoryCIDay + ", required = []) ORDER BY kind"
	if got, want := query(none), "merge_group\tno required check\tnull\tnull\npull_request\tno required check\tnull\tnull"; got != want {
		t.Errorf("control: with no required check the summary reads:\n%s\nwant:\n%s", got, want)
	}
	slow := "SELECT wait_seconds FROM events.repository_ci_waits(" + repositoryCIDay + ", required = ['slow']) WHERE head_sha LIKE 'aaaa%'"
	if got := query(slow); got != "3600" {
		t.Errorf("control: with Slow's job required, aaaa waits %s s, want 3600", got)
	} else {
		t.Log("control: with Slow's job required, aaaa waits 3600 s, not 1560 s")
	}
	replaceRepositoryCIView(t, store, "repository_ci_wait_parts", "if(x.7 <= acc.1,", "if(true,")
	if got := query(fmt.Sprintf(parts, "aaaa")); got == aaaa || !strings.Contains(got, "\tlint\t") {
		t.Errorf("control: with every earlier job of the run on the path, aaaa's parts are:\n%s\nwant lint among them", got)
	} else {
		t.Log("control: with every earlier job of the run on the path, lint joins aaaa's parts")
	}
	replaceRepositoryCIView(t, store, "repository_ci_runs", "toUInt8(trigger = 'edited') AS edit_triggered", "toUInt8(0) AS edit_triggered")
	if got, want := query(edits), "5555555555555555555555555555555555555555\t1234\t2\t0\t0"; got != want {
		t.Errorf("control: with no run typed edit-triggered, the head with an edit run reads %q, want %q", got, want)
	} else {
		t.Logf("control: with no run typed edit-triggered, head 5555 waits 1234 s, to its edit run's end, not 599 s")
	}
}

func TestRepositoryCIReads(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	holdTimelineRefreshes(t, store)
	runStoreCases(t, store,
		storeCase{"TestRepositoryCIHeadsKeepTheirPushRunsAndStartWhateverTheWindow", repositoryCIHeads},
		storeCase{"TestRepositoryCIPricesListCountsCeilingsAndCompleteness", repositoryCIPrices},
		storeCase{"TestTheRequestOfARunOutlivesItsCompletedDelivery", repositoryCIRunRequest},
	)
}

// A head's runs and their triggers whatever the window. In acme/edits, an edit received 100 ms
// after the push of head 5555 leaves the push's CI run push-triggered, so the head keeps its 599 s
// wait. In acme/later, head 6666's first run is on 2026-12-10 and a label starts another on
// 2026-12-12: the head starts on 2026-12-10 in a query of that day and of the week, with both runs
// and a wait of 173,399 s, and a query of 2026-12-12 holds no head. Controls: with the delivery
// received last deciding a run's trigger, the push's CI run reads edit-triggered and head 5555
// drops out; and with a head's history read from its latest run in place of its first, the query of
// 2026-12-12 takes head 6666 with its start that day.
func repositoryCIHeads(t *testing.T, store *telemetrytest.Store) {
	loadRepositoryCIFixture(t, store)
	query := func(sql string) string { return repositoryCIQuery(t, store, sql) }
	const edits = "SELECT head_sha, wait_seconds, runs, edit_runs, edit_run_seconds FROM events.repository_ci_waits(repository = 'acme/edits', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00', required = ['ci-ok', 'pr-title'])"
	const pushOnly = "5555555555555555555555555555555555555555\t599\t1\t1\t40"
	if got := query(edits); got != pushOnly {
		t.Errorf("head 5555, edited 100 ms after its push: %q, want %q", got, pushOnly)
	}
	const triggers = "SELECT run_id, trigger, edit_triggered FROM events.repository_ci_runs(repository = 'acme/edits', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00') ORDER BY run_id"
	if got, want := query(triggers), "2100\tsynchronize\t0\n2101\tedited\t1"; got != want {
		t.Errorf("acme/edits' triggers:\n%s\nwant:\n%s", got, want)
	}
	later := "SELECT first_run_at, wait_seconds, runs FROM events.repository_ci_waits(repository = 'acme/later', since = '%s', until = '%s', required = ['ci-ok'])"
	for _, window := range []struct{ since, until, want string }{
		{"2026-12-10 00:00:00", "2026-12-11 00:00:00", "2026-12-10 09:00:01.000\t173399\t2"},
		{"2026-12-06 00:00:00", "2026-12-13 00:00:00", "2026-12-10 09:00:01.000\t173399\t2"},
		{"2026-12-12 00:00:00", "2026-12-13 00:00:00", ""},
	} {
		if got := query(fmt.Sprintf(later, window.since, window.until)); got != window.want {
			t.Errorf("head 6666 read over [%s, %s): %q, want %q", window.since, window.until, got, window.want)
		}
	}
	replaceRepositoryCIView(t, store, "repository_ci_runs",
		"arrayExists(x -> x.1 IN ('opened', 'synchronize', 'reopened') AND x.3 = r.head_sha AND x.2 >= last.2 - INTERVAL 5 SECOND, near),", "false,")
	if got := query(edits); got != "" {
		t.Errorf("control: with the delivery received last deciding the trigger, head 5555 reads %q, want no head", got)
	} else {
		t.Log("control: with the delivery received last deciding the trigger, head 5555's push run reads edit-triggered and the head drops out")
	}
	replaceRepositoryCIView(t, store, "repository_ci_heads", "SELECT min(created_at) FROM events.ci_runs", "SELECT max(created_at) FROM events.ci_runs")
	if got, want := query(fmt.Sprintf(later, "2026-12-12 00:00:00", "2026-12-13 00:00:00")), "2026-12-12 09:00:01.000\t599\t1"; got != want {
		t.Errorf("control: with a head's history read from its latest run, the query of 2026-12-12 reads %q, want %q", got, want)
	} else {
		t.Log("control: with a head's history read from its latest run, the query of 2026-12-12 takes head 6666 with a start that day and a wait of 599 s")
	}
}

// INFRA-4858's cost, R5 counts and R7 ceilings, and completeness, from the store's records. The
// runner-minutes of acme/widgets' day priced by class: 85 standard 2-core minutes at $0.006, 60
// minutes of the 16-core runner at $0.042, 377 self-hosted minutes on a 4-cpu pool at the 4-core
// runner's $0.012, and acme/later's 10 minutes on a pool whose label names no cores unpriced. R5:
// the day's 2 double runs over 10 minutes and the 3 jobs of its push to main; acme/later's run by
// hand of CI and its run a label started on 2026-12-12. R7: the longest ended run of each job, Slow's
// 3,598 s allowing 60 minutes, and the merge queue's longest wait, 1,260 s, allowing 45. Completeness:
// acme/later's 10:00 hour holds two completed runs, one of whose jobs never completed, so half of
// them hold every job ended, and its 11:00 hour holds only a job of a run it does not hold and its
// 12:00 hour only a marker. Check ran by hand on 2026-12-12 and on a pull request on 2026-12-10
// alone, so it is a pull-request workflow in a read of 2026-12-12 to 2026-12-19. In acme/forks the
// merge group's build job is a double run over 10 minutes: its 90th percentile on pull requests,
// over 300, 600 and a fork's 2,400 s, is 2,400 s. Controls: with
// cancelled jobs among the ended runs, the cancelled apply job's 21,600 s sets a ceiling of 360
// minutes; with a pull-request workflow read from the window's runs alone, Check's run by hand is
// not counted; and with the hours of the run attempts alone, the orphan job's and the marker's
// hours are gone; and with jobs that name no pull request left out of a job's pull-request
// percentile, acme/forks' merge-group build is not over 10 minutes.
func repositoryCIPrices(t *testing.T, store *telemetrytest.Store) {
	loadRepositoryCIFixture(t, store)
	query := func(sql string) string { return repositoryCIQuery(t, store, sql) }
	const later12 = "repository = 'acme/later', since = '2026-12-12 00:00:00', until = '2026-12-13 00:00:00'"
	const completeness = "SELECT hour, runs, completed_runs, jobless_runs, runs_all_jobs_ended, ifNull(toString(share_all_jobs_ended), 'null'), orphan_jobs, markers FROM events.repository_ci_completeness(" + later12 + ") ORDER BY hour"
	const wantCompleteness = "2026-12-12 09:00:00\t1\t1\t0\t1\t1\t0\t0\n2026-12-12 10:00:00\t2\t2\t0\t1\t0.5\t0\t0\n" +
		"2026-12-12 11:00:00\t0\t0\t0\t0\tnull\t1\t0\n2026-12-12 12:00:00\t0\t0\t0\t0\tnull\t0\t1\n2026-12-12 13:00:00\t1\t1\t1\t0\tnull\t0\t0"
	const handRuns = "SELECT items FROM events.repository_ci_r5_counts(repository = 'acme/later', since = '2026-12-12 00:00:00', until = '2026-12-19 00:00:00') WHERE figure = 'run by hand of a pull-request workflow'"
	for _, check := range []struct{ name, sql, want string }{
		{"prices", "SELECT runner_kind, price_class, jobs, runner_minutes, dollars_per_minute, dollars FROM events.repository_ci_runner_minutes(" + repositoryCIDay + ") ORDER BY runner_kind, price_class",
			"GitHub-hosted larger\tlinux-16core\t1\t60\t0.042\t2.52\nGitHub-hosted standard\tlinux-2core\t10\t85\t0.006\t0.51\nnot collected\tlinux-2core\t1\t5\t0.006\t0.03\nself-hosted\tlinux-4core\t3\t377\t0.012\t4.524"},
		{"unpriced", "SELECT runner_kind, price_class, runner_minutes, ifNull(toString(dollars), 'null') FROM events.repository_ci_runner_minutes(repository = 'acme/later', since = '2026-12-06 00:00:00', until = '2026-12-13 00:00:00') ORDER BY price_class",
			"GitHub-hosted standard\tlinux-2core\t15\t0.09\nself-hosted\tunpriced:linux-ci-lane\t10\tnull"},
		{"R5", "SELECT figure, items, runner_minutes FROM events.repository_ci_r5_counts(" + repositoryCIDay + ") ORDER BY figure",
			"double run over 10 minutes\t2\t6\njob on a push to the default branch\t3\t361\nrun a label started\t0\t0\nrun by hand of a pull-request workflow\t0\t0"},
		{"R5 of acme/later", "SELECT figure, items, runner_minutes FROM events.repository_ci_r5_counts(" + later12 + ") ORDER BY figure",
			"double run over 10 minutes\t0\t0\njob on a push to the default branch\t1\t0\nrun a label started\t1\t10\nrun by hand of a pull-request workflow\t2\t5"},
		{"R7", "SELECT path, name, longest_seconds, job_id, r7_ceiling_minutes FROM events.repository_ci_ceilings(" + repositoryCIDay + ") WHERE name IN ('build', 'slow', 'apply') ORDER BY path, name",
			".github/workflows/ci.yml\tbuild\t1200\t2001\t45\n.github/workflows/slow.yml\tslow\t3598\t1201\t60"},
		{"R7 of the queue", "SELECT max_seconds, r7_ceiling_minutes FROM events.repository_ci_wait_summary(" + repositoryCIRequired + ") WHERE kind = 'merge_group'", "1260\t45"},
		{"completeness", completeness, wantCompleteness},
	} {
		if got := query(check.sql); got != check.want {
			t.Errorf("%s:\n%s\nwant:\n%s", check.name, got, check.want)
		}
	}
	replaceRepositoryCIView(t, store, "repository_ci_ceilings", "WHERE ran = 1 AND conclusion != 'cancelled'", "WHERE ran = 1")
	apply := "SELECT longest_seconds, r7_ceiling_minutes FROM events.repository_ci_ceilings(" + repositoryCIDay + ") WHERE name = 'apply'"
	if got := query(apply); got != "21600\t360" {
		t.Errorf("control: with cancelled jobs among the ended runs, the apply job reads %q, want 21600 s and 360 minutes", got)
	} else {
		t.Log("control: with cancelled jobs among the ended runs, the cancelled apply job sets a ceiling of 360 minutes")
	}
	const forks = "SELECT job_id, over_ten FROM events.repository_ci_double_runs(repository = 'acme/forks', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00')"
	if got := query(forks); got != "41031\t1" {
		t.Errorf("acme/forks' double run: %q, want job 41031 over 10 minutes, the fork's 2,400 s run in its pull-request percentile", got)
	}
	const forkCount = "SELECT items, runner_minutes FROM events.repository_ci_r5_counts(repository = 'acme/forks', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00') WHERE figure = 'double run over 10 minutes'"
	if got := query(forkCount); got != "1\t5" {
		t.Errorf("acme/forks' R5 double runs over 10 minutes: %q, want 1 of 5 minutes", got)
	}
	if got := query(handRuns); got != "2" {
		t.Errorf("runs by hand of a pull-request workflow in 2026-12-12 to 2026-12-19: %s, want 2, Check's among them", got)
	}
	replaceRepositoryCIView(t, store, "repository_ci_r5_counts",
		"r.path IN (\n        SELECT path FROM events.ci_runs WHERE repository = lower({repository:String}) AND event IN ('pull_request', 'pull_request_target'))",
		"r.path IN (SELECT path FROM runs WHERE kind = 'pull_request')")
	if got := query(handRuns); got != "1" {
		t.Errorf("control: with a pull-request workflow read from the window's runs alone, the runs by hand are %s, want 1", got)
	} else {
		t.Log("control: with a pull-request workflow read from the window's runs alone, Check's run by hand on 2026-12-12 is not counted")
	}
	replaceRepositoryCIView(t, store, "repository_ci_double_runs",
		"WHERE ran = 1 AND kind IN ('pull_request', 'merge_group')", "WHERE ran = 1 AND pull_request > 0 AND kind IN ('pull_request', 'merge_group')")
	if got := query(forks); got != "41031\t0" {
		t.Errorf("control: with jobs that name no pull request out of the percentile, acme/forks' double run reads %q, want 41031 not over 10 minutes", got)
	} else {
		t.Log("control: with jobs that name no pull request out of the percentile, acme/forks' double run is not over 10 minutes")
	}
	replaceRepositoryCIView(t, store, "repository_ci_completeness", "GROUP BY hour", "GROUP BY hour HAVING sum(run) > 0")
	if got := query(completeness); got == wantCompleteness || strings.Contains(got, "11:00:00") || strings.Contains(got, "12:00:00") {
		t.Errorf("control: with the hours of the run attempts alone, completeness reads:\n%s\nwant no 11:00 or 12:00 hour", got)
	} else {
		t.Log("control: with the hours of the run attempts alone, the hour of the orphan job and the hour of the marker are gone")
	}
}

// The merge queue, the work done again, the runner-minutes, the merges and the job times of the
// fixture's day. Pull request 7 waited 2,462 s from its first entry to its merge, with one removal
// (CI_FAILURE): its last removal, 0.5 s before its merge, is the merge. Pull request 9 waited 601 s,
// and 8's removal by hand is the day's other removal. The second attempt of CI is a re-run of 5
// minutes; runs 600 (no job) and 700 ended cancelled; build, test and ci-ok ran on pull request 7 and
// again in its merge group, test and ci-ok with a pull-request 90th percentile over 10 minutes; the
// apply job cancelled at 360 minutes timed out and the notify job did not. Each job's minutes are
// rounded up and added by runner kind. Two of the three pull requests merged that day merged into
// main, the default branch, against the day's 11 run attempts. Control: the queue timed by the
// deliveries' updated_at, which does not move when the queue takes or drops a pull request, gives 7
// a queue time of 12,062 s.
func TestRepositoryCIQueueReworkRunnerMinutesAndMerges(t *testing.T) {
	store := migratedStore(t)
	store.StopReader(t)
	loadRepositoryCIFixture(t, store)
	query := func(sql string) string { return repositoryCIQuery(t, store, sql) }
	for _, check := range []struct{ name, sql, want string }{
		{"queue times", "SELECT pull_request, first_entered_at, merged_at, queue_seconds, entries, removals FROM events.repository_ci_queue_times(" + repositoryCIDay + ") ORDER BY pull_request",
			"7\t2026-12-10 11:40:00.000\t2026-12-10 12:21:02.000\t2462\t2\t1\n9\t2026-12-10 14:30:00.000\t2026-12-10 14:40:01.000\t601\t1\t0"},
		{"queue removals", "SELECT pull_request, removed_at, reason, merged_later FROM events.repository_ci_queue_removals(" + repositoryCIDay + ") ORDER BY removed_at",
			"7\t2026-12-10 11:50:00.000\tCI_FAILURE\t1\n8\t2026-12-10 13:30:00.000\tMANUAL\t0"},
		{"rework", "SELECT item, run_id, run_attempt, job_id, name, jobs, runner_minutes, timed_out, over_ten FROM events.repository_ci_rework(" + repositoryCIDay + ") ORDER BY item, run_id, job_id",
			"cancelled job\t700\t1\t7001\tapply\t1\t360\t1\t0\ncancelled job\t700\t1\t7002\tnotify\t1\t1\t0\t0\ncancelled run\t600\t1\t0\t\t0\t0\t0\t0\ncancelled run\t700\t1\t0\t\t3\t361\t0\t0\n" +
				"double run\t200\t1\t2001\tbuild\t1\t20\t0\t0\ndouble run\t200\t1\t2002\tci-ok\t1\t1\t0\t1\ndouble run\t200\t1\t2003\ttest\t1\t5\t0\t1\nre-run\t100\t2\t0\t\t1\t5\t0\t0"},
		{"rework summary", "SELECT item, items, runner_minutes, jobless, timed_out, over_ten FROM events.repository_ci_rework_summary(" + repositoryCIDay + ") ORDER BY item",
			"cancelled job\t2\t361\t0\t1\t0\ncancelled run\t2\t361\t1\t0\t0\ndouble run\t3\t26\t0\t0\t2\nre-run\t1\t5\t0\t0\t0"},
		{"runner minutes", "SELECT runner_kind, jobs, runner_minutes FROM events.repository_ci_runner_minutes(" + repositoryCIDay + ") ORDER BY runner_kind",
			"GitHub-hosted larger\t1\t60\nGitHub-hosted standard\t10\t85\nnot collected\t1\t5\nself-hosted\t3\t377"},
		{"merges", "SELECT default_branch, merged, merged_into_default, runs, runs_per_merged FROM events.repository_ci_merges(" + repositoryCIDay + ")",
			"main\t3\t2\t11\t5.5"},
		{"job times", "SELECT path, name, kind, jobs, median_seconds, p90_seconds, max_seconds, reaches_bar FROM events.repository_ci_job_times(" + repositoryCIDay + ") WHERE name IN ('build', 'apply', 'notify') ORDER BY path, name, kind",
			".github/workflows/ci.yml\tbuild\tmerge_group\t1\t1200\t1200\t1200\t0\n.github/workflows/ci.yml\tbuild\tpull_request\t2\t300\t600\t600\t0\n.github/workflows/deploy.yml\tapply\tpush\t1\t21600\t21600\t21600\t1"},
	} {
		if got := query(check.sql); got != check.want {
			t.Errorf("%s:\n%s\nwant:\n%s", check.name, got, check.want)
		}
	}
	replaceRepositoryCIView(t, store, "repository_ci_queue_moves", "received_at AS at", "parseDateTime64BestEffort(JSONExtractString(payload, 'updated_at'), 3, 'UTC') AS at")
	timed := "SELECT queue_seconds FROM events.repository_ci_queue_times(" + repositoryCIDay + ") WHERE pull_request = 7"
	if got := query(timed); got != "12062" {
		t.Errorf("control: the queue timed by updated_at gives pull request 7 %s s, want 12062", got)
	} else {
		t.Log("control: the queue timed by updated_at gives pull request 7 12062 s, not 2462 s")
	}
}

// legion_reader reads the repository CI views only through their public views, which give no row
// before Dispatch's first snapshot, every row once a public project names the repository, and none
// once a project not marked public names it too; it is refused each view that has a public one.
// Control: legion_dispatch_reader reads the same rows of the views with no visibility rule all
// along.
func TestLegionReaderReadsRepositoryCIOfAPublicRepositoryAlone(t *testing.T) {
	store := migratedStore(t)
	store.StopReader(t)
	loadRepositoryCIFixture(t, store)
	counts := func(login telemetry.Login, suffix string) string {
		return store.Query(t, login, fmt.Sprintf("SELECT (SELECT count() FROM events.repository_ci_waits%[1]s(%[2]s)), (SELECT count() FROM events.repository_ci_runs%[1]s(%[3]s)), "+
			"(SELECT count() FROM events.repository_ci_queue_times%[1]s(%[3]s)), (SELECT count() FROM events.repository_ci_runner_minutes%[1]s(%[3]s)), "+
			"(SELECT count() FROM events.ci_job_steps%[1]s WHERE repository = 'acme/widgets')", suffix, repositoryCIRequired, repositoryCIDay))
	}
	const all = "5\t11\t2\t4\t5"
	snapshot := func(visibilities ...telemetry.Visibility) {
		t.Helper()
		store.AwaitLaterVisibilityWrite(t)
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), visibilities); err != nil {
			t.Fatal(err)
		}
	}
	for _, stage := range []struct {
		name, want string
		before     func()
	}{
		{"before Dispatch's first snapshot", "0\t0\t0\t0\t0", func() {}},
		{"once a public project names the repository", all, func() {
			snapshot(telemetry.Visibility{Project: "PUB", EventID: 1, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}})
		}},
		{"once a project not marked public names it too", "0\t0\t0\t0\t0", func() {
			snapshot(telemetry.Visibility{Project: "PUB", EventID: 1, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
				telemetry.Visibility{Project: "PRV", EventID: 2, Visibility: model.ProjectPrivate, Repositories: []string{"acme/widgets"}})
		}},
	} {
		stage.before()
		if got := counts(telemetrytest.Reader, "_public"); got != stage.want {
			t.Errorf("%s: legion_reader reads %s rows of the public views, want %s", stage.name, got, stage.want)
		}
		if got := counts(telemetrytest.DispatchReader, ""); got != all {
			t.Errorf("control: %s: legion_dispatch_reader reads %s rows of the views, want %s", stage.name, got, all)
		}
	}
	for _, view := range []string{"repository_ci_waits(" + repositoryCIRequired + ")", "repository_ci_heads(" + repositoryCIRequired + ")",
		"repository_ci_queue_moves(repository = 'acme/widgets')", "repository_ci_jobs(" + repositoryCIDay + ")", "ci_job_steps"} {
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+view); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", view, err)
		}
	}
}

// ciRunDelivery is GitHub's workflow_run body of attempt 1 of run 62 of Acme/Steps at action,
// updated at updated.
func ciRunDelivery(t *testing.T, action, updated, delivery string) telemetrytest.Publish {
	t.Helper()
	status, conclusion := "queued", any(nil)
	if action == "completed" {
		status, conclusion = "completed", "success"
	}
	body, err := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": "Acme/Steps", "default_branch": "main"},
		"workflow_run": map[string]any{"id": 62, "run_attempt": 1, "name": "CI", "path": ".github/workflows/ci.yml", "event": "push",
			"status": status, "conclusion": conclusion, "head_branch": "work", "head_sha": "abcdefabcdefabcdefabcdefabcdefabcdefabcd",
			"pull_requests": []any{}, "created_at": "2026-12-10T09:00:00Z", "run_started_at": "2026-12-10T09:00:00Z", "updated_at": updated}})
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_run"`), Delivery: delivery, Body: body}
}

// A run attempt's request outlives the merge that folds its requested row into its completed one:
// run 62's requested delivery, updated at 09:00:00, then its completed one, updated at 09:07:00, and
// the requested delivery again, updated at 09:00:05 as a later copy says, leave
// events.ci_run_requests the request at 09:00:00 once both tables are merged. Control: events.ci_runs, merged, holds the completed row alone, with no trace of the
// request's time.
func repositoryCIRunRequest(t *testing.T, store *telemetrytest.Store) {
	insertBusIn(t, store, ciRunDelivery(t, "requested", "2026-12-10T09:00:00Z", "00000000-0000-4000-8000-000000000621"),
		ciRunDelivery(t, "completed", "2026-12-10T09:07:00Z", "00000000-0000-4000-8000-000000000622"))
	insertBusIn(t, store, ciRunDelivery(t, "requested", "2026-12-10T09:00:05Z", "00000000-0000-4000-8000-000000000623"))
	for _, table := range []string{"ci_runs", "ci_run_requests"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
			t.Fatalf("merge events.%s: %v", table, err)
		}
	}
	const kept = "SELECT count(), min(requested_at) FROM events.ci_run_requests WHERE repository = 'acme/steps' AND run_id = 62"
	if got, want := store.Query(t, telemetrytest.Admin, kept), "1\t2026-12-10 09:00:00.000"; got != want {
		t.Errorf("events.ci_run_requests after the merge: %q, want one row of 09:00:00", got)
	}
	const merged = "SELECT count(), any(action), any(updated_at) FROM events.ci_runs WHERE repository = 'acme/steps' AND run_id = 62"
	if got := store.Query(t, telemetrytest.Admin, merged); got != "1\tcompleted\t2026-12-10 09:07:00.000" {
		t.Errorf("control: events.ci_runs after the merge holds %q, want the completed row alone", got)
	} else {
		t.Log("control: events.ci_runs after the merge holds the completed row alone, updated at 09:07:00, with no request time")
	}
}
