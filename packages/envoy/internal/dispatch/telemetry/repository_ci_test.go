package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	repositoryCIVersion         = 20261222110830
	repositoryCITimeoutsVersion = 20261229231500
)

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

const repositoryCIDay = "repository = 'Acme/Widgets', since = '2026-12-10 00:00:00', until = '2026-12-11 00:00:00'"

const repositoryCIRequired = repositoryCIDay + ", required = ['ci-ok', 'pr-title']"

func loadRepositoryCIFixture(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	for _, statement := range strings.Split(repositoryCIFixture, ";\n") {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("load the repository CI fixture: %v", err)
		}
	}
}

func repositoryCIQuery(t *testing.T, store *telemetrytest.Store, sql string) string {
	t.Helper()
	return store.Query(t, telemetrytest.Admin, sql)
}

func repositoryCIViewStatement(t *testing.T, migration, view string) string {
	t.Helper()
	text, err := telemetry.SchemaFiles.ReadFile("schema/" + migration)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	var found string
	for _, statement := range statements {
		if strings.Contains(statement, "CREATE OR REPLACE VIEW events."+view+"\n") {
			found = statement
		}
	}
	if found == "" {
		t.Fatalf("control: %s makes no events.%s", migration, view)
	}
	return found
}

func replaceRepositoryCIView(t *testing.T, store *telemetrytest.Store, view, old, new string) {
	t.Helper()
	original := repositoryCIViewStatement(t, newestMigrationHolding(t, "CREATE OR REPLACE VIEW events."+view+"\n"), view)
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

func insertBusIn(t *testing.T, store *telemetrytest.Store, publishes ...telemetrytest.Publish) {
	t.Helper()
	var rows strings.Builder
	for _, publish := range publishes {
		messages, err := publish.Messages()
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range messages {
			stream, _, ok := testnatsstream.DurableOf(testnatsstream.NotificationsFilters, message.Subject)
			if !ok {
				t.Fatalf("no durable of the event store reads subject %s", message.Subject)
			}
			row, err := json.Marshal(map[string]string{"stream": stream, "subject": message.Subject, "body": string(message.Data)})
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

const (
	ciJobFieldsQuery = "SELECT job_id, action, steps_read, runner_group_name, default_branch, length(steps), steps[2].number, steps[2].name, steps[2].conclusion, " +
		"ifNull(toString(steps[2].started_at), 'null'), ifNull(toString(steps[2].completed_at), 'null') FROM events.ci_jobs FINAL WHERE repository = 'acme/steps' ORDER BY job_id"
	unreadCIJobFields    = "\tcompleted\t0\t\t\t0\t0\t\t\tnull\tnull"
	completedCIJobFields = "\tcompleted\t1\tGitHub Actions\tmain\t3\t2\tBuild\tsuccess\t2026-12-10 10:00:35.000\t2026-12-10 10:10:20.000"
)

func TestTheCIJobsTableTypesEachJobsStepsRunnerGroupAndDefaultBranch(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), repositoryCIVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", repositoryCIVersion, err)
	}
	insertBusIn(t, store, ciJobDelivery(t, 71, "queued"), ciJobDelivery(t, 71, "completed"))
	migrateThrough(t, store, repositoryCIVersion)
	insertBusIn(t, store, ciJobDelivery(t, 72, "completed"), ciJobDelivery(t, 72, "queued"))
	insertBusIn(t, store, telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_run"`), Delivery: "00000000-0000-4000-8000-000000000611",
		Body: json.RawMessage(`{"action":"completed","repository":{"full_name":"Acme/Steps","default_branch":"main"},"workflow_run":{"id":61,"run_attempt":1,"name":"CI","path":".github/workflows/ci.yml","event":"push","status":"completed","conclusion":"success","head_branch":"work","head_sha":"abcdefabcdefabcdefabcdefabcdefabcdefabcd","pull_requests":[],"created_at":"2026-12-10T09:59:58Z","run_started_at":"2026-12-10T09:59:59Z","updated_at":"2026-12-10T10:10:40Z"}}`)})

	want := "71" + unreadCIJobFields + "\n72" + completedCIJobFields
	if got := store.Query(t, telemetrytest.Admin, ciJobFieldsQuery); got != want {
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

func TestRepositoryCIWaitsSplitIntoTheirCriticalPaths(t *testing.T) {
	store := migratedStore(t)
	store.StopReader(t)
	loadRepositoryCIFixture(t, store)
	query := func(sql string) string { return repositoryCIQuery(t, store, sql) }

	waits := "SELECT kind, substring(head_sha, 1, 4), pull_request, ifNull(toString(wait_seconds), state), is_open, runs FROM events.repository_ci_waits(" + repositoryCIRequired + ") ORDER BY first_run_at"
	if got, want := query(waits), "pull_request\taaaa\t7\t1560\t0\t2\nmerge_group\tbbbb\t7\t1260\t0\t1\npull_request\tdddd\t8\topen\t1\t1\npull_request\teeee\t9\t300\t0\t1\npull_request\tffff\t10\t3000\t0\t2\npull_request\t1111\t12\tnot measured\t0\t1"; got != want {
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
		storeCase{"TestTheRequestOfARunOutlivesItsCompletedDelivery", repositoryCIRunRequest},
	)
}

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
	replaceRepositoryCIView(t, store, "repository_ci_heads", "SELECT (min(created_at), max(created_at)) FROM events.ci_runs", "SELECT (max(created_at), max(created_at)) FROM events.ci_runs")
	if got, want := query(fmt.Sprintf(later, "2026-12-12 00:00:00", "2026-12-13 00:00:00")), "2026-12-12 09:00:01.000\t\\N\t1"; got != want {
		t.Errorf("control: with a head's history read from its latest run, the query of 2026-12-12 reads %q, want %q", got, want)
	} else {
		t.Log("control: with a head's history read from its latest run, the query of 2026-12-12 takes head 6666 with a start that day, and its first run as one with no row")
	}
}

func TestRepositoryCIPricesListCountsCeilingsAndCompleteness(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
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
			"GitHub-hosted standard\tlinux-2core\t16\t0.096\nself-hosted\tunpriced:linux-ci-lane\t10\tnull"},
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
	replaceRepositoryCIView(t, store, "repository_ci_ceilings", "WHERE ran = 1 AND conclusion NOT IN ('cancelled', 'timed_out')", "WHERE ran = 1")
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

func TestRepositoryCIQueueReworkRunnerMinutesAndMerges(t *testing.T) {
	store := migratedStore(t)
	store.StopReader(t)
	loadRepositoryCIFixture(t, store)
	query := func(sql string) string { return repositoryCIQuery(t, store, sql) }
	for _, check := range []struct{ name, sql, want string }{
		{"queue times", "SELECT pull_request, first_entered_at, merged_at, queue_seconds, entries, removals FROM events.repository_ci_queue_times(" + repositoryCIDay + ") ORDER BY pull_request",
			"7\t2026-12-10 11:40:00.000\t2026-12-10 12:21:02.000\t2161.5\t2\t1\n9\t2026-12-10 14:30:00.000\t2026-12-10 14:40:01.000\t600\t1\t0"},
		{"queue removals", "SELECT pull_request, removed_at, reason, merged_later FROM events.repository_ci_queue_removals(" + repositoryCIDay + ") ORDER BY removed_at",
			"7\t2026-12-10 11:50:00.000\tCI_FAILURE\t1\n8\t2026-12-10 13:30:00.000\tMANUAL\t0"},
		{"rework", "SELECT item, run_id, run_attempt, job_id, name, jobs, runner_minutes, ifNull(toString(timed_out), 'null'), over_ten FROM events.repository_ci_rework(" + repositoryCIDay + ") ORDER BY item, run_id, job_id",
			"cancelled job\t700\t1\t7001\tapply\t1\t360\tnull\t0\ncancelled job\t700\t1\t7002\tnotify\t1\t1\tnull\t0\ncancelled run\t600\t1\t0\t\t0\t0\t0\t0\ncancelled run\t700\t1\t0\t\t3\t361\t0\t0\n" +
				"double run\t200\t1\t2001\tbuild\t1\t20\t0\t0\ndouble run\t200\t1\t2002\tci-ok\t1\t1\t0\t1\ndouble run\t200\t1\t2003\ttest\t1\t5\t0\t1\nre-run\t100\t2\t0\t\t1\t5\t0\t0"},
		{"rework summary", "SELECT item, items, runner_minutes, jobless, timed_out, timeout_not_read, over_ten FROM events.repository_ci_rework_summary(" + repositoryCIDay + ") ORDER BY item",
			"cancelled job\t2\t361\t0\t0\t2\t0\ncancelled run\t2\t361\t1\t0\t0\t0\ndouble run\t3\t26\t0\t0\t0\t2\nre-run\t1\t5\t0\t0\t0\t0"},
		{"runner minutes", "SELECT runner_kind, jobs, runner_minutes FROM events.repository_ci_runner_minutes(" + repositoryCIDay + ") ORDER BY runner_kind",
			"GitHub-hosted larger\t1\t60\nGitHub-hosted standard\t10\t85\nnot collected\t1\t5\nself-hosted\t3\t377"},
		{"merges", "SELECT default_branch, merged, merged_into_default, runs, runs_per_merged FROM events.repository_ci_merges(" + repositoryCIDay + ")",
			"main\t3\t2\t11\t5.5"},
		{"job times", "SELECT path, name, kind, jobs, median_seconds, p90_seconds, max_seconds, reaches_bar FROM events.repository_ci_job_times(" + repositoryCIDay + ") WHERE name IN ('build', 'apply', 'notify') ORDER BY path, name, kind",
			".github/workflows/ci.yml\tbuild\tmerge_group\t1\t1200\t1200\t1200\t0\n.github/workflows/ci.yml\tbuild\tpull_request\t2\t300\t600\t600\t0"},
	} {
		if got := query(check.sql); got != check.want {
			t.Errorf("%s:\n%s\nwant:\n%s", check.name, got, check.want)
		}
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), `INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, written_at) VALUES
('github.q14', 'q14', 'e14', 'acme/widgets', 'pr', 'enqueued', 15, '2026-12-10 16:00:00', '{"action":"enqueued","number":15,"base_ref":"main","updated_at":"2026-12-10T15:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q15', 'q15', 'e15', 'acme/widgets', 'pr', 'dequeued', 15, '2026-12-10 16:20:00', '{"action":"dequeued","number":15,"base_ref":"main","reason":"MANUAL","updated_at":"2026-12-10T15:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3)),
('github.q16', 'q16', 'e16', 'acme/widgets', 'pr', 'closed', 15, '2026-12-10 20:00:01', '{"action":"closed","number":15,"base_ref":"main","merged":"true","merged_at":"2026-12-10T20:00:00Z","updated_at":"2026-12-10T20:00:00Z"}', 'notifications.github.acme.widgets.pull_request', now64(3))`); err != nil {
		t.Fatal(err)
	}
	queued := "SELECT pull_request, queue_seconds, entries, removals FROM events.repository_ci_queue_times(" + repositoryCIDay + ") WHERE pull_request IN (7, 15) ORDER BY pull_request"
	const wantQueued = "7\t2161.5\t2\t1\n15\t1200\t1\t1"
	if got := query(queued); got != wantQueued {
		t.Errorf("queue times of a pull request taken again after a removal, and of one merged after its removal:\n%s\nwant:\n%s", got, wantQueued)
	}
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), repositoryCIViewStatement(t, fmt.Sprintf("%d_repository_ci.up.sql", repositoryCIVersion), "repository_ci_queue_times")); err != nil {
		t.Fatal(err)
	}
	if got := query(queued); got == wantQueued || got != "7\t2462\t2\t1\n15\t14400\t1\t1" {
		t.Errorf("control: the queue timed from its first entry to its merge reads:\n%s\nwant 2462 s and 14400 s", got)
	} else {
		t.Log("control: the queue timed from its first entry to its merge gives pull request 7 2462 s, not 2161.5 s, and pull request 15 14400 s, not 1200 s")
	}
	if err := schema.Exec(t.Context(), repositoryCIViewStatement(t, "20261223233000_repository_ci_queue_time.up.sql", "repository_ci_queue_times")); err != nil {
		t.Fatal(err)
	}
	replaceRepositoryCIView(t, store, "repository_ci_queue_moves", "received_at AS at", "parseDateTime64BestEffort(JSONExtractString(payload, 'updated_at'), 3, 'UTC') AS at")
	timed := "SELECT queue_seconds FROM events.repository_ci_queue_times(" + repositoryCIDay + ") WHERE pull_request = 7"
	if got := query(timed); got != "12062" {
		t.Errorf("control: the queue timed by updated_at gives pull request 7 %s s, want 12062", got)
	} else {
		t.Log("control: the queue timed by updated_at gives pull request 7 12062 s, not 2161.5 s")
	}
}

func TestLegionReaderReadsRepositoryCIOfAPublicRepositoryAlone(t *testing.T) {
	store := migratedStore(t)
	store.StopReader(t)
	loadRepositoryCIFixture(t, store)
	counts := func(login telemetry.Login, suffix string) string {
		return store.Query(t, login, fmt.Sprintf("SELECT (SELECT count() FROM events.repository_ci_waits%[1]s(%[2]s)), (SELECT count() FROM events.repository_ci_runs%[1]s(%[3]s)), "+
			"(SELECT count() FROM events.repository_ci_queue_times%[1]s(%[3]s)), (SELECT count() FROM events.repository_ci_runner_minutes%[1]s(%[3]s)), "+
			"(SELECT count() FROM events.ci_job_steps%[1]s WHERE repository = 'acme/widgets')", suffix, repositoryCIRequired, repositoryCIDay))
	}
	const all = "6\t11\t2\t4\t5"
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

// ciRun and ciJob are a run attempt and a job as GitHub's deliveries give them. A time is a day of
// December 2026 and a clock time, "10 10:00:00". A run with no name names no workflow file either.
type ciRun struct {
	id, attempt                                    int
	name, event, branch, head, created, conclusion string
	pullRequest                                    int
	ended                                          string
}

type ciJob struct {
	id, run, attempt                   int
	name, head, runner                 string
	queued, started, ended, conclusion string
	step                               string
}

func decemberTime(clock string) any {
	if clock == "" {
		return nil
	}
	return "2026-12-" + strings.Replace(clock, " ", "T", 1) + "Z"
}

func ciLaneDelivery(t *testing.T, repository, event, action string, id, attempt int, object map[string]any) telemetrytest.Publish {
	t.Helper()
	payload := map[string]any{"action": action, event: object}
	if repository != "" {
		payload["repository"] = map[string]any{"full_name": repository, "default_branch": "main"}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"` + event + `"`), Body: body,
		Delivery: uuid.NewSHA1(uuid.Nil, fmt.Appendf(nil, "%s %s %s %d %d", repository, event, action, id, attempt)).String()}
}

func (r ciRun) delivery(t *testing.T, repository, action string) telemetrytest.Publish {
	t.Helper()
	path := ".github/workflows/" + r.name + ".yml"
	if r.name == "" {
		path = ""
	}
	run := map[string]any{"id": r.id, "run_attempt": max(r.attempt, 1), "name": r.name, "path": path, "event": r.event,
		"head_branch": r.branch, "head_sha": r.head, "pull_requests": []any{}, "created_at": decemberTime(r.created), "run_started_at": decemberTime(r.created),
		"updated_at": decemberTime(r.created), "status": "queued", "conclusion": nil}
	if r.pullRequest > 0 {
		run["pull_requests"] = []any{map[string]any{"number": r.pullRequest}}
	}
	if action == "completed" {
		run["status"], run["conclusion"], run["updated_at"] = "completed", r.conclusion, decemberTime(r.ended)
	}
	return ciLaneDelivery(t, repository, "workflow_run", action, r.id, max(r.attempt, 1), run)
}

func (j ciJob) delivery(t *testing.T, repository, action string) telemetrytest.Publish {
	t.Helper()
	job := map[string]any{"id": j.id, "run_id": j.run, "run_attempt": max(j.attempt, 1), "name": j.name, "head_sha": j.head, "labels": []string{"ubuntu-24.04"},
		"created_at": decemberTime(j.queued), "status": action, "conclusion": nil, "runner_name": nil, "steps": []any{}}
	if action != "queued" {
		job["runner_name"], job["started_at"] = j.runner, decemberTime(j.started)
	}
	if action == "completed" {
		job["conclusion"], job["completed_at"] = j.conclusion, decemberTime(j.ended)
	}
	if j.step != "" {
		job["steps"] = []any{map[string]any{"number": 1, "name": j.step, "status": "completed", "conclusion": j.conclusion, "started_at": decemberTime(j.started), "completed_at": decemberTime(j.ended)}}
	}
	return ciLaneDelivery(t, repository, "workflow_job", action, j.id, max(j.attempt, 1), job)
}

func ciRunsCompleted(t *testing.T, repository string, runs ...ciRun) (publishes []telemetrytest.Publish) {
	t.Helper()
	for _, run := range runs {
		publishes = append(publishes, run.delivery(t, repository, "completed"))
	}
	return publishes
}

func ciJobsCompleted(t *testing.T, repository string, jobs ...ciJob) (publishes []telemetrytest.Publish) {
	t.Helper()
	for _, job := range jobs {
		publishes = append(publishes, job.delivery(t, repository, "completed"))
	}
	return publishes
}

var repositoryCIViewRead = regexp.MustCompile(`events\.(repository_ci_\w+)\(`)

// withEarlierRepositoryCIViews runs read, which reads the views that sql names, with each view of
// migration repositoryCITimeoutsVersion that they read, directly or through another, as the
// migrations before it leave it, and then makes the migration's own again.
func withEarlierRepositoryCIViews(t *testing.T, store *telemetrytest.Store, sql string, read func()) {
	t.Helper()
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	latest, current, earlier := map[string]string{}, map[string]string{}, map[string]string{}
	for _, migration := range migrations {
		if migration.Version > repositoryCITimeoutsVersion {
			break
		}
		statements, err := telemetry.Statements(migration.SQL)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			_, named, isView := strings.Cut(statement, "CREATE OR REPLACE VIEW events.")
			if !isView {
				continue
			}
			view, _, _ := strings.Cut(named, "\n")
			if migration.Version == repositoryCITimeoutsVersion {
				current[view], earlier[view] = statement, latest[view]
			}
			latest[view] = statement
		}
	}
	var remade []string
	for unread := []string{sql}; len(unread) > 0; unread = unread[1:] {
		for _, match := range repositoryCIViewRead.FindAllStringSubmatch(unread[0], -1) {
			if view := match[1]; current[view] != "" && !slices.Contains(remade, view) {
				remade, unread = append(remade, view), append(unread, current[view], earlier[view])
			}
		}
	}
	schema := store.Client(telemetrytest.Schema)
	defer func() {
		for _, view := range remade {
			if err := schema.Exec(t.Context(), current[view]); err != nil {
				t.Fatalf("make the migration's %s again: %v", view, err)
			}
		}
	}()
	for _, view := range remade {
		if err := schema.Exec(t.Context(), earlier[view]); err != nil {
			t.Fatalf("control: make the earlier %s: %v", view, err)
		}
	}
	read()
}

// ciRule is a rule of the views: the answer of sql under it, and the answer the earlier views gave.
type ciRule struct{ name, sql, want, earlier string }

func requireCIRules(t *testing.T, store *telemetrytest.Store, login telemetry.Login, rules ...ciRule) {
	t.Helper()
	var read strings.Builder
	for _, rule := range rules {
		read.WriteString(rule.sql + "\n")
		if got := store.Query(t, login, rule.sql); got != rule.want {
			t.Errorf("%s:\n%s\nwant:\n%s", rule.name, got, rule.want)
		}
	}
	withEarlierRepositoryCIViews(t, store, read.String(), func() {
		for _, rule := range rules {
			if got := store.Query(t, login, rule.sql); got != rule.earlier || got == rule.want {
				t.Errorf("control: %s: the earlier views read:\n%s\nwant:\n%s\nand not the rule's answer", rule.name, got, rule.earlier)
			} else {
				t.Logf("control: %s: the earlier views read %q", rule.name, got)
			}
		}
	})
}

// requireCIControl fails unless sql answers want over view with new in place of old, and another answer
// over the view as it is.
func requireCIControl(t *testing.T, store *telemetrytest.Store, login telemetry.Login, name, view, old, new, sql, want string) {
	t.Helper()
	requireCIControlOf(t, store, login, name, view, []string{old, new}, sql, want)
}

// requireCIControlOf is requireCIControl for a view changed in several places, each old then new.
func requireCIControlOf(t *testing.T, store *telemetrytest.Store, login telemetry.Login, name, view string, changes []string, sql, want string) {
	t.Helper()
	if got := store.Query(t, login, sql); got == want {
		t.Errorf("%s: the view as it is reads %q too", name, got)
	}
	restore := changedView(t, store, view, changes...)
	defer restore()
	if got := store.Query(t, login, sql); got != want {
		t.Errorf("control: %s: %q, want %q", name, got, want)
	} else {
		t.Logf("control: %s: %q", name, got)
	}
}

func repositoryCIArguments(repository, since, until string) string {
	return fmt.Sprintf("(repository = '%s', since = '2026-12-%s 00:00:00', until = '2026-12-%s 00:00:00')", repository, since, until)
}

func repositoryCIHeadArguments(repository, since, until, required string) string {
	return strings.TrimSuffix(repositoryCIArguments(repository, since, until), ")") + ", required = [" + required + "])"
}

const (
	stoppedHead = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
	queueBranch = "gh-readonly-queue/main/pr-61-a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
)

func TestRepositoryCISaysHowAJobEnded(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/ends"
	insertBusIn(t, store, append(ciRunsCompleted(t, repository,
		ciRun{id: 3000, name: "nightly", event: "push", branch: "main", head: stoppedHead, created: "10 10:00:00", ended: "10 16:02:00", conclusion: "cancelled"},
		ciRun{id: 3100, name: "ci", event: "pull_request", branch: "work", head: "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", pullRequest: 61, created: "10 11:00:00", ended: "10 11:05:00", conclusion: "success"},
		ciRun{id: 3200, name: "ci", event: "merge_group", branch: queueBranch, head: "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2", created: "10 12:00:00", ended: "10 12:08:20", conclusion: "failure"}),
		ciRun{id: 3300, name: "nightly", event: "push", branch: "main", head: stoppedHead, created: "10 13:00:00"}.delivery(t, repository, "requested"),
		ciJob{id: 33001, run: 3300, name: "running", head: stoppedHead, queued: "10 13:00:05"}.delivery(t, repository, "in_progress"))...)
	insertBusIn(t, store, ciJobsCompleted(t, repository,
		ciJob{id: 30001, run: 3000, name: "limited", head: stoppedHead, runner: "r1", queued: "10 10:00:05", started: "10 10:00:10", ended: "10 10:10:10", conclusion: "timed_out"},
		ciJob{id: 30002, run: 3000, name: "stopped after 361 minutes", head: stoppedHead, runner: "r2", queued: "10 10:00:05", started: "10 10:00:10", ended: "10 16:01:10", conclusion: "cancelled"},
		ciJob{id: 30003, run: 3000, name: "stopped after 5 minutes", head: stoppedHead, runner: "r3", queued: "10 10:00:05", started: "10 10:00:10", ended: "10 10:05:10", conclusion: "cancelled"},
		ciJob{id: 30004, run: 3000, name: "never started", head: stoppedHead, queued: "10 10:00:05", started: "10 10:00:05", ended: "10 16:02:00", conclusion: "cancelled"},
		ciJob{id: 30005, run: 3000, name: "passed", head: stoppedHead, runner: "r4", queued: "10 10:00:05", started: "10 10:00:10", ended: "10 10:07:10", conclusion: "success"},
		ciJob{id: 30006, run: 3000, name: "limited without a runner", head: stoppedHead, queued: "10 10:00:05", started: "10 10:00:05", ended: "10 10:20:05", conclusion: "timed_out"},
		ciJob{id: 31001, run: 3100, name: "build", head: "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", runner: "r5", queued: "10 11:00:05", started: "10 11:00:10", ended: "10 11:04:10", conclusion: "success"},
		ciJob{id: 32001, run: 3200, name: "build", head: "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2", runner: "r6", queued: "10 12:00:05", started: "10 12:00:10", ended: "10 12:08:10", conclusion: "timed_out"})...)

	day := repositoryCIArguments(repository, "10", "11")
	requireCIRules(t, store, telemetrytest.Admin,
		// A job that GitHub ended timed_out timed out with no record of its workflow, and counts where it ran.
		// One that got a runner and ended cancelled is not judged by a fixed limit.
		ciRule{"what a job's conclusion says of its time limit",
			"SELECT job_id, conclusion, ifNull(toString(timed_out), 'null'), ifNull(toString(counted), 'null') FROM events.repository_ci_jobs" + day +
				" WHERE conclusion = 'timed_out' OR conclusion = 'cancelled' AND runner_name != '' ORDER BY job_id",
			"30001\ttimed_out\t1\t1\n30002\tcancelled\tnull\tnull\n30003\tcancelled\tnull\tnull\n30006\ttimed_out\t1\t0\n32001\ttimed_out\t1\t1",
			"30001\ttimed_out\t0\t1\n30002\tcancelled\t1\t1\n30003\tcancelled\t0\t0\n30006\ttimed_out\t0\t0\n32001\ttimed_out\t0\t1"},
		ciRule{"the rework holds a timed-out job as one, and its minutes in no cancellation's row",
			"SELECT item, run_id, job_id, jobs, runner_minutes, ifNull(toString(timed_out), 'null') FROM events.repository_ci_rework" + day + " ORDER BY item, job_id",
			"cancelled job\t3000\t30002\t1\t361\tnull\ncancelled job\t3000\t30003\t1\t5\tnull\ncancelled run\t3000\t0\t6\t373\t0\ndouble run\t3200\t32001\t1\t8\t1\ntimed-out job\t3000\t30001\t1\t10\t1\ntimed-out job\t3000\t30006\t1\t0\t1\ntimed-out job\t3200\t32001\t1\t8\t1",
			"cancelled job\t3000\t30002\t1\t361\t1\ncancelled job\t3000\t30003\t1\t5\t0\ncancelled run\t3000\t0\t6\t383\t0\ndouble run\t3200\t32001\t1\t8\t0"},
		ciRule{"a timed-out job reached no end that sets a ceiling", "SELECT name, longest_seconds FROM events.repository_ci_ceilings" + day + " ORDER BY name, longest_seconds",
			"build\t240\npassed\t420", "build\t480\nlimited\t600\npassed\t420"},
		ciRule{"a job whose timeout is not read has no counted time", "SELECT name FROM events.repository_ci_job_times" + day + " WHERE name LIKE 'stopped%'", "", "stopped after 361 minutes"})

	readings := "SELECT job_id, timeout_reading, ifNull(toString(timed_out), 'null') FROM events.repository_ci_jobs" + day + " ORDER BY job_id"
	const wantReadings = "30001\ttimed out\t1\n30002\tnot read\tnull\n30003\tnot read\tnull\n30004\tnot timed out\t0\n30005\tnot timed out\t0\n30006\ttimed out\t1\n" +
		"31001\tnot timed out\t0\n32001\ttimed out\t1\n33001\tnot ended\tnull"
	if got := store.Query(t, telemetrytest.Admin, readings); got != wantReadings {
		t.Errorf("how each job ended:\n%s\nwant:\n%s", got, wantReadings)
	}
	counts := "SELECT item, items, runner_minutes, timed_out, not_timed_out, timeout_missing, timeout_not_read FROM events.repository_ci_rework_summary" + day + " ORDER BY item"
	const wantCounts = "cancelled job\t2\t366\t0\t0\t0\t2\ncancelled run\t1\t373\t0\t0\t0\t0\ndouble run\t1\t8\t1\t0\t0\t0\ntimed-out job\t3\t18\t3\t0\t0\t0"
	if got := store.Query(t, telemetrytest.Admin, counts); got != wantCounts {
		t.Errorf("the rework by how its jobs ended:\n%s\nwant:\n%s", got, wantCounts)
	}
	started := "SELECT groupUniqArray(timeout_reading) FROM events.repository_ci_jobs" + day + " WHERE conclusion = 'cancelled' AND runner_name != ''"
	for _, control := range []struct{ name, old, new, want string }{
		{"GitHub's default limit in place of the record that is not read", "'not timed out', 'not read') AS timeout_reading",
			"'not timed out', job_seconds >= 21600, 'timed out', 'not timed out') AS timeout_reading", "['timed out','not timed out']"},
		{"a record that is not read taken for a file that does not exist", "'not timed out', 'not read') AS timeout_reading", "'not timed out', 'missing') AS timeout_reading", "['missing']"},
	} {
		requireCIControl(t, store, telemetrytest.Admin, control.name, "repository_ci_jobs", control.old, control.new,
			strings.Replace(started, "groupUniqArray(timeout_reading)", "arrayReverseSort(groupUniqArray(timeout_reading))", 1), control.want)
	}
	requireCIControl(t, store, telemetrytest.Admin, "a cancellation before a runner taken for one that ran", "repository_ci_jobs",
		"j.conclusion != 'cancelled' OR j.runner_name = ''", "j.conclusion != 'cancelled'",
		"SELECT timeout_reading FROM events.repository_ci_jobs"+day+" WHERE job_id = 30004", "not read")
	requireCIControl(t, store, telemetrytest.Admin, "a job not read counted with those that did not time out", "repository_ci_rework_summary",
		"countIf(timeout_reading = 'not timed out')", "countIf(timeout_reading IN ('not timed out', 'not read'))",
		"SELECT not_timed_out FROM events.repository_ci_rework_summary"+day+" WHERE item = 'cancelled job'", "2")
}

// The jobs of acme/runnerwaits are queued at 10:00:00, but for 34007, which names no queued time. 34001 to
// 34004 did not run: 34001 starts at 12 s and ends at 10 s, the others end at 10 s, 34002 with a runner and no
// start, 34003 with neither, and 34004 with no runner and the start GitHub gives a job that never had one, its
// creation. 34005 starts and ends at 12 s, 34006 runs from 12 s to 60 s, and 34008 is 34001 with no runner. 34009
// is 34006 with a status that is not completed, beside its end: nothing says that its runner's job ran to it.
func TestRepositoryCIRunnerWaitIsNullWhereNothingSaysWhenItEnded(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/runnerwaits"
	ciSnapshot(t, store, []string{repository}, nil)
	job := func(id int, runner, queued, started, ended string) ciJob {
		return ciJob{id: id, run: 3400, name: fmt.Sprintf("job-%d", id), head: stoppedHead, runner: runner, queued: queued, started: started, ended: ended, conclusion: "cancelled"}
	}
	insertBusIn(t, store, append(ciRunsCompleted(t, repository,
		ciRun{id: 3400, name: "nightly", event: "push", branch: "main", head: stoppedHead, created: "10 09:59:55", ended: "10 10:02:00", conclusion: "cancelled"}),
		ciJobsCompleted(t, repository,
			job(34001, "r1", "10 10:00:00", "10 10:00:12", "10 10:00:10"), job(34002, "r2", "10 10:00:00", "", "10 10:00:10"),
			job(34003, "", "10 10:00:00", "", "10 10:00:10"), job(34004, "", "10 10:00:00", "10 10:00:00", "10 10:00:10"),
			job(34005, "r3", "10 10:00:00", "10 10:00:12", "10 10:00:12"), job(34006, "r4", "10 10:00:00", "10 10:00:12", "10 10:01:00"),
			job(34007, "r5", "", "10 10:00:12", "10 10:01:00"), job(34008, "", "10 10:00:00", "10 10:00:12", "10 10:00:10"))...)...)
	unfinished := job(34009, "r6", "10 10:00:00", "10 10:00:12", "10 10:01:00").delivery(t, repository, "completed")
	unfinished.Body = bytes.Replace(unfinished.Body, []byte(`"status":"completed"`), []byte(`"status":"in_progress"`), 1)
	insertBusIn(t, store, unfinished)
	waits := "SELECT arrayStringConcat(groupArray(ifNull(toString(runner_wait_seconds), 'null')), ' ') FROM (SELECT * FROM events.repository_ci_jobs_public" +
		repositoryCIArguments(repository, "10", "11") + " ORDER BY job_id)"
	const (
		toStartOrEnd = "if(ran, j.started_at, j.completed_at)"
		didNotRun    = " OR (j.runner_name != '' AND ran = 0)"
		startsLater  = " OR ifNull(j.started_at > j.completed_at, false)"
	)
	requireCIAnswerAndChanges(t, store, "the runner waits of the jobs 34001 to 34009", "repository_ci_jobs", waits, "null null 10 10 12 12 null null null",
		ciChange{"a job that starts after its end taken for one that never started", []string{startsLater, ""}, "null null 10 10 12 12 null 10 null"},
		ciChange{"a job that a runner had and that did not run taken for one that never started", []string{didNotRun, ""}, "null 10 10 10 12 12 null null 60"},
		ciChange{"a job that a runner had left out for want of its start alone", []string{"(j.runner_name != '' AND ran = 0)", "(j.runner_name != '' AND j.started_at IS NULL)"}, "null null 10 10 12 12 null null 60"},
		ciChange{"no wait for a job that no runner took", []string{didNotRun, " OR ran = 0"}, "null null null null 12 12 null null null"},
		ciChange{"GitHub's start of a job that never started taken for one", []string{toStartOrEnd, "ifNull(j.started_at, j.completed_at)"}, "null null 10 0 12 12 null null null"},
		ciChange{"a job that ended as it started taken for one that starts after its end", []string{"j.started_at > j.completed_at", "j.started_at >= j.completed_at"}, "null null 10 10 null 12 null null null"},
		ciChange{"a job that ran waiting to its end", []string{toStartOrEnd, "j.completed_at"}, "null null 10 10 12 60 null null null"},
		ciChange{"a job with no queued time waiting from its run's creation", []string{"if(j.created_at IS NULL OR ", "if(",
			"dateDiff('millisecond', j.created_at", "dateDiff('millisecond', ifNull(j.created_at, r.created_at)"}, "null null 10 10 12 12 17 null null"})
}

const (
	lateHead   = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	otherHead  = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	runColumns = "ifNull(workflow, 'null'), ifNull(path, 'null'), ifNull(event, 'null'), ifNull(kind, 'null'), ifNull(toString(pull_request), 'null'), " +
		"ifNull(toString(run_created_at), 'null'), ifNull(run_status, 'null'), ifNull(toString(run_completed_at), 'null'), ifNull(toString(edit_triggered), 'null')"
	noRunColumns = "\tnull\tnull\tnull\tnull\tnull\tnull\tnull\tnull\tnull"
	lateRun      = "\tci\t.github/workflows/ci.yml\tpull_request\tpull_request\t51\t2026-12-10 10:00:00.000\tcompleted\t2026-12-10 10:12:00.000\t0"
)

func ciSnapshot(t *testing.T, store *telemetrytest.Store, public, private []string) {
	t.Helper()
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", EventID: 1, Visibility: model.ProjectPublic, Repositories: public},
		{Project: "PRV", EventID: 2, Visibility: model.ProjectPrivate, Repositories: private},
	}); err != nil {
		t.Fatal(err)
	}
}

func requireCIAnswer(t *testing.T, store *telemetrytest.Store, name, sql, want string) {
	t.Helper()
	if got := store.Query(t, telemetrytest.Reader, sql); got != want {
		t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
	}
}

// The jobs of one run reach acme/jobfirst before the run and acme/runfirst after it, each delivery
// twice and an older one last. legion_reader reads both.
func TestRepositoryCIJobIsOneRowBeforeAndAfterItsRun(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	ciSnapshot(t, store, []string{"acme/jobfirst", "acme/runfirst", "acme/midnight"}, nil)
	run := ciRun{id: 5000, name: "ci", event: "pull_request", branch: "late", head: lateHead, pullRequest: 51, created: "10 10:00:00", ended: "10 10:12:00", conclusion: "failure"}
	jobs := []ciJob{
		{id: 50001, run: 5000, name: "ci-ok", head: lateHead, runner: "r1", queued: "10 10:00:05", started: "10 10:00:10", ended: "10 10:10:00", conclusion: "success"},
		{id: 50002, run: 5000, name: "build", head: lateHead, runner: "r2", queued: "10 10:00:05", started: "10 10:00:10", ended: "10 10:05:10", conclusion: "cancelled"},
		{id: 50003, run: 5000, name: "probe", head: lateHead, runner: "r3", queued: "10 10:00:05", started: "10 10:00:10", ended: "10 10:06:10", conclusion: "timed_out"},
	}
	sendRun := func(repository string) {
		completed := run.delivery(t, repository, "completed")
		insertBusIn(t, store, run.delivery(t, repository, "requested"), completed, completed)
		insertBusIn(t, store, run.delivery(t, repository, "in_progress"))
	}
	sendJobs := func(repository string) {
		insertBusIn(t, store, ciJobsCompleted(t, repository, jobs...)...)
		insertBusIn(t, store, append(ciJobsCompleted(t, repository, jobs...), jobs[0].delivery(t, repository, "queued"))...)
	}
	of := func(repository string) string { return repositoryCIArguments(repository, "10", "11") }
	jobRows := func(repository string) string {
		return "SELECT job_id, conclusion, runner_minutes, " + runColumns + " FROM events.repository_ci_jobs_public" + of(repository) + " ORDER BY job_id"
	}
	reworkRows := func(repository string) string {
		return "SELECT item, run_id, job_id, runner_minutes, ifNull(workflow, 'null'), ifNull(path, 'null'), ifNull(toString(pull_request), 'null') FROM events.repository_ci_rework_public" + of(repository) + " ORDER BY item, job_id"
	}
	coverage := func(repository string) string {
		return "SELECT hour, runs, completed_runs, jobless_runs, runs_all_jobs_ended, orphan_jobs FROM events.repository_ci_completeness_public" + of(repository) + " ORDER BY hour"
	}
	wait := func(repository string) string {
		return "SELECT head_sha, runs, state, ifNull(toString(wait_seconds), 'null') FROM events.repository_ci_waits_public" + repositoryCIHeadArguments(repository, "10", "11", "'ci-ok'")
	}

	sendJobs("acme/jobfirst")
	requireCIRules(t, store, telemetrytest.Reader,
		ciRule{"a job whose run has no row is one row with every column of the run null", jobRows("acme/jobfirst"),
			"50001\tsuccess\t10" + noRunColumns + "\n50002\tcancelled\t5" + noRunColumns + "\n50003\ttimed_out\t6" + noRunColumns, ""},
		ciRule{"the rework holds a job whose run has no row, and no item of the run", reworkRows("acme/jobfirst"),
			"cancelled job\t5000\t50002\t5\tnull\tnull\tnull\ntimed-out job\t5000\t50003\t6\tnull\tnull\tnull", ""})
	requireCIAnswer(t, store, "jobs whose run has no row make no run and no completed run", coverage("acme/jobfirst"), "2026-12-10 10:00:00\t0\t0\t0\t0\t3")
	requireCIAnswer(t, store, "jobs whose run has no row are no run of the repository", "SELECT count() FROM events.repository_ci_runs_public"+of("acme/jobfirst"), "0")
	requireCIAnswer(t, store, "jobs whose run has no row make no head's wait", wait("acme/jobfirst"), "")

	sendRun("acme/runfirst")
	requireCIAnswer(t, store, "a run before its jobs", coverage("acme/runfirst"), "2026-12-10 10:00:00\t1\t1\t1\t0\t0")
	sendJobs("acme/runfirst")
	sendRun("acme/jobfirst")
	for _, repository := range []string{"acme/jobfirst", "acme/runfirst"} {
		requireCIAnswer(t, store, repository+"'s jobs once their run is there", jobRows(repository),
			"50001\tsuccess\t10"+lateRun+"\n50002\tcancelled\t5"+lateRun+"\n50003\ttimed_out\t6"+lateRun)
		requireCIAnswer(t, store, repository+"'s rework once the run is there", reworkRows(repository),
			"cancelled job\t5000\t50002\t5\tci\t.github/workflows/ci.yml\t51\ntimed-out job\t5000\t50003\t6\tci\t.github/workflows/ci.yml\t51")
		requireCIAnswer(t, store, repository+"'s coverage once the run is there", coverage(repository), "2026-12-10 10:00:00\t1\t1\t0\t1\t0")
		requireCIAnswer(t, store, repository+"'s wait once the run is there", wait(repository), lateHead+"\t1\tmeasured\t600")
	}

	insertBusIn(t, store, append(ciRunsCompleted(t, "acme/midnight",
		ciRun{id: 5050, name: "ci", event: "push", branch: "main", head: otherHead, created: "09 23:59:50", ended: "10 00:06:00", conclusion: "success"}),
		ciJobsCompleted(t, "acme/midnight",
			ciJob{id: 50501, run: 5050, name: "build", head: otherHead, runner: "r4", queued: "10 00:00:05", started: "10 00:00:10", ended: "10 00:05:10", conclusion: "success"})...)...)
	held := func(since, until string) string {
		return "SELECT job_id, run_held FROM events.repository_ci_jobs_public" + repositoryCIArguments("acme/midnight", since, until)
	}
	requireCIAnswer(t, store, "a job queued the day after its run's creation, on the run's day", held("09", "10"), "50501\t1")
	requireCIAnswer(t, store, "that job on its own day", held("10", "11"), "")
	requireCIControl(t, store, telemetrytest.Reader, "a job of a held run taken for one whose run has no row", "repository_ci_jobs",
		"NOT IN (\n        SELECT run_id, run_attempt FROM events.ci_runs\n        WHERE ", "NOT IN (\n        SELECT run_id, run_attempt FROM events.ci_runs\n        WHERE run_attempt = 0 AND ",
		held("10", "11"), "50501\t0")
}

// acme/late holds attempt 1 of run 5000. Jobs reach it of attempt 2 and of run 5001 on the same head,
// and a job on that head reaches acme/twin, each with no row of its run.
func TestRepositoryCIJobTakesNoOtherRunsColumns(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	ciSnapshot(t, store, []string{"acme/late", "acme/twin"}, nil)
	insertBusIn(t, store, append(ciRunsCompleted(t, "acme/late",
		ciRun{id: 5000, name: "ci", event: "pull_request", branch: "late", head: lateHead, pullRequest: 51, created: "10 10:00:00", ended: "10 10:12:00", conclusion: "success"}),
		ciJobsCompleted(t, "acme/late",
			ciJob{id: 50001, run: 5000, name: "ci-ok", head: lateHead, runner: "r1", queued: "10 10:00:05", started: "10 10:00:10", ended: "10 10:10:00", conclusion: "success"},
			ciJob{id: 50011, run: 5000, attempt: 2, name: "ci-ok", head: lateHead, runner: "r2", queued: "10 11:00:05", started: "10 11:00:10", ended: "10 11:07:10", conclusion: "cancelled"})...)...)
	insertBusIn(t, store, ciJobsCompleted(t, "acme/twin",
		ciJob{id: 60001, run: 6000, name: "ci-ok", head: lateHead, runner: "r3", queued: "10 10:20:05", started: "10 10:20:10", ended: "10 10:30:10", conclusion: "cancelled"})...)
	late, twin := repositoryCIArguments("acme/late", "10", "11"), repositoryCIArguments("acme/twin", "10", "11")
	jobRows := func(arguments string) string {
		return "SELECT job_id, run_attempt, run_held, " + runColumns + " FROM events.repository_ci_jobs_public" + arguments + " ORDER BY job_id"
	}
	const secondAttempt = "50011\t2\t0" + noRunColumns
	requireCIAnswer(t, store, "a job of an attempt that has no row, beside attempt 1", jobRows(late), "50001\t1\t1"+lateRun+"\n"+secondAttempt)
	requireCIAnswer(t, store, "a job of another repository on the same head", jobRows(twin), "60001\t1\t0"+noRunColumns)
	rework := "SELECT item, run_attempt, job_id, ifNull(workflow, 'null') FROM events.repository_ci_rework"
	requireCIRules(t, store, telemetrytest.Admin,
		ciRule{"a job of an attempt that has no row is rework, and its attempt is no re-run", rework + late, "cancelled job\t2\t50011\tnull", ""},
		ciRule{"a job on another repository's head is its own repository's rework", rework + twin, "cancelled job\t1\t60001\tnull", ""})
	wait := "SELECT head_sha, runs, state, ifNull(toString(wait_seconds), 'null') FROM events.repository_ci_waits_public" + repositoryCIHeadArguments("acme/late", "10", "11", "'ci-ok', 'title'")
	const measured = lateHead + "\t1\tmeasured\t600"
	requireCIAnswer(t, store, "the wait of attempt 1, beside a second attempt and another repository's job on its head", wait, measured)
	requireCIAnswer(t, store, "the other repository has no head of its own", "SELECT count() FROM events.repository_ci_waits_public"+repositoryCIHeadArguments("acme/twin", "10", "11", "'ci-ok'"), "0")
	requireCIControl(t, store, telemetrytest.Reader, "a job joined to its run by the run alone", "repository_ci_jobs",
		"ON r.run_id = j.run_id AND r.run_attempt = j.run_attempt", "ON r.run_id = j.run_id",
		"SELECT ifNull(workflow, 'null') FROM events.repository_ci_jobs_public"+late+" WHERE job_id = 50011", "ci")
	requireCIControl(t, store, telemetrytest.Reader, "a head's jobs read from every repository", "repository_ci_heads",
		jobsOnHeads, "FROM events.ci_jobs_by_head\n            WHERE head_sha IN", wait, lateHead+"\t1\tnot measured\tnull")

	title := ciJob{id: 50101, run: 5001, name: "title", head: lateHead, runner: "r4", queued: "10 10:20:05", started: "10 10:20:10", ended: "10 10:20:35", conclusion: "success"}
	insertBusIn(t, store, ciJobsCompleted(t, "acme/late", title)...)
	seconds := "SELECT ifNull(toString(wait_seconds), 'null') FROM events.repository_ci_waits" + repositoryCIHeadArguments("acme/late", "10", "11", "'ci-ok', 'title'")
	requireCIRules(t, store, telemetrytest.Admin,
		ciRule{"a head's wait is not measured while a required check's job on it has no row of its run", seconds, "null", "600"})
	requireCIAnswer(t, store, "the head while a required check's job has no row of its run", wait, lateHead+"\t1\tnot measured\tnull")
	insertBusIn(t, store, ciRunsCompleted(t, "acme/late",
		ciRun{id: 5001, name: "title", event: "pull_request_target", branch: "late", head: lateHead, pullRequest: 51, created: "10 10:20:00", ended: "10 10:20:40", conclusion: "success"})...)
	requireCIAnswer(t, store, "the head once that run is there", wait, lateHead+"\t2\tmeasured\t1235")
}

func publicJobRows(arguments string) string {
	return "SELECT job_id, name, run_held, " + runColumns + " FROM events.repository_ci_jobs_public" + arguments + " ORDER BY job_id"
}

func publicCoverage(repository string) string {
	return "SELECT toHour(assumeNotNull(hour)), runs, jobless_runs, orphan_jobs, withheld_jobs FROM events.repository_ci_completeness_public" + repositoryCIArguments(repository, "10", "11") + " ORDER BY hour"
}

// A run of acme/secret, which a project not marked public names, holds a job that names the public
// acme/late, and a run of acme/late holds a job that names acme/secret. Two more jobs name no repository:
// when acme/secret's run of the one arrives no public count changes, and when acme/late's run of the other
// does, the counts of the other repositories leave that job.
func TestRepositoryCIMissingRunGivesNoReaderAJob(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	ciSnapshot(t, store, []string{"acme/late", "acme/twin"}, []string{"acme/secret"})
	insertBusIn(t, store, append(ciRunsCompleted(t, "acme/secret",
		ciRun{id: 5200, name: "hidden-deploy", event: "push", branch: "hidden", head: otherHead, created: "10 12:00:00", ended: "10 12:10:00", conclusion: "success"}),
		append(ciRunsCompleted(t, "acme/late",
			ciRun{id: 5300, name: "nightly", event: "push", branch: "main", head: otherHead, created: "10 13:00:00", ended: "10 13:10:00", conclusion: "success"}),
			append(ciJobsCompleted(t, "acme/late",
				ciJob{id: 52001, run: 5200, name: "deploy", head: otherHead, runner: "r1", queued: "10 12:00:05", started: "10 12:00:10", ended: "10 12:09:10", conclusion: "success"}),
				ciJobsCompleted(t, "acme/secret",
					ciJob{id: 53001, run: 5300, name: "hidden-job", head: otherHead, runner: "r2", queued: "10 13:00:05", started: "10 13:00:10", ended: "10 13:09:10", conclusion: "success"})...)...)...)...)
	late, secret := repositoryCIArguments("acme/late", "10", "11"), repositoryCIArguments("acme/secret", "10", "11")
	requireCIAnswer(t, store, "a job of a public repository whose run is a hidden one's, and none of the run's columns", publicJobRows(late), "52001\tdeploy\t0"+noRunColumns)
	requireCIAnswer(t, store, "the coverage of a public repository beside a hidden run and a hidden job", publicCoverage("acme/late"), "12\t0\t0\t1\t0\n13\t1\t1\t0\t0")
	for _, view := range []string{"jobs", "runs", "completeness", "rework", "runner_minutes"} {
		requireCIAnswer(t, store, "legion_reader's "+view+" of the hidden repository", "SELECT count() FROM events.repository_ci_"+view+"_public"+secret, "0")
	}
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT count() FROM events.repository_ci_jobs"+secret); got != "1" {
		t.Errorf("control: legion_dispatch_reader reads %s jobs of the hidden repository, want 1", got)
	}
	requireCIControl(t, store, telemetrytest.Reader, "a job's run looked for in every repository", "repository_ci_jobs",
		"    SELECT *, toUInt8(1) AS held\n    FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})\n",
		"    SELECT run_id, run_attempt, name AS workflow, path, event, event AS kind, toUInt64(0) AS pull_request, created_at, status, updated_at AS completed_at, toUInt8(0) AS edit_triggered, "+
			"toUInt8(1) AS held\n    FROM events.ci_runs FINAL\n",
		"SELECT ifNull(workflow, 'null') FROM events.repository_ci_jobs_public"+late+" WHERE job_id = 52001", "hidden-deploy")

	insertBusIn(t, store, ciJobsCompleted(t, "",
		ciJob{id: 54001, run: 5400, name: "unnamed-repository", head: otherHead, runner: "r3", queued: "10 14:00:05", started: "10 14:00:10", ended: "10 14:09:10", conclusion: "success"},
		ciJob{id: 54101, run: 5410, name: "unnamed-repository", head: otherHead, runner: "r3", queued: "10 16:00:05", started: "10 16:00:10", ended: "10 16:09:10", conclusion: "success"})...)
	const beforeTheirRuns, afterThePublicRun = "14\t0\t0\t0\t1\n16\t0\t0\t0\t1", "14\t0\t0\t0\t1"
	requireCIAnswer(t, store, "the coverage while no repository holds the runs of two jobs that name none", publicCoverage("acme/twin"), beforeTheirRuns)
	held := func(id int, created, ended string) ciRun {
		return ciRun{id: id, name: "held", event: "push", branch: "main", head: otherHead, created: created, ended: ended, conclusion: "success"}
	}
	insertBusIn(t, store, ciRunsCompleted(t, "acme/secret", held(5400, "10 15:00:00", "10 15:10:00"))...)
	requireCIAnswer(t, store, "that coverage once a hidden repository holds one of the runs", publicCoverage("acme/twin"), beforeTheirRuns)
	requireCIAnswer(t, store, "the coverage of a public repository with rows of its own then", publicCoverage("acme/late"), "12\t0\t0\t1\t0\n13\t1\t1\t0\t0\n"+beforeTheirRuns)
	if got := store.Query(t, telemetrytest.DispatchReader, "SELECT toHour(assumeNotNull(hour)), withheld_jobs FROM events.repository_ci_completeness"+secret+" WHERE withheld_jobs > 0 ORDER BY hour"); got != "15\t1\n16\t1" {
		t.Errorf("control: legion_dispatch_reader reads the withheld jobs of the hidden repository as %q, want one in the hour of its own run and one that no repository holds", got)
	}
	requireCIControl(t, store, telemetrytest.Reader, "a hidden repository's run looked for", "repository_ci_completeness",
		" AND repository NOT IN (SELECT repository FROM events.private_repositories)", "", publicCoverage("acme/twin"), "16\t0\t0\t0\t1")
	insertBusIn(t, store, ciRunsCompleted(t, "acme/late", held(5410, "10 17:00:00", "10 17:10:00"))...)
	requireCIAnswer(t, store, "that coverage once a public repository holds the other run", publicCoverage("acme/twin"), afterThePublicRun)
}

// A job on the 10th names no repository, and its run has no row, then one of the public acme/late: no view
// shows the job, and the coverage counts it. On the 11th neither a required check's job nor its run names
// one: no public view of jobs or of waits shows them.
func TestRepositoryCIShowsNoJobThatNamesNoRepository(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	ciSnapshot(t, store, []string{"acme/late", "acme/twin"}, nil)
	late, unnamed := repositoryCIArguments("acme/late", "10", "11"), repositoryCIArguments("", "10", "11")
	nameless := ciJob{id: 54001, run: 5400, name: "unnamed-repository", head: otherHead, runner: "r3", queued: "10 14:00:05", started: "10 14:00:10", ended: "10 14:09:10", conclusion: "success"}
	insertBusIn(t, store, append(ciJobsCompleted(t, "", nameless), ciJobsCompleted(t, "", nameless)...)...)
	requireNoNamelessJob := func(when string) {
		t.Helper()
		requireCIAnswer(t, store, when+", the repository's jobs", publicJobRows(late), "")
		for _, view := range []string{"jobs", "rework", "runner_minutes"} {
			requireCIAnswer(t, store, when+", the "+view+" of no repository", "SELECT count() FROM events.repository_ci_"+view+"_public"+unnamed, "0")
		}
	}
	requireNoNamelessJob("while the job's run has no row")
	requireCIAnswer(t, store, "the coverage while no repository holds the run of a job that names none", publicCoverage("acme/late"), "14\t0\t0\t0\t1")
	requireCIAnswer(t, store, "another repository's coverage meanwhile", publicCoverage("acme/twin"), "14\t0\t0\t0\t1")
	insertBusIn(t, store, ciRunsCompleted(t, "acme/late",
		ciRun{id: 5400, name: "nightly", event: "push", branch: "main", head: otherHead, created: "10 15:00:00", ended: "10 15:10:00", conclusion: "success"})...)
	requireNoNamelessJob("once the job's run is the public repository's")
	requireCIAnswer(t, store, "the coverage of the repository that holds the run", publicCoverage("acme/late"), "15\t1\t1\t0\t1")
	requireCIAnswer(t, store, "another repository's coverage then", publicCoverage("acme/twin"), "")
	requireCIControl(t, store, telemetrytest.Reader, "a job that names no repository read as one of a repository", "repository_ci_jobs", " AND repository != ''", "",
		"SELECT name FROM events.repository_ci_jobs_public"+unnamed, "unnamed-repository")

	const freshRows = "SELECT sum(row_count) FROM events.bus_freshness WHERE lane = 'ci'"
	fresh := count(t, store, freshRows)
	insertBusIn(t, store, append(ciJobsCompleted(t, "", ciJob{id: 55001, run: 5500, name: "ci-ok", head: lateHead, runner: "r4", step: "report",
		queued: "11 09:00:05", started: "11 09:00:10", ended: "11 09:10:00", conclusion: "success"}),
		ciRun{id: 5500, name: "ci", event: "pull_request", branch: "work", head: lateHead, pullRequest: 71, created: "11 09:00:00"}.delivery(t, "acme/twin", "requested"))...)
	if got := count(t, store, freshRows) - fresh; got != 1 {
		t.Errorf("events.bus_freshness counts %d more rows of the CI lane after a run of a public repository and a job that names none, want the run's alone", got)
	}
	for _, raw := range []struct{ view, rows string }{
		{"ci_jobs_public", "SELECT count() FROM events.ci_jobs_public WHERE job_id = 55001"},
		{"ci_job_steps_public", "SELECT count() FROM events.ci_job_steps_public WHERE job_id = 55001"},
	} {
		requireCIAnswer(t, store, raw.view+"'s rows of a job that names no repository", raw.rows, "0")
		requireCIControl(t, store, telemetrytest.Reader, "events."+raw.view+" with no rule on a job's name of a repository", raw.view, "    AND repository != ''\n", "", raw.rows, "1")
	}
	insertBusIn(t, store, ciRunsCompleted(t, "",
		ciRun{id: 5500, name: "ci", event: "pull_request", branch: "work", head: lateHead, pullRequest: 71, created: "11 09:00:00", ended: "11 09:10:05", conclusion: "success"})...)
	unnamedHeads := repositoryCIHeadArguments("", "11", "12", "'ci-ok'")
	waits := "SELECT (SELECT count() FROM events.repository_ci_waits_public" + unnamedHeads + "), (SELECT count() > 0 FROM events.repository_ci_wait_parts_public" + unnamedHeads + ")"
	requireCIAnswer(t, store, "the waits of no repository, whose run and required check are held", waits, "0\t0")
	requireCIControl(t, store, telemetrytest.Reader, "a head of no repository", "repository_ci_heads", "{repository:String} != '' AND ", "", waits, "1\t1")
}

// headRun is a pull request's run on the head named by headName, two characters repeated to a commit's 40.
func headRun(id int, name, headName, created, ended, conclusion string) ciRun {
	return ciRun{id: id, name: name, event: "pull_request", branch: headName, head: strings.Repeat(headName, 20), pullRequest: 70, created: created, ended: ended, conclusion: conclusion}
}

func headJob(id, run int, name, headName, queued, ended string) ciJob {
	return ciJob{id: id, run: run, name: name, head: strings.Repeat(headName, 20), runner: "r", queued: queued, started: queued, ended: ended, conclusion: "success"}
}

// The heads e1 to e5, e7 and e8 of acme/jobless each hold a run of ci.yml, whose ci-ok is a required
// check, with no job, and the heads e9 to ec one that holds a build and no ci-ok. The run on e0 holds a
// ci-ok, so the store knows what the file posts. The run on e6 is of a workflow file that posts no
// required check, so e6 is no head of the waits.
func TestRepositoryCICountsARunWithNoJobInItsHeadsWait(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/jobless"
	run, job := headRun, headJob
	insertBusIn(t, store, append(ciRunsCompleted(t, repository,
		run(7000, "ci", "e0", "10 09:00:00", "10 09:05:10", "success"),
		run(7001, "ci", "e1", "10 10:00:00", "10 10:00:30", "cancelled"),
		run(7002, "ci", "e2", "10 11:00:00", "10 11:00:09", "cancelled"), run(7003, "ci", "e2", "10 11:00:10", "10 11:10:05", "success"),
		run(7004, "ci", "e3", "10 12:00:00", "10 12:10:00", "success"), run(7005, "title", "e3", "10 12:00:00", "10 12:00:35", "success"),
		run(7006, "ci", "e4", "10 13:00:00", "10 13:00:20", "cancelled"), run(7007, "title", "e4", "10 13:00:00", "10 13:00:35", "success"),
		run(7009, "title", "e5", "10 14:00:00", "10 14:00:35", "success"),
		run(7010, "docs", "e6", "10 15:00:00", "10 15:00:20", "cancelled"),
		run(7011, "ci", "e7", "17 10:00:00", "17 10:00:30", "cancelled"),
		run(7012, "ci", "e8", "18 10:00:00", "18 10:00:30", "cancelled"),
		run(7014, "title", "e9", "10 16:00:00", "10 16:00:35", "success"),
		run(7015, "ci", "ea", "10 17:00:00", "10 17:05:00", "cancelled"), run(7016, "ci", "ea", "10 17:05:00", "10 17:15:05", "success"),
		run(7017, "ci", "eb", "10 18:00:00", "10 18:05:10", "success"),
		run(7018, "ci", "ec", "10 19:00:00", "10 19:05:00", "cancelled"), run(7019, "title", "ec", "10 19:00:00", "10 19:00:35", "success")),
		run(7008, "ci", "e5", "10 14:00:00", "", "").delivery(t, repository, "requested"),
		run(7013, "ci", "e9", "10 16:00:00", "", "").delivery(t, repository, "requested"),
		job(70131, 7013, "build", "e9", "10 16:00:05", "").delivery(t, repository, "in_progress"))...)
	insertBusIn(t, store, ciJobsCompleted(t, repository,
		job(70001, 7000, "ci-ok", "e0", "10 09:00:05", "10 09:05:00"),
		job(70031, 7003, "ci-ok", "e2", "10 11:00:15", "10 11:10:00"),
		job(70051, 7005, "title", "e3", "10 12:00:05", "10 12:00:30"),
		job(70071, 7007, "title", "e4", "10 13:00:05", "10 13:00:30"),
		job(70091, 7009, "title", "e5", "10 14:00:05", "10 14:00:30"),
		job(70141, 7014, "title", "e9", "10 16:00:05", "10 16:00:30"),
		job(70151, 7015, "build", "ea", "10 17:00:05", "10 17:04:50"),
		job(70161, 7016, "build", "ea", "10 17:05:05", "10 17:10:00"), job(70162, 7016, "ci-ok", "ea", "10 17:10:05", "10 17:15:00"),
		job(70171, 7017, "build", "eb", "10 18:00:05", "10 18:05:00"),
		job(70181, 7018, "build", "ec", "10 19:00:05", "10 19:04:50"), job(70191, 7019, "title", "ec", "10 19:00:05", "10 19:00:30"))...)

	const required = "'ci-ok', 'title', 'external'"
	waits := func(since, until string) string {
		return "events.repository_ci_waits" + repositoryCIHeadArguments(repository, since, until, required)
	}
	day := waits("10", "11")
	named := func(columns, view, order string) string {
		return "SELECT substring(head_sha, 1, 2), " + columns + " FROM " + view + " ORDER BY " + order
	}
	summary := "events.repository_ci_wait_summary" + repositoryCIHeadArguments(repository, "10", "11", required)
	requireCIRules(t, store, telemetrytest.Admin,
		// e1 holds one run and no job. e2 is waited for from its cancelled run, 10 seconds before the run
		// that posted the check. The jobs of e3's successful run are not held, e4's cancelled run has no
		// other run of its file, and e5's run has not completed, so what ended on them is not their wait.
		// GitHub queues ci-ok once build has ended: e9's build runs, so its head is open. ea is waited for
		// from its run cancelled during build. No run on eb and ec that posts ci-ok ended with one.
		ciRule{"a run whose file posts a check counts in its head's runs before the check has a job, and no wait stands for it", named("is_open, runs, job_count, ifNull(toString(wait_seconds), 'null')", day, "first_run_at"),
			"e0\t0\t1\t1\t300\ne1\t0\t1\t0\tnull\ne2\t0\t2\t1\t600\ne3\t0\t2\t1\tnull\ne4\t0\t2\t1\tnull\ne5\t1\t2\t1\tnull\n" +
				"e9\t1\t2\t1\tnull\nea\t0\t2\t2\t900\neb\t0\t1\t0\tnull\nec\t0\t2\t1\tnull",
			"e0\t0\t1\t1\t300\ne2\t0\t1\t1\t590\ne3\t0\t1\t1\t30\ne4\t0\t1\t1\t30\ne5\t0\t1\t1\t30\n" +
				"e9\t0\t1\t1\t30\nea\t0\t1\t2\t600\nec\t0\t1\t1\t30"},
		ciRule{"the summary's waits are the measured ones, and a kind with none reads not measured",
			"SELECT kind, state, waits, open, ifNull(toString(median_seconds), 'null'), ifNull(toString(max_seconds), 'null') FROM " + summary + " ORDER BY kind",
			"merge_group\tnot measured\t0\t0\tnull\tnull\npull_request\tmeasured\t3\t2\t600\t900", "merge_group\tmeasured\t0\t0\tnull\tnull\npull_request\tmeasured\t8\t0\t30\t600"})

	for _, answer := range []struct{ name, sql, want string }{
		{"what each head's wait is", named("state, jobless_runs, ifNull(toString(last_job_at), 'null'), checks['ci-ok'], checks['title'], checks['external']", day, "first_run_at"),
			"e0\tmeasured\t0\t2026-12-10 09:05:00.000\tmeasured\tnot measured\tnot measured\n" +
				"e1\tnot measured\t1\tnull\tnot measured\tnot measured\tnot measured\n" +
				"e2\tmeasured\t1\t2026-12-10 11:10:00.000\tmeasured\tnot measured\tnot measured\n" +
				"e3\tnot measured\t1\tnull\tnot measured\tmeasured\tnot measured\n" +
				"e4\tnot measured\t1\tnull\tnot measured\tmeasured\tnot measured\n" +
				"e5\topen\t1\tnull\topen\tmeasured\topen\n" +
				"e9\topen\t0\tnull\topen\tmeasured\topen\n" +
				"ea\tmeasured\t0\t2026-12-10 17:15:00.000\tmeasured\tnot measured\tnot measured\n" +
				"eb\tnot measured\t0\tnull\tnot measured\tnot measured\tnot measured\n" +
				"ec\tnot measured\t0\tnull\tnot measured\tmeasured\tnot measured"},
		{"the summary of the pull requests' waits", "SELECT not_measured, jobless_runs, checks['ci-ok'], checks['title'], checks['external'] FROM " + summary + " WHERE kind = 'pull_request'",
			"5\t5\tmeasured\tmeasured\topen"},
		{"the heads whose waits have parts", "SELECT DISTINCT substring(head_sha, 1, 2) AS head FROM events.repository_ci_wait_parts" + repositoryCIHeadArguments(repository, "10", "11", required) + " ORDER BY head", "e0\ne2\nea"},
		// e7 is 7 days after a run of ci.yml that held the check and e8 is 8 days after it.
		{"a run with no job 7 days after its file posted the check", named("runs, state", waits("17", "18"), "first_run_at"), "e7\t1\tnot measured"},
		{"a run with no job 8 days after its file posted the check", named("runs, state", waits("18", "19"), "first_run_at"), ""},
		{"the heads of a window that holds every day", named("runs", waits("09", "20"), "first_run_at"), "e0\t1\ne1\t1\ne2\t2\ne3\t2\ne4\t2\ne5\t2\ne9\t2\nea\t2\neb\t1\nec\t2\ne7\t1"},
	} {
		if got := store.Query(t, telemetrytest.Admin, answer.sql); got != answer.want {
			t.Errorf("%s:\n%s\nwant:\n%s", answer.name, got, answer.want)
		}
	}
	requireCIControl(t, store, telemetrytest.Admin, "a run with no job timed as a wait of its own", "repository_ci_heads",
		"NOT arrayExists(job -> job.8 = 1, jobs) OR unheld_job = 1 OR unended_jobs > 0 OR arrayExists(run -> arrayExists(", "arrayExists(run -> false AND arrayExists(",
		"SELECT state, toYear(assumeNotNull(last_job_at)) FROM "+day+" WHERE startsWith(head_sha, 'e1')", "measured\t1970")
	requireCIControl(t, store, telemetrytest.Admin, "a run with jobs known by its own check's job alone", "repository_ci_heads",
		"has_check = 1 OR notEmpty(lacking)", "if(j.has_job = 1, has_check = 1, notEmpty(lacking))",
		"SELECT groupArray((state, runs)) FROM (SELECT state, runs FROM "+day+" WHERE substring(head_sha, 1, 2) IN ('e9', 'ea') ORDER BY first_run_at)", "[('measured',1),('measured',1)]")
	requireCIControl(t, store, telemetrytest.Admin, "a run that ended with another job in place of its check's", "repository_ci_heads",
		"notEmpty(lacking) AND edit_triggered = 0", "has_job = 0 AND edit_triggered = 0",
		"SELECT state FROM "+day+" WHERE startsWith(head_sha, 'ec')", "measured")
	requireCIControl(t, store, telemetrytest.Admin, "a check that no job posts read as measured", "repository_ci_heads",
		"arrayExists(x -> x.4 = check AND x.8 = 1, jobs), 'measured'", "notEmpty(jobs), 'measured'",
		"SELECT checks['external'] FROM "+day+" WHERE startsWith(head_sha, 'e0')", "measured")

	// legion_dispatch_reader reads events.repository_ci_heads, so the type of its jobs stays as it was.
	heads := " FROM events.repository_ci_heads" + repositoryCIHeadArguments(repository, "10", "11", required)
	jobsType := "SELECT DISTINCT toTypeName(jobs)" + heads
	granted := store.Query(t, telemetrytest.DispatchReader, jobsType)
	withEarlierRepositoryCIViews(t, store, jobsType, func() {
		if got := store.Query(t, telemetrytest.DispatchReader, jobsType); got == "" || got != granted {
			t.Errorf("the type of a head's jobs is %q, and %q before this migration", granted, got)
		}
	})
	requireCIControl(t, store, telemetrytest.DispatchReader, "another field in each of a head's jobs", "repository_ci_heads",
		"steps_read, steps),", "steps_read, steps, ran),", "SELECT DISTINCT countSubstrings(toTypeName(jobs), 'UInt8')"+heads, "3")
}

// skipped is j as GitHub skips it: no runner takes it.
func skipped(j ciJob) ciJob {
	j.runner, j.conclusion = "", "skipped"
	return j
}

// requireHeadWaits fails unless each head of repository made on the days from since to until has the wait
// that want gives.
func requireHeadWaits(t *testing.T, store *telemetrytest.Store, repository, since, until, required, want string) {
	t.Helper()
	sql := "SELECT concat(substring(head_sha, 1, 2), if(kind = 'merge_group', ' merge group', '')), state, runs, job_count, toString(first_run_at, 'UTC'), ifNull(toString(wait_seconds), 'null'), arrayStringConcat(mapValues(checks), ', ') " +
		"FROM events.repository_ci_waits" + repositoryCIHeadArguments(repository, since, until, required) + " ORDER BY first_run_at, head_sha"
	if got := store.Query(t, telemetrytest.Admin, sql); got != want {
		t.Errorf("the waits of %s's heads:\n%s\nwant:\n%s", repository, got, want)
	}
}

// stopped is j as GitHub ends it with its run's cancellation once a runner has it.
func stopped(j ciJob) ciJob {
	j.conclusion = "cancelled"
	return j
}

// queued is r as the merge queue starts it on a merge group's commit.
func queued(r ciRun) ciRun {
	r.event, r.branch, r.pullRequest = "merge_group", queueBranch, 0
	return r
}

// provesARun is what a job must be for the head's wait to count from a run that lacks one of its required
// checks, with endsNoEarlier and runMadeLater the parts of it that place the job after that run. ownRun and
// ownSkip are what gives a run its check: a job of it that ran, or one that GitHub skipped in a run that
// completed and was not cancelled. checksOfTheHead are those of the head's runs of one file.
const (
	endsNoEarlier   = "ifNull(job.7 >= run.ended, false)"
	runMadeLater    = "arrayExists(x -> x.1 = job.1 AND x.2 > run.made, run_times)"
	placesTheJob    = endsNoEarlier + "\n                AND " + runMadeLater
	provesARun      = "job.3 = run.path AND job.4 = check AND job.8 = 1 AND " + placesTheJob
	ownRun          = "named_check = 1 AND (j.ran = 1 OR"
	ownSkip         = "r.status = 'completed' AND r.conclusion NOT IN ('', 'cancelled')"
	checksOfTheHead = "OVER (PARTITION BY r.kind, r.head_sha, r.path)"
)

// producersStore holds the runs and jobs of acme/producers.
//
// ci-ok is acme/producers' required check. old.yml posts it on the 10th. From the 11th new.yml posts it too,
// and old.yml's runs on f2 and f3 hold none: nothing in the store tells a check that moved to new.yml from
// one of old.yml's that was lost, so neither head has a measured wait. On f3 and on fa, a merge group, the
// file is all that says so: new.yml's run was made later, and its check ended after old.yml's run. Both files
// post it on f5, which waits for the later one. On f4 a run of new.yml completed 12 minutes after the one
// ci-ok that its file posted there, so a lost one could have ended later.
//
// On f1, f6, f7 and f8 a cancelled run holds no ci-ok that ran: none at all on f1, and on the others one that
// GitHub skipped. f1 and f8 hold a full run made before it, whose ci-ok says nothing of the cancelled run's,
// and f7 one made after it. A ci-ok that ran ends at its own end, however it ended: on f9 and in the second
// run on fc a runner had it when its run was cancelled, and in the second run on fd it ended before that. On
// fb the store holds its start and the end of its run alone. On fe ci-ok ended and the end of another job of
// the completed run is not held. On g0 a runner had that other job, and its end is held and its start is not:
// nothing shows that it ran to that end, and the wait does not end with ci-ok either. Nothing on fb, fe and
// g0 still runs, and ff's run does.
func producersStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = producers
	run, job := headRun, headJob
	unstarted := func(j ciJob) ciJob { j.started = ""; return j }
	insertBusIn(t, store, append(ciRunsCompleted(t, repository,
		run(8000, "old", "f0", "10 09:00:00", "10 09:05:05", "success"),
		run(8001, "old", "f1", "10 10:00:00", "10 10:10:05", "success"), run(8002, "old", "f1", "10 10:40:00", "10 10:45:00", "cancelled"),
		run(8003, "old", "f2", "11 09:00:00", "11 09:09:05", "success"), run(8004, "new", "f2", "11 09:00:00", "11 09:07:55", "success"),
		run(8005, "old", "f3", "11 10:00:00", "11 10:05:00", "cancelled"), run(8006, "new", "f3", "11 10:00:30", "11 10:07:55", "success"),
		run(8007, "new", "f4", "11 11:00:00", "11 11:20:00", "success"), run(8008, "new", "f4", "11 11:01:00", "11 11:08:00", "success"),
		run(8009, "old", "f5", "11 12:00:00", "11 12:12:05", "success"), run(8010, "new", "f5", "11 12:00:00", "11 12:07:55", "success"),
		run(8011, "old", "f6", "11 13:00:00", "11 13:05:00", "cancelled"),
		run(8012, "old", "f7", "11 14:00:00", "11 14:05:00", "cancelled"), run(8013, "old", "f7", "11 14:05:00", "11 14:15:05", "success"),
		run(8014, "old", "f8", "11 15:00:00", "11 15:10:05", "success"), run(8015, "old", "f8", "11 15:40:00", "11 15:45:00", "cancelled"),
		run(8016, "old", "f9", "11 16:00:00", "11 16:05:00", "cancelled"),
		queued(run(8017, "old", "fa", "11 17:00:00", "11 17:05:00", "success")), queued(run(8018, "new", "fa", "11 17:00:30", "11 17:07:55", "success")),
		run(8019, "old", "fb", "11 18:00:00", "11 18:05:00", "cancelled"),
		run(8020, "old", "fc", "11 19:00:00", "11 19:05:00", "cancelled"), run(8021, "old", "fc", "11 19:05:00", "11 19:12:00", "cancelled"),
		run(8022, "old", "fd", "11 20:00:00", "11 20:10:05", "success"), run(8023, "old", "fd", "11 20:40:00", "11 20:45:00", "cancelled"),
		run(8024, "old", "fe", "11 21:00:00", "11 21:06:00", "success"), run(8026, "old", "g0", "11 23:00:00", "11 23:20:05", "success")),
		ciJobsCompleted(t, repository,
			job(80001, 8000, "ci-ok", "f0", "10 09:00:05", "10 09:05:00"),
			job(80011, 8001, "build", "f1", "10 10:00:05", "10 10:05:00"), job(80012, 8001, "ci-ok", "f1", "10 10:05:05", "10 10:10:00"),
			job(80021, 8002, "build", "f1", "10 10:40:05", "10 10:44:50"),
			job(80031, 8003, "other", "f2", "11 09:00:05", "11 09:09:00"), job(80041, 8004, "ci-ok", "f2", "11 09:00:05", "11 09:07:50"),
			job(80051, 8005, "other", "f3", "11 10:00:05", "11 10:04:50"), job(80061, 8006, "ci-ok", "f3", "11 10:00:35", "11 10:07:50"),
			job(80071, 8007, "build", "f4", "11 11:00:05", "11 11:05:00"), job(80081, 8008, "ci-ok", "f4", "11 11:01:05", "11 11:07:50"),
			job(80091, 8009, "ci-ok", "f5", "11 12:00:05", "11 12:12:00"), job(80101, 8010, "ci-ok", "f5", "11 12:00:05", "11 12:07:50"),
			job(80111, 8011, "build", "f6", "11 13:00:05", "11 13:04:50"), skipped(job(80112, 8011, "ci-ok", "f6", "11 13:05:00", "11 13:05:00")),
			job(80121, 8012, "build", "f7", "11 14:00:05", "11 14:04:50"), skipped(job(80122, 8012, "ci-ok", "f7", "11 14:05:00", "11 14:05:00")),
			job(80131, 8013, "ci-ok", "f7", "11 14:05:05", "11 14:15:00"),
			job(80141, 8014, "ci-ok", "f8", "11 15:00:05", "11 15:10:00"),
			job(80151, 8015, "build", "f8", "11 15:40:05", "11 15:44:50"), skipped(job(80152, 8015, "ci-ok", "f8", "11 15:45:00", "11 15:45:00")),
			stopped(job(80161, 8016, "ci-ok", "f9", "11 16:00:05", "11 16:04:55")),
			job(80171, 8017, "other", "fa", "11 17:00:05", "11 17:04:50"), job(80181, 8018, "ci-ok", "fa", "11 17:00:35", "11 17:07:50"),
			job(80201, 8020, "build", "fc", "11 19:00:05", "11 19:04:50"), stopped(job(80211, 8021, "ci-ok", "fc", "11 19:05:05", "11 19:11:55")),
			job(80221, 8022, "ci-ok", "fd", "11 20:00:05", "11 20:10:00"), job(80231, 8023, "ci-ok", "fd", "11 20:40:05", "11 20:43:00"),
			job(80241, 8024, "ci-ok", "fe", "11 21:00:05", "11 21:05:00"),
			job(80261, 8026, "ci-ok", "g0", "11 23:00:05", "11 23:05:00"), unstarted(job(80262, 8026, "report", "g0", "11 23:05:05", "11 23:20:00")))...)...)
	insertBusIn(t, store, job(80191, 8019, "ci-ok", "fb", "11 18:00:05", "").delivery(t, repository, "in_progress"),
		job(80242, 8024, "report", "fe", "11 21:05:05", "").delivery(t, repository, "in_progress"),
		run(8025, "old", "ff", "11 22:00:00", "", "").delivery(t, repository, "requested"),
		job(80251, 8025, "ci-ok", "ff", "11 22:00:05", "").delivery(t, repository, "in_progress"))
	return store
}

const producers = "acme/producers"

func producersArguments() string { return repositoryCIHeadArguments(producers, "10", "12", "'ci-ok'") }

func producersParts(heads string) string {
	return "SELECT substring(head_sha, 1, 2) AS head, part, job, seconds FROM events.repository_ci_wait_parts" + producersArguments() + " WHERE head IN (" + heads + ") ORDER BY head, part_index"
}

func producersWaits(column, heads string) string {
	return "SELECT " + column + " FROM events.repository_ci_waits" + producersArguments() + " WHERE substring(head_sha, 1, 2) IN (" + heads + ") ORDER BY first_run_at"
}

// The wait of each head of producersStore, and why a run without its check ends none.
func TestRepositoryCIRunWithoutItsCheckEndsNoWait(t *testing.T) {
	store := producersStore(t)
	requireHeadWaits(t, store, producers, "10", "12", "'ci-ok'", "f0\tmeasured\t1\t1\t2026-12-10 09:00:00.000\t300\tmeasured\n"+
		"f1\tnot measured\t2\t2\t2026-12-10 10:00:00.000\tnull\tmeasured\n"+
		"f2\tnot measured\t2\t1\t2026-12-11 09:00:00.000\tnull\tmeasured\n"+
		"f3\tnot measured\t2\t1\t2026-12-11 10:00:00.000\tnull\tmeasured\n"+
		"f4\tnot measured\t2\t1\t2026-12-11 11:00:00.000\tnull\tmeasured\n"+
		"f5\tmeasured\t2\t2\t2026-12-11 12:00:00.000\t720\tmeasured\n"+
		"f6\tnot measured\t1\t0\t2026-12-11 13:00:00.000\tnull\tnot measured\n"+
		"f7\tmeasured\t2\t1\t2026-12-11 14:00:00.000\t900\tmeasured\n"+
		"f8\tnot measured\t2\t1\t2026-12-11 15:00:00.000\tnull\tmeasured\n"+
		"f9\tmeasured\t1\t1\t2026-12-11 16:00:00.000\t295\tmeasured\n"+
		"fa merge group\tnot measured\t2\t1\t2026-12-11 17:00:00.000\tnull\tmeasured\n"+
		"fb\tnot measured\t1\t0\t2026-12-11 18:00:00.000\tnull\tnot measured\n"+
		"fc\tmeasured\t2\t1\t2026-12-11 19:00:00.000\t715\tmeasured\n"+
		"fd\tmeasured\t2\t2\t2026-12-11 20:00:00.000\t2580\tmeasured\n"+
		"fe\tnot measured\t1\t1\t2026-12-11 21:00:00.000\tnull\tmeasured\n"+
		"ff\topen\t1\t0\t2026-12-11 22:00:00.000\tnull\topen\n"+
		"g0\tnot measured\t1\t2\t2026-12-11 23:00:00.000\tnull\tmeasured")
	const wantParts = "f7\tlater run\t\t300\nf7\trun queue\t\t5\nf7\trunner wait\tci-ok\t0\nf7\toutside steps\tci-ok\t595\n" +
		"fc\tlater run\t\t300\nfc\trun queue\t\t5\nfc\trunner wait\tci-ok\t0\nfc\toutside steps\tci-ok\t410"
	if got := store.Query(t, telemetrytest.Admin, producersParts("'f1', 'f7', 'fc'")); got != wantParts {
		t.Errorf("the critical paths of f1, f7 and fc:\n%s\nwant none of f1, and no job of the first run on the others:\n%s", got, wantParts)
	}
	requireCIControl(t, store, telemetrytest.Admin, "a job of a run that lacks its check counted with the others", "repository_ci_heads",
		"has_check = 1 AND status = 'completed'", "has_job = 1 AND status = 'completed'", producersWaits("job_count", "'f1', 'f7'"), "3\n3")
	requireCIControl(t, store, telemetrytest.Admin, "a file's check read from another file's", "repository_ci_heads",
		"job.3 = run.path AND ", "", producersWaits("wait_seconds", "'f3', 'fa'"), "470\n470")
	requireCIControl(t, store, telemetrytest.Admin, "a file's check read from any job of its name", "repository_ci_heads",
		provesARun, "job.4 = check", producersWaits("wait_seconds", "'f2'"), "470")
	requireCIControl(t, store, telemetrytest.Admin, "a completed run's check read from one that ended before the run", "repository_ci_heads",
		endsNoEarlier, "true", producersWaits("wait_seconds", "'f4'"), "470")
	requireCIControl(t, store, telemetrytest.Admin, "a run cancelled after the check excused by it", "repository_ci_heads",
		placesTheJob, "true", producersWaits("wait_seconds", "'f1', 'f8'"), "600\n600")
	requireCIControl(t, store, telemetrytest.Admin, "a check that GitHub skipped in a cancelled run taken for the run's own", "repository_ci_heads",
		ownSkip, "true", producersWaits("wait_seconds", "'f6', 'f8'"), "290\n2690")
}

// The wait of a head of producersStore ends when a job of its check that ran does, and not with that job's run.
func TestRepositoryCIWaitEndsWithAJobOfItsCheckAndNotItsRun(t *testing.T) {
	store := producersStore(t)
	requireCIControl(t, store, telemetrytest.Admin, "a check that was cancelled while it ran taken for one its run lacks", "repository_ci_heads",
		ownRun, "named_check = 1 AND ((j.ran = 1 AND j.conclusion != 'cancelled') OR", producersWaits("state", "'f9', 'fc'"), "not measured\nnot measured")
	requireCIControl(t, store, telemetrytest.Admin, "a cancelled run taken to lack a check that ended in it", "repository_ci_heads",
		ownRun, "named_check = 1 AND ((j.ran = 1 AND r.conclusion != 'cancelled') OR", producersWaits("state", "'f9', 'fd'"), "not measured\nnot measured")
	requireCIControlOf(t, store, telemetrytest.Admin, "a cancelled run's end taken for its job's", "repository_ci_heads", []string{
		"j.ran", "(j.ran = 1 OR ifNull(j.started_at < r.completed_at, false))",
		"j.status AS status", "if(j.has_job = 1, r.status, j.status) AS status",
		"j.completed_at AS completed_at", "ifNull(j.completed_at, r.completed_at) AS completed_at"}, producersWaits("wait_seconds", "'fb'"), "300")
	requireCIControl(t, store, telemetrytest.Admin, "a job of a completed run left out for want of its end", "repository_ci_heads",
		" OR unended_jobs > 0", "", producersWaits("wait_seconds", "'fe'"), "300")
	requireCIControl(t, store, telemetrytest.Admin, "a job that a runner had left out for want of its start", "repository_ci_heads",
		" OR (runner_name != '' AND ran = 0)", "", producersWaits("state, wait_seconds", "'g0'"), "measured\t300")
}

// A head of producersStore that has no measured wait is in no figure, no critical path and no rank of the waits.
func TestRepositoryCIHeadWithNoMeasuredWaitIsInNoFigure(t *testing.T) {
	store := producersStore(t)
	// A head whose runs all completed and whose end is not held waits for nothing, and is in no figure of the
	// measured waits. One with a run still to complete is open.
	requireCIRules(t, store, telemetrytest.Admin,
		ciRule{"a head is open only while one of its runs has not completed",
			"SELECT substring(head_sha, 1, 2) AS head, is_open, ifNull(toString(wait_seconds), 'null') FROM events.repository_ci_waits" + producersArguments() + " WHERE head IN ('fb', 'fe', 'ff') ORDER BY head",
			"fb\t0\tnull\nfe\t0\tnull\nff\t1\tnull", "fb\t1\tnull\nfe\t1\tnull\nff\t1\tnull"})
	summary := " FROM events.repository_ci_wait_summary" + producersArguments()
	figures := "SELECT kind, state, waits, open, not_measured, ifNull(toString(median_seconds), 'null'), ifNull(toString(p90_seconds), 'null'), ifNull(toString(max_seconds), 'null')" + summary + " ORDER BY kind"
	const wantFigures = "merge_group\tnot measured\t0\t0\t1\tnull\tnull\tnull\npull_request\tmeasured\t6\t1\t9\t715\t2580\t2580"
	if got := store.Query(t, telemetrytest.Admin, figures); got != wantFigures {
		t.Errorf("the summary of the waits:\n%s\nwant:\n%s", got, wantFigures)
	}
	if got := store.Query(t, telemetrytest.Admin, producersParts("'fb', 'fe', 'ff', 'g0'")); got != "" {
		t.Errorf("the parts of heads with no measured wait:\n%s\nwant none", got)
	}
	requireCIControl(t, store, telemetrytest.Admin, "a head that waits for nothing summed as a measured wait", "repository_ci_wait_summary",
		"state = 'measured')) AS waits", "is_open = 0)) AS waits", "SELECT waits"+summary+" WHERE kind = 'pull_request'", "15")
	requireCIControl(t, store, telemetrytest.Admin, "a head that waits for nothing split into parts", "repository_ci_wait_parts",
		"WHERE state = 'measured'", "WHERE is_open = 0", "SELECT DISTINCT substring(head_sha, 1, 2) AS head FROM events.repository_ci_wait_parts"+producersArguments()+" WHERE head IN ('fe', 'ff')", "fe")
	// fd's wait is the one at the 90th percentile. Each wait that is not measured, read as one, would move the
	// percentile down to f7's.
	slowest := "SELECT part, mean_minutes, heads FROM events.repository_ci_wait_part_ranks" + producersArguments() + " WHERE kind = 'pull_request' AND rank = 1"
	if got, want := store.Query(t, telemetrytest.Admin, slowest), "later run\t40\t1"; got != want {
		t.Errorf("the first of the ranked parts: %q, want fd's %q", got, want)
	}
	requireCIControl(t, store, telemetrytest.Admin, "a head that waits for nothing ranked with the measured waits", "repository_ci_wait_part_ranks",
		"WHERE state = 'measured'", "WHERE is_open = 0", slowest, "later run\t22.5\t2")
}

// ci.yml posts both of acme/twochecks' required checks, ci-ok and lint-ok, on h0. A run cancelled during
// build starts the waits of h1 and h2, and the full run after it posts both checks on h1 and ci-ok alone on
// h2: ci-ok says whose run was cancelled, and does not stand for lint-ok. ha is a merge group with h2's
// rows. h3 holds one run, with ci-ok alone. On h4 the cancelled run follows the full one. On h5 and h6 the
// first run completed with neither check, and the later run posts ci-ok alone on h5 and both on h6. On h7
// lint-ok ended and ci-ok was cancelled in the queue with its run. On hb the run after the cancelled one
// skipped lint-ok, so that its own ci-ok is the only job that ran after it.
//
// late.yml posts ci-ok alone on h8, and an hour later it posts lint-ok too, on h9: a check first posted on
// another head after h8's run is none of that run's. hc's run was made in the same second as h9's, and no row
// says which was first, so it is held to lint-ok.
func TestRepositoryCICheckStandsForNoOtherCheck(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/twochecks"
	run, job := headRun, headJob
	insertBusIn(t, store, append(ciRunsCompleted(t, repository,
		run(8100, "ci", "h0", "10 09:00:00", "10 09:10:05", "success"),
		run(8101, "ci", "h1", "10 10:00:00", "10 10:05:00", "cancelled"), run(8102, "ci", "h1", "10 10:05:00", "10 10:15:05", "success"),
		run(8103, "ci", "h2", "10 11:00:00", "10 11:05:00", "cancelled"), run(8104, "ci", "h2", "10 11:05:00", "10 11:15:05", "success"),
		run(8105, "ci", "h3", "10 12:00:00", "10 12:10:05", "success"),
		run(8106, "ci", "h4", "10 13:00:00", "10 13:10:05", "success"), run(8107, "ci", "h4", "10 13:40:00", "10 13:45:00", "cancelled"),
		run(8108, "ci", "h5", "10 14:00:00", "10 14:05:00", "success"), run(8109, "ci", "h5", "10 14:10:00", "10 14:20:05", "success"),
		run(8110, "ci", "h6", "10 15:00:00", "10 15:05:00", "success"), run(8111, "ci", "h6", "10 15:10:00", "10 15:20:05", "success"),
		run(8112, "ci", "h7", "10 16:00:00", "10 16:05:00", "cancelled"),
		run(8113, "late", "h8", "10 17:00:00", "10 17:10:05", "success"), run(8114, "late", "h9", "10 18:00:00", "10 18:10:05", "success"),
		run(8119, "late", "hc", "10 18:00:00", "10 18:10:05", "success"),
		queued(run(8115, "ci", "ha", "10 19:00:00", "10 19:05:00", "cancelled")), queued(run(8116, "ci", "ha", "10 19:05:00", "10 19:15:05", "success")),
		run(8117, "ci", "hb", "10 20:00:00", "10 20:05:00", "cancelled"), run(8118, "ci", "hb", "10 20:05:00", "10 20:15:05", "success")),
		ciJobsCompleted(t, repository,
			job(81001, 8100, "lint-ok", "h0", "10 09:00:05", "10 09:02:00"), job(81002, 8100, "ci-ok", "h0", "10 09:05:05", "10 09:10:00"),
			job(81011, 8101, "build", "h1", "10 10:00:05", "10 10:04:50"),
			job(81021, 8102, "lint-ok", "h1", "10 10:05:05", "10 10:07:00"), job(81022, 8102, "ci-ok", "h1", "10 10:10:05", "10 10:15:00"),
			job(81031, 8103, "build", "h2", "10 11:00:05", "10 11:04:50"), job(81041, 8104, "ci-ok", "h2", "10 11:10:05", "10 11:15:00"),
			job(81051, 8105, "ci-ok", "h3", "10 12:05:05", "10 12:10:00"),
			job(81061, 8106, "lint-ok", "h4", "10 13:00:05", "10 13:02:00"), job(81062, 8106, "ci-ok", "h4", "10 13:05:05", "10 13:10:00"),
			job(81071, 8107, "build", "h4", "10 13:40:05", "10 13:44:50"),
			job(81081, 8108, "build", "h5", "10 14:00:05", "10 14:04:50"), job(81091, 8109, "ci-ok", "h5", "10 14:15:05", "10 14:20:00"),
			job(81101, 8110, "build", "h6", "10 15:00:05", "10 15:04:50"),
			job(81111, 8111, "lint-ok", "h6", "10 15:10:05", "10 15:12:00"), job(81112, 8111, "ci-ok", "h6", "10 15:15:05", "10 15:20:00"),
			job(81121, 8112, "lint-ok", "h7", "10 16:00:05", "10 16:02:00"), stopped(skipped(job(81122, 8112, "ci-ok", "h7", "10 16:02:05", "10 16:05:00"))),
			job(81131, 8113, "ci-ok", "h8", "10 17:05:05", "10 17:10:00"),
			job(81141, 8114, "lint-ok", "h9", "10 18:00:05", "10 18:02:00"), job(81142, 8114, "ci-ok", "h9", "10 18:05:05", "10 18:10:00"),
			job(81191, 8119, "ci-ok", "hc", "10 18:05:05", "10 18:10:00"),
			job(81151, 8115, "build", "ha", "10 19:00:05", "10 19:04:50"), job(81161, 8116, "ci-ok", "ha", "10 19:10:05", "10 19:15:00"),
			job(81171, 8117, "build", "hb", "10 20:00:05", "10 20:04:50"),
			skipped(job(81181, 8118, "lint-ok", "hb", "10 20:05:05", "10 20:05:05")), job(81182, 8118, "ci-ok", "hb", "10 20:10:05", "10 20:15:00"))...)...)

	requireHeadWaits(t, store, repository, "10", "11", "'ci-ok', 'lint-ok'", "h0\tmeasured\t1\t2\t2026-12-10 09:00:00.000\t600\tmeasured, measured\n"+
		"h1\tmeasured\t2\t2\t2026-12-10 10:00:00.000\t900\tmeasured, measured\n"+
		"h2\tnot measured\t2\t1\t2026-12-10 11:00:00.000\tnull\tmeasured, not measured\n"+
		"h3\tnot measured\t1\t1\t2026-12-10 12:00:00.000\tnull\tmeasured, not measured\n"+
		"h4\tnot measured\t2\t2\t2026-12-10 13:00:00.000\tnull\tmeasured, measured\n"+
		"h5\tnot measured\t2\t1\t2026-12-10 14:00:00.000\tnull\tmeasured, not measured\n"+
		"h6\tmeasured\t2\t2\t2026-12-10 15:00:00.000\t1200\tmeasured, measured\n"+
		"h7\tnot measured\t1\t2\t2026-12-10 16:00:00.000\tnull\tnot measured, measured\n"+
		"h8\tmeasured\t1\t1\t2026-12-10 17:00:00.000\t600\tmeasured, not measured\n"+
		"h9\tmeasured\t1\t2\t2026-12-10 18:00:00.000\t600\tmeasured, measured\n"+
		"hc\tnot measured\t1\t1\t2026-12-10 18:00:00.000\tnull\tmeasured, not measured\n"+
		"ha merge group\tnot measured\t2\t1\t2026-12-10 19:00:00.000\tnull\tmeasured, not measured\n"+
		"hb\tnot measured\t2\t2\t2026-12-10 20:00:00.000\tnull\tmeasured, not measured")
	waits := func(heads string) string {
		return "SELECT ifNull(toString(wait_seconds), state) FROM events.repository_ci_waits" + repositoryCIHeadArguments(repository, "10", "11", "'ci-ok', 'lint-ok'") +
			" WHERE substring(head_sha, 1, 2) IN (" + heads + ") ORDER BY first_run_at"
	}
	requireCIControl(t, store, telemetrytest.Admin, "one check of a file read for each that it posts", "repository_ci_heads",
		provesARun, "job.3 = run.path", waits("'h2', 'h3', 'h5', 'ha'"), "900\n600\n1200\n900")
	requireCIControl(t, store, telemetrytest.Admin, "a check read from another of its file", "repository_ci_heads",
		"job.4 = check AND ", "", waits("'hb'"), "900")
	requireCIControl(t, store, telemetrytest.Admin, "a run cancelled after its head's full run excused by it", "repository_ci_heads",
		placesTheJob, "true", waits("'h4'"), "600")
	requireCIControl(t, store, telemetrytest.Admin, "a run held to a check that its file first posted later that day", "repository_ci_heads",
		"x.3 <= run_created_at", "x.1 <= toDate(run_created_at)", waits("'h8'"), "not measured")
	requireCIControl(t, store, telemetrytest.Admin, "a check that its file posted in the same second on another head left out", "repository_ci_heads",
		"x.3 <= run_created_at", "x.3 < run_created_at", waits("'hc'"), "600")
	requireCIControl(t, store, telemetrytest.Admin, "a run held to a check that its file posted later on another head", "repository_ci_heads",
		checksOfTheHead, "OVER (PARTITION BY r.path)", waits("'h8'"), "not measured")
}

// ci.yml posts acme/drafts' required check, ci, as d0 shows. The first run on each other head but d7 is a
// draft's: GitHub skips its job, whose name is then not ci. d1 is marked ready an hour later on the same
// commit, and the second run posts ci: the head has waited since the draft's run. The others hold no proof of
// a wait: d2 is a draft still; d3's ci has not ended; d4 has d1's rows, and one more ci whose run no row
// holds; other.yml posts d5's; and d6's was skipped, as was d7's after a cancelled run.
//
// A skipped ci accounts for it in its own run alone, where that run completed, and gives no time. So d8 waits
// to the end of its build, d9's run has no job that ran, and on da the ready run's build does not say when
// the draft's ci could have ended.
//
// No run of ci.yml or other.yml is made in the 10 days before db and dc, whose runs lie on both sides of a
// midnight: db is marked ready an hour after its draft's run, and dc is a merge group whose first run was
// cancelled. The later run on the head says what the first one lacks.
func TestRepositoryCIDraftMarkedReadyWaitsFromItsFirstRun(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/drafts"
	run, job := headRun, headJob
	insertBusIn(t, store, append(ciRunsCompleted(t, repository,
		run(8200, "ci", "d0", "10 08:00:00", "10 08:05:05", "success"),
		run(8201, "ci", "d1", "10 09:00:00", "10 09:00:05", "skipped"), run(8202, "ci", "d1", "10 10:00:00", "10 10:10:05", "success"),
		run(8203, "ci", "d2", "10 11:00:00", "10 11:00:05", "skipped"),
		run(8204, "ci", "d3", "10 12:00:00", "10 12:00:05", "skipped"),
		run(8206, "ci", "d4", "10 14:00:00", "10 14:00:05", "skipped"), run(8222, "ci", "d4", "10 15:00:00", "10 15:10:05", "success"),
		run(8208, "ci", "d5", "10 16:00:00", "10 16:00:05", "skipped"), run(8209, "other", "d5", "10 17:00:00", "10 17:10:05", "success"),
		run(8210, "ci", "d6", "10 18:00:00", "10 18:00:05", "skipped"), run(8211, "ci", "d6", "10 19:00:00", "10 19:00:10", "skipped"),
		run(8212, "ci", "d7", "10 20:00:00", "10 20:05:00", "cancelled"), run(8213, "ci", "d7", "10 20:05:00", "10 20:05:10", "skipped"),
		run(8214, "ci", "d8", "10 21:00:00", "10 21:05:10", "success"), run(8215, "ci", "d9", "10 22:00:00", "10 22:00:10", "skipped"),
		run(8216, "ci", "da", "10 22:30:00", "10 22:30:05", "skipped"), run(8217, "ci", "da", "10 23:30:00", "10 23:35:10", "success"),
		run(8218, "ci", "db", "20 23:30:00", "20 23:30:05", "skipped"), run(8219, "ci", "db", "21 00:30:00", "21 00:40:05", "success"),
		queued(run(8220, "other", "dc", "22 23:50:00", "22 23:55:00", "cancelled")), queued(run(8221, "other", "dc", "23 00:00:00", "23 00:10:05", "success"))),
		run(8205, "ci", "d3", "10 13:00:00", "", "").delivery(t, repository, "requested"),
		job(82051, 8205, "ci", "d3", "10 13:00:05", "").delivery(t, repository, "in_progress"))...)
	insertBusIn(t, store, ciJobsCompleted(t, repository,
		job(82001, 8200, "ci", "d0", "10 08:00:05", "10 08:05:00"),
		skipped(job(82011, 8201, "ci (not run)", "d1", "10 09:00:05", "10 09:00:05")), job(82021, 8202, "ci", "d1", "10 10:00:05", "10 10:10:00"),
		skipped(job(82031, 8203, "ci (not run)", "d2", "10 11:00:05", "10 11:00:05")),
		skipped(job(82041, 8204, "ci (not run)", "d3", "10 12:00:05", "10 12:00:05")),
		skipped(job(82061, 8206, "ci (not run)", "d4", "10 14:00:05", "10 14:00:05")), job(82221, 8222, "ci", "d4", "10 15:00:05", "10 15:10:00"),
		job(82071, 8207, "ci", "d4", "10 15:30:05", "10 15:40:00"),
		skipped(job(82081, 8208, "ci (not run)", "d5", "10 16:00:05", "10 16:00:05")), job(82091, 8209, "ci", "d5", "10 17:00:05", "10 17:10:00"),
		skipped(job(82101, 8210, "ci (not run)", "d6", "10 18:00:05", "10 18:00:05")), skipped(job(82111, 8211, "ci", "d6", "10 19:00:05", "10 19:00:05")),
		job(82121, 8212, "build", "d7", "10 20:00:05", "10 20:04:50"), skipped(job(82131, 8213, "ci", "d7", "10 20:05:05", "10 20:05:05")),
		job(82141, 8214, "build", "d8", "10 21:00:05", "10 21:05:00"), skipped(job(82142, 8214, "ci", "d8", "10 21:05:05", "10 21:05:05")),
		skipped(job(82151, 8215, "ci", "d9", "10 22:00:05", "10 22:00:05")),
		skipped(job(82161, 8216, "ci (not run)", "da", "10 22:30:05", "10 22:30:05")),
		job(82171, 8217, "build", "da", "10 23:30:05", "10 23:35:00"), skipped(job(82172, 8217, "ci", "da", "10 23:35:05", "10 23:35:05")),
		skipped(job(82181, 8218, "ci (not run)", "db", "20 23:30:05", "20 23:30:05")), job(82191, 8219, "ci", "db", "21 00:30:05", "21 00:40:00"),
		job(82201, 8220, "build", "dc", "22 23:50:05", "22 23:54:50"), job(82211, 8221, "ci", "dc", "23 00:00:05", "23 00:10:00"))...)

	requireHeadWaits(t, store, repository, "10", "11", "'ci'", "d0\tmeasured\t1\t1\t2026-12-10 08:00:00.000\t300\tmeasured\n"+
		"d1\tmeasured\t2\t1\t2026-12-10 09:00:00.000\t4200\tmeasured\n"+
		"d2\tnot measured\t1\t0\t2026-12-10 11:00:00.000\tnull\tnot measured\n"+
		"d3\topen\t2\t0\t2026-12-10 12:00:00.000\tnull\topen\n"+
		"d4\tnot measured\t2\t1\t2026-12-10 14:00:00.000\tnull\tmeasured\n"+
		"d5\tnot measured\t2\t1\t2026-12-10 16:00:00.000\tnull\tmeasured\n"+
		"d6\tnot measured\t2\t1\t2026-12-10 18:00:00.000\tnull\tnot measured\n"+
		"d7\tnot measured\t2\t1\t2026-12-10 20:00:00.000\tnull\tnot measured\n"+
		"d8\tmeasured\t1\t2\t2026-12-10 21:00:00.000\t300\tnot measured\n"+
		"d9\tnot measured\t1\t1\t2026-12-10 22:00:00.000\tnull\tnot measured\n"+
		"da\tnot measured\t2\t2\t2026-12-10 22:30:00.000\tnull\tnot measured")
	const db = "db\tmeasured\t2\t1\t2026-12-20 23:30:00.000\t4200\tmeasured"
	requireHeadWaits(t, store, repository, "20", "24", "'ci'", db+"\ndc merge group\tmeasured\t2\t1\t2026-12-22 23:50:00.000\t1200\tmeasured")
	requireHeadWaits(t, store, repository, "20", "21", "'ci'", db)
	requireHeadWaits(t, store, repository, "21", "22", "'ci'", "")
	arguments := repositoryCIHeadArguments(repository, "10", "11", "'ci'")
	parts := "SELECT part, job, seconds FROM events.repository_ci_wait_parts" + arguments + " WHERE startsWith(head_sha, 'd1') ORDER BY part_index"
	const wantParts = "later run\t\t3600\nrun queue\t\t5\nrunner wait\tci\t0\noutside steps\tci\t595"
	if got := store.Query(t, telemetrytest.Admin, parts); got != wantParts {
		t.Errorf("the critical path of d1:\n%s\nwant:\n%s", got, wantParts)
	}
	waits := func(heads string) string {
		return "SELECT ifNull(toString(wait_seconds), state) FROM events.repository_ci_waits" + arguments + " WHERE substring(head_sha, 1, 2) IN (" + heads + ") ORDER BY first_run_at"
	}
	requireCIControl(t, store, telemetrytest.Admin, "a completed run excused by no other run", "repository_ci_heads",
		endsNoEarlier, "false", waits("'d1'"), "not measured")
	requireCIControl(t, store, telemetrytest.Admin, "a draft's check read from another file's", "repository_ci_heads",
		"job.3 = run.path AND job.4 = check", "job.4 = check", waits("'d5'"), "4200")
	requireCIControl(t, store, telemetrytest.Admin, "a job that GitHub skipped taken for one that ran to its end", "repository_ci_heads",
		"j.ran AS ran", "toUInt8(j.status = 'completed') AS ran", waits("'d6', 'd7', 'd8', 'd9'"), "3605\n305\n305\n5")
	requireCIControl(t, store, telemetrytest.Admin, "a skipped check that accounts for another run's", "repository_ci_heads",
		"job.4 = check AND job.8 = 1", "job.4 = check", waits("'da'"), "3900")
	requireCIControl(t, store, telemetrytest.Admin, "a required check with no row of its run left out", "repository_ci_heads",
		" OR unheld_job = 1", "", waits("'d4'"), "4200")
	requireCIControl(t, store, telemetrytest.Admin, "a completed run's own skipped check taken for one it lacks", "repository_ci_heads",
		"OR (j.conclusion = 'skipped' AND "+ownSkip+")", "", waits("'d8'"), "not measured")
	requireCIControl(t, store, telemetrytest.Admin, "a run across midnight known by its file's earlier runs alone", "repository_ci_heads",
		"arrayConcat(head_checks,", "arrayConcat([],",
		"SELECT runs, wait_seconds FROM events.repository_ci_waits"+repositoryCIHeadArguments(repository, "20", "24", "'ci'")+" ORDER BY first_run_at", "1\t600\n1\t600")
}

// ci.yml posts acme/bounds' required check, ci, as b0 shows. On each other head a run of it completed with a
// build and no ci. That run's completion bounds the ci it lacks, so another ci stands for it only from a
// first attempt of a run made later, and only where it ended at that completion (b1) or after it (b5, whose
// wait ends with the job after ci, and b8, a merge group). The others give no wait: b2's ci ended a second
// before the completion; b3's is of the run made first; the run on b4 has no completion time; b6's is of the
// run's second attempt; b7's is of a push to the same commit; and b9's is of a run made in the same second,
// which no row says was the later one. bc and bd are b2 and b3 with the run that lacks ci cancelled.
//
// A run on ba and both runs on bb name no workflow file. Nothing says that ba's is not of ci.yml, or that
// bb's are of one file. Such a run is no part of be's wait, where a push started it, or of bf's, where it is
// a hidden repository's on the same commit. bg's other run is of docs.yml, which posts no required check.
//
// bh and bi hold b8's rows, the run that lacks ci on bh and the later one on bi, and bh has a ci of other.yml:
// the ci of another head says nothing of bh's run.
func TestRepositoryCIMissingCheckIsBoundedByItsRunsEnd(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/bounds"
	run, job := headRun, headJob
	again := func(r ciRun) ciRun { r.attempt = 2; return r }
	pushed := func(r ciRun) ciRun { r.event = "push"; return r }
	retried := func(j ciJob) ciJob { j.attempt = 2; return j }
	insertBusIn(t, store, append(ciRunsCompleted(t, repository,
		run(8300, "ci", "b0", "10 08:00:00", "10 08:05:05", "success"),
		run(8301, "ci", "b1", "10 09:00:00", "10 09:10:00", "success"), run(8302, "ci", "b1", "10 09:01:00", "10 09:10:05", "success"),
		run(8303, "ci", "b2", "10 10:00:00", "10 10:10:01", "success"), run(8304, "ci", "b2", "10 10:01:00", "10 10:10:05", "success"),
		run(8305, "ci", "b3", "10 11:00:00", "10 11:20:05", "success"), run(8306, "ci", "b3", "10 11:01:00", "10 11:05:00", "success"),
		run(8307, "ci", "b4", "10 12:00:00", "", "success"), run(8308, "ci", "b4", "10 12:01:00", "10 12:10:05", "success"),
		run(8309, "ci", "b5", "10 13:00:00", "10 13:05:00", "success"), run(8310, "ci", "b5", "10 13:10:00", "10 13:22:05", "success"),
		run(8311, "ci", "b6", "10 14:00:00", "10 14:05:00", "success"), again(run(8311, "ci", "b6", "10 14:00:00", "10 14:30:05", "success")),
		run(8312, "ci", "b7", "10 15:00:00", "10 15:05:00", "success"), pushed(run(8313, "ci", "b7", "10 15:10:00", "10 15:20:05", "success")),
		queued(run(8314, "ci", "b8", "10 16:00:00", "10 16:05:00", "success")), queued(run(8315, "ci", "b8", "10 16:10:00", "10 16:20:05", "success")),
		run(8316, "ci", "b9", "10 17:00:00", "10 17:05:00", "success"), run(8317, "ci", "b9", "10 17:00:00", "10 17:10:05", "success"),
		run(8318, "", "ba", "10 18:00:00", "10 18:05:00", "success"), run(8319, "ci", "ba", "10 18:00:00", "10 18:10:05", "success"),
		run(8320, "", "bb", "10 19:00:00", "10 19:05:00", "success"), run(8321, "", "bb", "10 19:10:00", "10 19:20:05", "success"),
		run(8322, "ci", "bc", "10 20:00:00", "10 20:10:01", "cancelled"), run(8323, "ci", "bc", "10 20:01:00", "10 20:10:05", "success"),
		run(8324, "ci", "bd", "10 21:00:00", "10 21:20:05", "success"), run(8325, "ci", "bd", "10 21:01:00", "10 21:05:00", "cancelled"),
		pushed(run(8326, "", "be", "10 22:00:00", "10 22:05:00", "success")), run(8327, "ci", "be", "10 22:01:00", "10 22:11:05", "success"),
		run(8329, "ci", "bf", "10 22:30:00", "10 22:40:05", "success"),
		run(8330, "docs", "bg", "10 23:00:00", "10 23:05:00", "success"), run(8331, "ci", "bg", "10 23:00:00", "10 23:10:05", "success"),
		run(8332, "ci", "bh", "11 09:00:00", "11 09:05:00", "success"), run(8333, "other", "bh", "11 09:00:00", "11 09:08:05", "success"),
		run(8334, "ci", "bi", "11 09:10:00", "11 09:20:05", "success")),
		ciJobsCompleted(t, repository,
			job(83001, 8300, "ci", "b0", "10 08:00:05", "10 08:05:00"),
			job(83011, 8301, "build", "b1", "10 09:00:05", "10 09:05:00"), job(83021, 8302, "ci", "b1", "10 09:01:05", "10 09:10:00"),
			job(83031, 8303, "build", "b2", "10 10:00:05", "10 10:05:00"), job(83041, 8304, "ci", "b2", "10 10:01:05", "10 10:10:00"),
			job(83051, 8305, "ci", "b3", "10 11:00:05", "10 11:20:00"), job(83061, 8306, "build", "b3", "10 11:01:05", "10 11:04:50"),
			job(83071, 8307, "build", "b4", "10 12:00:05", "10 12:04:50"), job(83081, 8308, "ci", "b4", "10 12:01:05", "10 12:10:00"),
			job(83091, 8309, "build", "b5", "10 13:00:05", "10 13:04:50"),
			job(83101, 8310, "ci", "b5", "10 13:10:05", "10 13:20:00"), job(83102, 8310, "report", "b5", "10 13:20:05", "10 13:22:00"),
			job(83111, 8311, "build", "b6", "10 14:00:05", "10 14:04:50"), retried(job(83112, 8311, "ci", "b6", "10 14:20:05", "10 14:30:00")),
			job(83121, 8312, "build", "b7", "10 15:00:05", "10 15:04:50"), job(83131, 8313, "ci", "b7", "10 15:10:05", "10 15:20:00"),
			job(83141, 8314, "build", "b8", "10 16:00:05", "10 16:04:50"), job(83151, 8315, "ci", "b8", "10 16:10:05", "10 16:20:00"),
			job(83161, 8316, "build", "b9", "10 17:00:05", "10 17:04:50"), job(83171, 8317, "ci", "b9", "10 17:00:05", "10 17:10:00"),
			job(83181, 8318, "build", "ba", "10 18:00:05", "10 18:04:50"), job(83191, 8319, "ci", "ba", "10 18:00:05", "10 18:10:00"),
			job(83201, 8320, "build", "bb", "10 19:00:05", "10 19:04:50"), job(83211, 8321, "ci", "bb", "10 19:10:05", "10 19:20:00"),
			job(83221, 8322, "build", "bc", "10 20:00:05", "10 20:09:50"), job(83231, 8323, "ci", "bc", "10 20:01:05", "10 20:10:00"),
			job(83241, 8324, "ci", "bd", "10 21:00:05", "10 21:20:00"), job(83251, 8325, "build", "bd", "10 21:01:05", "10 21:04:50"),
			job(83271, 8327, "ci", "be", "10 22:01:05", "10 22:11:00"), job(83291, 8329, "ci", "bf", "10 22:30:05", "10 22:40:00"),
			job(83301, 8330, "build", "bg", "10 23:00:05", "10 23:04:50"), job(83311, 8331, "ci", "bg", "10 23:00:05", "10 23:10:00"),
			job(83321, 8332, "build", "bh", "11 09:00:05", "11 09:04:50"), job(83331, 8333, "ci", "bh", "11 09:00:05", "11 09:08:00"),
			job(83341, 8334, "ci", "bi", "11 09:10:05", "11 09:20:00"))...)...)
	insertBusIn(t, store, ciRunsCompleted(t, "acme/hidden", run(8328, "", "bf", "10 22:30:00", "10 22:35:00", "success"))...)

	requireHeadWaits(t, store, repository, "10", "12", "'ci'", "b0\tmeasured\t1\t1\t2026-12-10 08:00:00.000\t300\tmeasured\n"+
		"b1\tmeasured\t2\t1\t2026-12-10 09:00:00.000\t600\tmeasured\n"+
		"b2\tnot measured\t2\t1\t2026-12-10 10:00:00.000\tnull\tmeasured\n"+
		"b3\tnot measured\t2\t1\t2026-12-10 11:00:00.000\tnull\tmeasured\n"+
		"b4\tnot measured\t2\t1\t2026-12-10 12:00:00.000\tnull\tmeasured\n"+
		"b5\tmeasured\t2\t2\t2026-12-10 13:00:00.000\t1320\tmeasured\n"+
		"b6\tnot measured\t1\t0\t2026-12-10 14:00:00.000\tnull\tnot measured\n"+
		"b7\tnot measured\t1\t0\t2026-12-10 15:00:00.000\tnull\tnot measured\n"+
		"b8 merge group\tmeasured\t2\t1\t2026-12-10 16:00:00.000\t1200\tmeasured\n"+
		"b9\tnot measured\t2\t1\t2026-12-10 17:00:00.000\tnull\tmeasured\n"+
		"ba\tnot measured\t2\t1\t2026-12-10 18:00:00.000\tnull\tmeasured\n"+
		"bb\tnot measured\t2\t1\t2026-12-10 19:00:00.000\tnull\tmeasured\n"+
		"bc\tnot measured\t2\t1\t2026-12-10 20:00:00.000\tnull\tmeasured\n"+
		"bd\tnot measured\t2\t1\t2026-12-10 21:00:00.000\tnull\tmeasured\n"+
		"be\tmeasured\t1\t1\t2026-12-10 22:01:00.000\t600\tmeasured\n"+
		"bf\tmeasured\t1\t1\t2026-12-10 22:30:00.000\t600\tmeasured\n"+
		"bg\tmeasured\t1\t1\t2026-12-10 23:00:00.000\t600\tmeasured\n"+
		"bh\tnot measured\t2\t1\t2026-12-11 09:00:00.000\tnull\tmeasured\n"+
		"bi\tmeasured\t1\t1\t2026-12-11 09:10:00.000\t600\tmeasured")
	waits := func(heads string) string {
		return "SELECT ifNull(toString(wait_seconds), state) FROM events.repository_ci_waits" + repositoryCIHeadArguments(repository, "10", "12", "'ci'") +
			" WHERE substring(head_sha, 1, 2) IN (" + heads + ") ORDER BY first_run_at"
	}
	requireCIControl(t, store, telemetrytest.Admin, "a check that ended with the run held to have ended before it", "repository_ci_heads",
		endsNoEarlier, "ifNull(job.7 > run.ended, false)", waits("'b1'"), "not measured")
	requireCIControl(t, store, telemetrytest.Admin, "a run that lacks its check read with no bound", "repository_ci_heads",
		endsNoEarlier, "true", waits("'b2', 'b4', 'bc'"), "600\n600\n600")
	requireCIControl(t, store, telemetrytest.Admin, "a check read from a run made first", "repository_ci_heads",
		runMadeLater, "true", waits("'b3', 'bd'"), "1200\n1200")
	requireCIControl(t, store, telemetrytest.Admin, "a merge group's completed run excused by no other run", "repository_ci_heads",
		endsNoEarlier, "false", waits("'b8'"), "not measured")
	requireCIControl(t, store, telemetrytest.Admin, "a run made in the same second taken for a later one", "repository_ci_heads",
		"x.2 > run.made", "x.2 >= run.made", waits("'b9'"), "600")
	requireCIControlOf(t, store, telemetrytest.Admin, "a push's run read as one of the head's", "repository_ci_heads", []string{
		"kind IN ('pull_request', 'merge_group') AND created_at IS NOT NULL", "created_at IS NOT NULL",
		"r.kind AS kind", "'pull_request' AS kind"}, waits("'be'"), "not measured")
	requireCIControl(t, store, telemetrytest.Admin, "a hidden repository's run read as one of the head's", "repository_ci_runs",
		"WHERE repository = lower({repository:String})\n            AND attempt_at", "WHERE true\n            AND attempt_at", waits("'bf'"), "not measured")
	requireCIControl(t, store, telemetrytest.Admin, "a run of a file that posts no required check held to one", "repository_ci_heads",
		"if(r.path = '',", "if(true,", waits("'bg'"), "not measured")
	requireCIControl(t, store, telemetrytest.Admin, "another head's run read as one of the head's", "repository_ci_heads",
		"r.head_sha AS head_sha", "replaceOne(r.head_sha, repeat('bi', 20), repeat('bh', 20)) AS head_sha", waits("'bh'"), "1200")
	requireCIControl(t, store, telemetrytest.Admin, "a run that names no workflow file taken for one of no required check", "repository_ci_heads",
		"if(r.path = '',", "if(false,", waits("'ba'"), "600")
	requireCIControl(t, store, telemetrytest.Admin, "two runs that name no workflow file taken for runs of one", "repository_ci_heads",
		"run.path != '' AND ", "", waits("'bb'"), "1200")
}

// The parts of the rule on a run whose first attempt has no row: the jobs and the later attempts that point
// to one on a head, and the runs that a later attempt's row leaves out.
const (
	jobsOnHeads       = "FROM events.ci_jobs_by_head\n            WHERE repository = lower({repository:String}) AND head_sha IN"
	attemptsOnHeads   = "WHERE repository = lower({repository:String}) AND run_attempt != 1 AND head_sha IN"
	runLeftOut        = "run_id NOT IN (SELECT run_id FROM outside_runs)"
	orLeftOut         = "(of_check = 1 OR " + runLeftOut + ")"
	leavesOut         = "WHERE repository = lower({repository:String}) AND run_attempt != 1 AND path"
	postedInThoseDays = "NOT arrayExists(x -> x.1 >= toDate(r.made) - 7 AND x.3 <= r.made, p.posted)"
	postedOnTheHead   = " AND (r.head_sha, r.path) NOT IN (SELECT head_sha, path FROM head_files)"
	madeByAnyAttempt  = "FROM events.ci_runs\n        WHERE repository = lower({repository:String}) AND head_sha IN ("
)

// waitingHeads are heads of a repository, each made in an hour of its own on 10 December. On each a run of
// ci.yml posts ci-ok, the required check, and with that run alone the wait is 600 seconds. The tests below
// add an earlier run to a head, made 10 minutes before: a build's row or a later attempt's reaches the store
// before the first attempt's, or without it.
type waitingHeads []string

func (h waitingHeads) at(head, clock string) string {
	return fmt.Sprintf("10 %02d:%s", slices.Index(h, head)+1, clock)
}

func (h waitingHeads) earlier(head string) int { return 8400 + 2*slices.Index(h, head) }

func (h waitingHeads) run(head, name, ended, conclusion string, attempt int) ciRun {
	return attemptOf(headRun(h.earlier(head), name, head, h.at(head, "00:00"), h.at(head, ended), conclusion), attempt)
}

func (h waitingHeads) build(head string, run, attempt int) ciJob {
	j := headJob(10*run+attempt, run, "build", head, h.at(head, "00:05"), h.at(head, "04:50"))
	if attempt == 2 {
		j.queued, j.started, j.ended, j.attempt = h.at(head, "40:05"), h.at(head, "40:05"), h.at(head, "45:00"), attempt
	}
	return j
}

func (h waitingHeads) held() (runs []ciRun, jobs []ciJob) {
	for _, head := range h {
		runs = append(runs, headRun(h.earlier(head)+1, "ci", head, h.at(head, "10:00"), h.at(head, "20:05"), "success"))
		jobs = append(jobs, headJob(10*h.earlier(head)+15, h.earlier(head)+1, "ci-ok", head, h.at(head, "10:05"), h.at(head, "20:00")))
	}
	return runs, jobs
}

func attemptOf(r ciRun, attempt int) ciRun {
	r.attempt = attempt
	return r
}

func ciCompleted(t *testing.T, repository string, runs []ciRun, jobs []ciJob) []telemetrytest.Publish {
	t.Helper()
	return append(ciRunsCompleted(t, repository, runs...), ciJobsCompleted(t, repository, jobs...)...)
}

// ciChange is a change to a view, each old text then the new one, and the answer it gives.
type ciChange struct {
	name    string
	changes []string
	want    string
}

// requireCIAnswerAndChanges fails unless sql answers want for legion_reader over view as it is, and over view
// with each change the change's own answer, which is another one.
func requireCIAnswerAndChanges(t *testing.T, store *telemetrytest.Store, name, view, sql, want string, changes ...ciChange) {
	t.Helper()
	requireCIAnswer(t, store, name, sql, want)
	for _, change := range changes {
		restore := changedView(t, store, view, change.changes...)
		if got := store.Query(t, telemetrytest.Reader, sql); got != change.want || got == want {
			t.Errorf("control: %s:\n%s\nwant:\n%s\nand not the view's own answer", change.name, got, change.want)
		} else {
			t.Logf("control: %s: %q", change.name, got)
		}
		restore()
	}
}

// headWaits reads the wait of each head of repository made on the days from since to until, or its state
// where it is not measured; heads, where it is not empty, names those to read.
func headWaits(repository, since, until, heads string) string {
	sql := "SELECT substring(head_sha, 1, 2) AS head, ifNull(toString(wait_seconds), state) FROM events.repository_ci_waits_public" +
		repositoryCIHeadArguments(repository, since, until, "'ci-ok'")
	if heads != "" {
		sql += " WHERE head IN (" + heads + ")"
	}
	return sql + " ORDER BY head"
}

// headParts reads the parts of the waits of heads, and ownRunParts are those of a head whose wait ends with
// its own run's ci-ok, after first.
func headParts(repository, heads string) string {
	return "SELECT substring(head_sha, 1, 2) AS head, part, job, seconds FROM events.repository_ci_wait_parts_public" +
		repositoryCIHeadArguments(repository, "10", "11", "'ci-ok'") + " WHERE head IN (" + heads + ") ORDER BY head, part_index"
}

func ownRunParts(head, first string) string {
	return first + head + "\trun queue\t\t5\n" + head + "\trunner wait\tci-ok\t0\n" + head + "\toutside steps\tci-ok\t595"
}

// rankSample reads how many of the measured waits the ranked parts are read from: those at or above the 90th
// percentile.
func rankSample(repository string) string {
	return "SELECT DISTINCT heads FROM events.repository_ci_wait_part_ranks_public" +
		repositoryCIHeadArguments(repository, "10", "11", "'ci-ok'") + " WHERE kind = 'pull_request'"
}

// waitPartsAndSample reads head's wait, or its state, how many parts it has, and the rank sample.
func waitPartsAndSample(repository, head string) string {
	arguments := repositoryCIHeadArguments(repository, "10", "11", "'ci-ok'") + " WHERE startsWith(head_sha, '" + head + "')"
	return "SELECT (SELECT ifNull(toString(wait_seconds), state) FROM events.repository_ci_waits_public" + arguments + "), " +
		"(SELECT count() FROM events.repository_ci_wait_parts_public" + arguments + "), (" + rankSample(repository) + ")"
}

// On the heads of acme/parentless the store holds, of the earlier run:
//
//	g0 the build, then the run, of ci.yml and cancelled; g1 the run, then the build
//	g2 the build of a second attempt alone, then the first attempt's run
//	g3 a second attempt, with its build, of the run that posts ci-ok, whose first attempt is held
//	g6 a run of ci.yml known by its second attempt's row and a build
//	g9 a build, beside a run of ci.yml that has not completed
//	gc the second attempt's row of a run of ci.yml, with no job, then the first attempt's
func TestRepositoryCIUnheldFirstAttemptWithholdsItsHeadsWait(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/parentless"
	ciSnapshot(t, store, []string{repository}, nil)
	heads := waitingHeads{"g0", "g1", "g2", "g3", "g6", "g9", "gc"}
	runs, jobs := heads.held()
	all, parts := headWaits(repository, "10", "11", ""), headParts(repository, "'g0', 'gc'")
	insertBusIn(t, store, ciCompleted(t, repository, runs, jobs)...)
	requireCIAnswer(t, store, "the waits with every run held", all, "g0\t600\ng1\t600\ng2\t600\ng3\t600\ng6\t600\ng9\t600\ngc\t600")
	requireCIAnswer(t, store, "the parts of g0 and gc with their held rows alone", parts, ownRunParts("g0", "")+"\n"+ownRunParts("gc", ""))

	insertBusIn(t, store, append(ciCompleted(t, repository,
		[]ciRun{heads.run("g1", "ci", "05:00", "cancelled", 1), heads.run("g6", "ci", "30:00", "success", 2), heads.run("gc", "ci", "30:00", "success", 2)},
		[]ciJob{heads.build("g0", heads.earlier("g0"), 1), heads.build("g2", heads.earlier("g2"), 2), heads.build("g3", heads.earlier("g3")+1, 2),
			heads.build("g6", heads.earlier("g6"), 1), heads.build("g9", heads.earlier("g9"), 1)}),
		attemptOf(headRun(heads.earlier("g3")+1, "ci", "g3", heads.at("g3", "10:00"), "", ""), 2).delivery(t, repository, "requested"),
		headRun(8491, "ci", "g9", heads.at("g9", "10:30"), "", "").delivery(t, repository, "requested"))...)
	requireCIAnswerAndChanges(t, store, "the waits with one of the two rows", "repository_ci_heads", all,
		"g0\tnot measured\ng1\t1200\ng2\tnot measured\ng3\t600\ng6\tnot measured\ng9\topen\ngc\tnot measured",
		ciChange{"a run with no first attempt known by a required check's job alone", []string{orLeftOut, "of_check = 1"},
			"g0\t600\ng1\t1200\ng2\t600\ng3\t600\ng6\t600\ng9\topen\ngc\t600"})
	requireCIAnswer(t, store, "the parts of g0 and gc while their first runs have no row", parts, "")

	insertBusIn(t, store, ciCompleted(t, repository,
		[]ciRun{heads.run("g0", "ci", "05:00", "cancelled", 1), heads.run("g2", "ci", "05:00", "cancelled", 1), heads.run("gc", "ci", "05:00", "cancelled", 1)},
		[]ciJob{heads.build("g1", heads.earlier("g1"), 1)})...)
	requireCIAnswer(t, store, "the waits once both rows are there", all,
		"g0\t1200\ng1\t1200\ng2\t1200\ng3\t600\ng6\tnot measured\ng9\topen\ngc\t1200")
	requireCIAnswer(t, store, "the parts of g0 and gc once their first runs are there", parts, ownRunParts("g0", "g0\tlater run\t\t600\n")+"\n"+ownRunParts("gc", "gc\tlater run\t\t600\n"))
}

// g0, g1, g2, g6 and gc are as on acme/parentless, and p0 to p4 have no earlier run. The sample is each of the
// 10 equal waits at first, then g1's 1,200 seconds alone, then those of g0 to g2 and gc.
func TestRepositoryCIUnheldFirstAttemptKeepsItsHeadOutOfTheRankSample(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/ranked"
	ciSnapshot(t, store, []string{repository}, nil)
	heads := waitingHeads{"g0", "g1", "g2", "g6", "gc", "p0", "p1", "p2", "p3", "p4"}
	runs, jobs := heads.held()
	sample := rankSample(repository)
	insertBusIn(t, store, ciCompleted(t, repository, runs, jobs)...)
	requireCIAnswer(t, store, "the rank sample with every run held", sample, "10")

	insertBusIn(t, store, ciCompleted(t, repository,
		[]ciRun{heads.run("g1", "ci", "05:00", "cancelled", 1), heads.run("g6", "ci", "30:00", "success", 2), heads.run("gc", "ci", "30:00", "success", 2)},
		[]ciJob{heads.build("g0", heads.earlier("g0"), 1), heads.build("g2", heads.earlier("g2"), 2)})...)
	requireCIAnswerAndChanges(t, store, "the rank sample while those heads are withheld", "repository_ci_heads", sample, "1",
		ciChange{"a head whose first run has no row ranked with the measured waits", []string{orLeftOut, "of_check = 1"}, "10"})

	insertBusIn(t, store, ciRunsCompleted(t, repository,
		heads.run("g0", "ci", "05:00", "cancelled", 1), heads.run("g2", "ci", "05:00", "cancelled", 1), heads.run("gc", "ci", "05:00", "cancelled", 1))...)
	requireCIAnswer(t, store, "the rank sample once their first runs are there", sample, "4")
}

// On the heads of acme/leftout the store holds, of the earlier run, which is none of the head's:
//
//	g4 a run of labeler.yml, which posts no required check, held from the start; g5 the same run, known by
//	   its second attempt's row; ga the same run, its row last
//	gb a run of late.yml, known by its second attempt's row, which posts no required check in those days
//	gd that row alone of a run of labeler.yml; gh of a push's run
//	gn the second attempt's row of a push's run, and the ci-ok of its first attempt, whose row comes last
func TestRepositoryCILaterAttemptsRowLeavesItsRunOut(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/leftout"
	ciSnapshot(t, store, []string{repository}, nil)
	heads := waitingHeads{"g4", "g5", "ga", "gb", "gd", "gh", "gn"}
	runs, jobs := heads.held()
	all := headWaits(repository, "10", "11", "")
	insertBusIn(t, store, ciCompleted(t, repository, runs, jobs)...)
	requireCIAnswer(t, store, "the waits with every run held", all, "g4\t600\ng5\t600\nga\t600\ngb\t600\ngd\t600\ngh\t600\ngn\t600")

	pushed := func(r ciRun) ciRun { r.event = "push"; return r }
	insertBusIn(t, store, ciCompleted(t, repository,
		[]ciRun{heads.run("g4", "labeler", "05:00", "success", 1), heads.run("g5", "labeler", "30:00", "success", 2), heads.run("gb", "late", "30:00", "success", 2),
			heads.run("gd", "labeler", "30:00", "success", 2), pushed(heads.run("gh", "ci", "30:00", "success", 2)), pushed(heads.run("gn", "ci", "30:00", "success", 2))},
		[]ciJob{heads.build("g4", heads.earlier("g4"), 1), heads.build("g5", heads.earlier("g5"), 1), heads.build("ga", heads.earlier("ga"), 1), heads.build("gb", heads.earlier("gb"), 1),
			headJob(10*heads.earlier("gn")+1, heads.earlier("gn"), "ci-ok", "gn", heads.at("gn", "00:05"), heads.at("gn", "04:50"))})...)
	requireCIAnswerAndChanges(t, store, "the waits with one of the two rows", "repository_ci_heads", all,
		"g4\t600\ng5\t600\nga\tnot measured\ngb\t600\ngd\t600\ngh\t600\ngn\tnot measured",
		ciChange{"a run left out by no row of a later attempt", []string{runLeftOut, "true"},
			"g4\t600\ng5\tnot measured\nga\tnot measured\ngb\tnot measured\ngd\tnot measured\ngh\tnot measured\ngn\tnot measured"},
		ciChange{"a run left out though a job of its first attempt is a required check", []string{orLeftOut, runLeftOut},
			"g4\t600\ng5\t600\nga\tnot measured\ngb\t600\ngd\t600\ngh\t600\ngn\t600"})

	insertBusIn(t, store, ciRunsCompleted(t, repository, heads.run("ga", "labeler", "05:00", "success", 1), pushed(heads.run("gn", "ci", "05:00", "success", 1)))...)
	requireCIAnswer(t, store, "the waits once both rows are there", all, "g4\t600\ng5\t600\nga\t600\ngb\t600\ngd\t600\ngh\t600\ngn\t600")
}

// A later attempt's row leaves its run out by what its workflow file posted before it. On the heads of
// acme/posted:
//
//	gb a run of late.yml, known by its second attempt's row, which posts ci-ok 4 days later, on ge
//	gk the runs lie on both sides of a midnight, and night.yml posts ci-ok on no other head: gk's second
//	   attempt is of a run made before the one that says what the file posts
//	gl a run of ci.yml, known by its second attempt's row, beside a held run of gate.yml that posts ci-ok:
//	   ci.yml posted it on gb earlier that day
//	gm a run of labeler.yml made before a midnight, known by its second attempt's row, and a run of ci.yml
//	   made at that midnight
func TestRepositoryCIRunIsLeftOutByWhatItsFilePostedBefore(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/posted"
	ciSnapshot(t, store, []string{repository}, nil)
	heads := waitingHeads{"gb", "gl"}
	runs, jobs := heads.held()
	runs[1].name = "gate"
	all, laterDay := headWaits(repository, "09", "24", ""), headWaits(repository, "23", "24", "")
	insertBusIn(t, store, ciCompleted(t, repository,
		append(runs, headRun(8496, "night", "gk", "20 00:00:00", "20 00:10:05", "success"), headRun(8498, "ci", "gm", "23 00:00:00", "23 00:10:05", "success")),
		append(jobs, headJob(84961, 8496, "ci-ok", "gk", "20 00:00:05", "20 00:10:00"), headJob(84981, 8498, "ci-ok", "gm", "23 00:00:05", "23 00:10:00")))...)
	requireCIAnswer(t, store, "the waits with their later runs alone", all, "gb\t600\ngk\t600\ngl\t600\ngm\t600")

	before := headRun(8495, "night", "gk", "19 23:50:00", "19 23:55:00", "cancelled")
	insertBusIn(t, store, ciCompleted(t, repository,
		[]ciRun{heads.run("gb", "late", "30:00", "success", 2), heads.run("gl", "ci", "30:00", "success", 2), attemptOf(before, 2),
			attemptOf(headRun(8497, "labeler", "gm", "22 23:50:00", "22 23:55:00", "success"), 2), headRun(8490, "late", "ge", "14 09:00:00", "14 09:10:05", "success")},
		[]ciJob{heads.build("gb", heads.earlier("gb"), 1), headJob(84901, 8490, "ci-ok", "ge", "14 09:00:05", "14 09:10:00")})...)
	requireCIAnswerAndChanges(t, store, "the waits with second attempts of their earlier runs, in days that hold the later check", "repository_ci_heads", all,
		"gb\t600\nge\t600\ngk\tnot measured\ngl\tnot measured\ngm\t600",
		ciChange{"a file that posts a check later held to have posted it", []string{postedInThoseDays, "empty(p.posted)"},
			"gb\tnot measured\nge\t600\ngk\tnot measured\ngl\tnot measured\ngm\t600"},
		ciChange{"a run left out though its file posted the check in those days", []string{postedInThoseDays, "true"},
			"gb\t600\nge\t600\ngk\tnot measured\ngl\t600\ngm\t600"},
		ciChange{"a run left out though its file posts the check on the head", []string{postedOnTheHead, ""},
			"gb\t600\nge\t600\ngk\t600\ngl\tnot measured\ngm\t600"})
	requireCIAnswerAndChanges(t, store, "the wait of gm on the day after its other run was made", "repository_ci_heads", laterDay, "gm\t600",
		ciChange{"a head's runs dated by their first attempts alone", []string{madeByAnyAttempt, strings.Replace(madeByAnyAttempt, "head_sha IN", "run_attempt = 1 AND head_sha IN", 1)},
			"gm\tnot measured"})

	insertBusIn(t, store, ciRunsCompleted(t, repository, before)...)
	requireCIAnswer(t, store, "the waits once the first run of gk is there", all, "gb\t600\nge\t600\ngk\t1200\ngl\tnot measured\ngm\t600")
}

// A hidden repository's rows are on the heads of acme/seen: on g7 the build of its run, on g8 rows of the run
// that a build of acme/seen names, and on gf the second attempt's row of its run of ci.yml.
func TestRepositoryCIHiddenRepositorysRunsChangeNoHeadsWait(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository, hidden = "acme/seen", "acme/hidden"
	ciSnapshot(t, store, []string{repository}, []string{hidden})
	heads := waitingHeads{"g7", "g8", "gf"}
	runs, jobs := heads.held()
	all := headWaits(repository, "10", "11", "")
	insertBusIn(t, store, ciCompleted(t, repository, runs, jobs)...)
	requireCIAnswer(t, store, "the waits with every run held", all, "g7\t600\ng8\t600\ngf\t600")

	insertBusIn(t, store, append(ciJobsCompleted(t, repository, heads.build("g8", heads.earlier("g8"), 1)),
		ciCompleted(t, hidden, []ciRun{heads.run("g8", "labeler", "05:00", "success", 1), heads.run("g8", "labeler", "30:00", "success", 2), heads.run("gf", "ci", "30:00", "success", 2)},
			[]ciJob{heads.build("g7", heads.earlier("g7"), 1)})...)...)
	requireCIAnswerAndChanges(t, store, "the waits beside a hidden repository's rows", "repository_ci_heads", all, "g7\t600\ng8\tnot measured\ngf\t600",
		ciChange{"a hidden repository's job on a head", []string{jobsOnHeads, "FROM events.ci_jobs_by_head\n            WHERE head_sha IN"}, "g7\tnot measured\ng8\tnot measured\ngf\t600"},
		ciChange{"a hidden repository's second attempt on a head", []string{attemptsOnHeads, "WHERE run_attempt != 1 AND head_sha IN"}, "g7\t600\ng8\tnot measured\ngf\tnot measured"},
		ciChange{"a run held by a hidden repository's row", []string{"                WHERE repository = lower({repository:String}) AND run_attempt = 1 AND created_at >= from_at",
			"                WHERE run_attempt = 1 AND created_at >= from_at"}, "g7\t600\ng8\t600\ngf\t600"},
		ciChange{"a run left out by a hidden repository's second attempt", []string{leavesOut, "WHERE run_attempt != 1 AND path"}, "g7\t600\ng8\t600\ngf\t600"})
}

// gi's run completed 15 minutes after its last held job.
func TestRepositoryCIRunThatCompletesLongAfterItsLastJobIsMeasured(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/idle"
	ciSnapshot(t, store, []string{repository}, nil)
	heads := waitingHeads{"gi"}
	runs, jobs := heads.held()
	runs[0].ended = heads.at("gi", "35:05")
	insertBusIn(t, store, ciCompleted(t, repository, runs, jobs)...)
	requireCIAnswer(t, store, "the parts of gi with its held rows alone", headParts(repository, "'gi'"), ownRunParts("gi", ""))
	requireCIAnswerAndChanges(t, store, "the wait of gi with its held rows alone", "repository_ci_heads", headWaits(repository, "10", "11", ""), "gi\t600",
		ciChange{"a run that completed long after its last held job taken for one that lost a job",
			[]string{"queued_at IS NULL OR (runner_name", "queued_at IS NULL OR completed_at < run_completed_at - INTERVAL 10 MINUTE OR (runner_name"}, "gi\tnot measured"})
}

// gi's report is a job that a runner had and whose start is after its end. g1 waits 1,200 seconds and p0 to p7
// 600, so the rank sample is g1 alone unless gi is ranked with them.
func TestRepositoryCIJobThatStartsAfterItsEndWithholdsItsHeadsWait(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/reversed"
	ciSnapshot(t, store, []string{repository}, nil)
	heads := waitingHeads{"gi", "g1", "p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7"}
	runs, jobs := heads.held()
	runs[0].ended = heads.at("gi", "35:05")
	reversed := headJob(10*heads.earlier("gi")+16, heads.earlier("gi")+1, "report", "gi", heads.at("gi", "20:05"), heads.at("gi", "30:00"))
	reversed.started = heads.at("gi", "30:01")
	insertBusIn(t, store, ciCompleted(t, repository, append(runs, heads.run("g1", "ci", "05:00", "cancelled", 1)), append(jobs, reversed))...)
	requireCIAnswerAndChanges(t, store, "the wait of gi, how many parts it has and the rank sample", "repository_ci_heads", waitPartsAndSample(repository, "gi"), "not measured\t0\t1",
		ciChange{"a job whose start is after its end left out of its head's wait, parts and sample", []string{"(runner_name != '' AND ran = 0)", "(runner_name != '' AND started_at IS NULL)"}, "600\t3\t10"},
		ciChange{"a job whose start is after its end taken for one that ran", []string{" AND completed_at >= started_at, false)", ", false)"}, "1200\t6\t2"})
}

// ciMarker is publish as the CI lane stores a delivery too large for it: its name, without its body.
func ciMarker(publish telemetrytest.Publish) telemetrytest.Publish {
	publish.Marker = "too large to publish whole"
	return publish
}

// markerCounts reads what the completeness view counts of repository, whatever the hour: a marker is counted
// by the hour in which it was received, which is the test's own.
func markerCounts(repository string) string {
	return "SELECT sum(markers), sum(runs), sum(orphan_jobs), sum(withheld_jobs) FROM events.repository_ci_completeness_public(repository = '" + repository +
		"', since = '2026-12-10 00:00:00', until = '2100-01-01 00:00:00')"
}

// The parts of the rule on a marker: the repository and the object it is matched by, and the rows that
// resolve it.
const (
	markersOfTheRepository = "FROM events.ci_markers\n        WHERE repository = lower({repository:String}) AND object_id != 0"
	markedJobs             = "WHERE event = 'workflow_job' AND object_id NOT IN ("
	resolvingJobs          = "SELECT job_id FROM events.ci_jobs\n            WHERE repository = lower({repository:String}) AND job_id IN (SELECT object_id FROM"
)

// Each head of acme/marked holds its own run and ci-ok. A delivery too large to store whole leaves a marker of
// m0's report, a job of that run which is no required check, and one of m1's earlier run of ci.yml. m2 has no
// marker. Then the rows of that job and that run come. m9's marker is of a job of its own run's second attempt,
// which no head waits for. The marker does not say so and that job's row never comes, so m9 stays withheld.
func TestRepositoryCIMarkerOfAMissingJobOrRunWithholdsItsHeadsWait(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository = "acme/marked"
	ciSnapshot(t, store, []string{repository}, nil)
	heads := waitingHeads{"m0", "m1", "m2", "m9"}
	runs, jobs := heads.held()
	runs[0].ended = heads.at("m0", "30:05")
	report := headJob(10*heads.earlier("m0")+16, heads.earlier("m0")+1, "report", "m0", heads.at("m0", "20:05"), heads.at("m0", "30:00"))
	first := heads.run("m1", "ci", "05:00", "cancelled", 1)
	insertBusIn(t, store, append(ciCompleted(t, repository, runs, jobs),
		ciMarker(report.delivery(t, repository, "completed")), ciMarker(first.delivery(t, repository, "completed")),
		ciMarker(heads.build("m9", heads.earlier("m9")+1, 2).delivery(t, repository, "completed")))...)
	requireCIAnswer(t, store, "the markers and runs that the completeness view counts", markerCounts(repository), "3\t4\t0\t0")
	requireCIAnswerAndChanges(t, store, "the waits while a job and a run have a marker alone", "repository_ci_heads", headWaits(repository, "10", "11", ""),
		"m0\tnot measured\nm1\tnot measured\nm2\t600\nm9\tnot measured",
		ciChange{"a run's marker that withholds nothing", []string{"FROM markers WHERE event = 'workflow_run'", "FROM markers WHERE event = ''"}, "m0\tnot measured\nm1\t600\nm2\t600\nm9\tnot measured"},
		ciChange{"a marker resolved by any job of its head", []string{markedJobs, "WHERE event = 'workflow_job' AND head_sha NOT IN (",
			resolvingJobs, "SELECT head_sha FROM events.ci_jobs\n            WHERE repository = lower({repository:String}) AND head_sha IN (SELECT head_sha FROM"}, "m0\t600\nm1\tnot measured\nm2\t600\nm9\t600"},
		ciChange{"a marker matched by its repository and not its head", []string{"toUInt8(head_sha IN (SELECT head_sha FROM unheld_heads))", "toUInt8((SELECT count() FROM unheld_heads) > 0)"},
			"m0\tnot measured\nm1\tnot measured\nm2\tnot measured\nm9\tnot measured"})
	requireCIAnswerAndChanges(t, store, "the wait of m0, how many parts it has and the rank sample", "repository_ci_heads", waitPartsAndSample(repository, "m0"), "not measured\t0\t1",
		ciChange{"a job's marker that withholds nothing", []string{markedJobs, "WHERE event = '' AND object_id NOT IN ("}, "600\t3\t3"})

	insertBusIn(t, store, report.delivery(t, repository, "completed"), first.delivery(t, repository, "completed"))
	requireCIAnswerAndChanges(t, store, "the waits, runs and jobs once the job and the run have rows", "repository_ci_heads",
		"SELECT substring(head_sha, 1, 2) AS head, ifNull(toString(wait_seconds), state), runs, job_count FROM events.repository_ci_waits_public"+
			repositoryCIHeadArguments(repository, "10", "11", "'ci-ok'")+" ORDER BY head", "m0\t1200\t1\t2\nm1\t1200\t2\t1\nm2\t600\t1\t1\nm9\tnot measured\t1\t1",
		ciChange{"a re-run's job marker that withholds nothing", []string{markedJobs, "WHERE event = '' AND object_id NOT IN ("}, "m0\t1200\t1\t2\nm1\t1200\t2\t1\nm2\t600\t1\t1\nm9\t600\t1\t1"},
		ciChange{"a marker that counts beside its job's row", []string{markedJobs, "WHERE event = 'workflow_job' AND 0 NOT IN ("}, "m0\tnot measured\t1\t2\nm1\t1200\t2\t1\nm2\t600\t1\t1\nm9\tnot measured\t1\t1"})
	requireCIAnswer(t, store, "the markers and runs that the completeness view counts once the rows are there", markerCounts(repository), "3\t5\t0\t0")
}

// A marker on each head of acme/resolved names nothing that its wait lacks, but for m7's:
//
//	m3 a job of its run's second attempt, whose row is held
//	m4 the second attempt of its run, whose first attempt is held
//	m5 a job with no id
//	m6 a hidden repository's job
//	m7 a job of the repository whose id a hidden repository's job row has
//	m8 the first attempt of a push's run, whose second attempt's row is held
func TestRepositoryCIMarkerOfNothingMissingChangesNoWait(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	const repository, hidden = "acme/resolved", "acme/hidden"
	ciSnapshot(t, store, []string{repository}, []string{hidden})
	heads := waitingHeads{"m3", "m4", "m5", "m6", "m7", "m8"}
	runs, jobs := heads.held()
	own := func(head string, attempt int) ciJob { return heads.build(head, heads.earlier(head)+1, attempt) }
	unnamed := own("m5", 1)
	unnamed.id = 0
	pushed := heads.run("m8", "ci", "05:00", "success", 1)
	pushed.event = "push"
	insertBusIn(t, store, append(ciCompleted(t, repository, append(runs, attemptOf(pushed, 2)), append(jobs, own("m3", 2))), own("m7", 1).delivery(t, hidden, "completed"),
		ciMarker(own("m3", 2).delivery(t, repository, "completed")), ciMarker(attemptOf(runs[1], 2).delivery(t, repository, "completed")),
		ciMarker(pushed.delivery(t, repository, "completed")), ciMarker(unnamed.delivery(t, repository, "completed")), ciMarker(own("m6", 1).delivery(t, hidden, "completed")), ciMarker(own("m7", 1).delivery(t, repository, "completed")))...)
	requireCIAnswerAndChanges(t, store, "the waits beside markers", "repository_ci_heads", headWaits(repository, "10", "11", ""),
		"m3\t600\nm4\t600\nm5\t600\nm6\t600\nm7\tnot measured\nm8\t600",
		ciChange{"a marker that only a first attempt's row resolves", []string{resolvingJobs, strings.Replace(resolvingJobs, "job_id IN", "run_attempt = 1 AND job_id IN", 1)},
			"m3\tnot measured\nm4\t600\nm5\t600\nm6\t600\nm7\tnot measured\nm8\t600"},
		ciChange{"a run's marker taken for a job's", []string{markedJobs, "WHERE object_id NOT IN ("}, "m3\t600\nm4\tnot measured\nm5\t600\nm6\t600\nm7\tnot measured\nm8\tnot measured"},
		ciChange{"a run's marker that no later attempt's row leaves out", []string{"object_id AS run_id, toUInt8(0) AS of_check", "object_id AS run_id, toUInt8(1) AS of_check"},
			"m3\t600\nm4\t600\nm5\t600\nm6\t600\nm7\tnot measured\nm8\tnot measured"},
		ciChange{"a marker matched by its commit alone", []string{" AND object_id != 0", ""}, "m3\t600\nm4\t600\nm5\tnot measured\nm6\t600\nm7\tnot measured\nm8\t600"},
		ciChange{"a hidden repository's marker on a head", []string{markersOfTheRepository, "FROM events.ci_markers\n        WHERE object_id != 0"},
			"m3\t600\nm4\t600\nm5\t600\nm6\tnot measured\nm7\tnot measured\nm8\t600"},
		ciChange{"a marker resolved by a hidden repository's row", []string{resolvingJobs, strings.Replace(resolvingJobs, "repository = lower({repository:String}) AND ", "", 1)},
			"m3\t600\nm4\t600\nm5\t600\nm6\t600\nm7\t600\nm8\t600"})
}
