import pathlib
import sys
import unittest

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
from github_mix import count_mix  # noqa: E402


class MixCounterTest(unittest.TestCase):
    def test_window_and_categories(self):
        start, end = '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z'
        webhook = [
            {'timestamp': start, 'textPayload': 'github published topic=notifications.github.x.y.workflow.ci.completed result=stored'},
            {'timestamp': '2026-01-01T12:00:00Z', 'textPayload': 'github published topic=notifications.github.x.y.job.12.completed result=stored'},
            {'timestamp': end, 'textPayload': 'github published topic=notifications.github.x.y.workflow.ci.completed result=stored'},
            {'timestamp': '2025-12-31T23:59:59Z', 'textPayload': 'github published topic=notifications.github.x.y.workflow.ci.completed result=stored'},
        ]
        settlements = [{'timestamp': start, 'jsonPayload': {'msg': 'checks settlement published', 'owner': 'x', 'repo': 'y', 'number': '7'}}]
        result = count_mix(webhook, settlements, start, end, ['notifications.github.>'], ['q1', 'q2'])
        self.assertEqual(result['counts'], {'workflow': 1, 'job': 1, 'settlement': 1})
        self.assertEqual(result['total'], 3)
        self.assertAlmostEqual(result['rate'], 3 / 86400)
        self.assertAlmostEqual(result['shares']['workflow'], 1 / 3)
        self.assertEqual(result['queries'], ['q1', 'q2'])

    def test_nanosecond_window_boundary(self):
        before = {'timestamp': '2026-01-01T00:00:00.123456788Z', 'textPayload': 'github published topic=notifications.github.x.y.workflow.ci.completed result=stored'}
        inside = {'timestamp': '2026-01-01T00:00:00.123456789Z', 'textPayload': 'github published topic=notifications.github.x.y.job.12.completed result=stored'}
        result = count_mix([before, inside], [], '2026-01-01T00:00:00.123456789Z', '2026-01-02T00:00:00.123456789Z', ['notifications.github.>'], ['q1', 'q2'])
        self.assertEqual(result['counts'], {'job': 1})

    def test_bad_subject_is_not_silently_dropped(self):
        with self.assertRaises(ValueError):
            count_mix([{'timestamp': '2026-01-01T01:00:00Z', 'textPayload': 'github published result=stored'}], [],
                      '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z', ['notifications.github.>'], ['q1', 'q2'])

    def test_empty_window_is_unknown(self):
        with self.assertRaises(ValueError):
            count_mix([], [], '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z', ['notifications.github.>'], ['q1', 'q2'])

    def test_every_listener_subject_kind(self):
        # One subject of each form packages/envoy/internal/contracts/normalize.go's githubTopic and
        # GithubEnvelopes publish, and the kind the rig publishes it as.
        want = {
            'notifications.github.o.r_x.workflow.ci_yml.completed': 'workflow',
            'notifications.github.o.r_x.default_branch.workflow.ci_yml.completed.push': 'default_branch_workflow',
            'notifications.github.o.r_x.job.48949816473.completed': 'job',
            'notifications.github.o.r_x.merge_group': 'merge_group',
            'notifications.github.o.r_x.mention': 'mention',
            'notifications.github.o.r_x.pr.12': 'pull_request',
            'notifications.github.o.r_x.pr.12.review': 'review',
            'notifications.github.o.r_x.pr.12.comment': 'comment',
            'notifications.github.o.r_x.pr.12.mention': 'mention',
            'notifications.github.o.r_x.issue.9': 'issue',
            'notifications.github.o.r_x.issue.9.comment': 'comment',
            'notifications.github.o.r_x.issue.9.mention': 'mention',
            'notifications.github.o.r_x.issue.9.sub_issue': 'issue',
            'notifications.github.o.r_x.push.branch.legion/INFRA-123': 'issue_push',
            'notifications.github.o.r_x.push.branch.legion/INFRA-123_fix-a': 'issue_push',
            'notifications.github.o.r_x.push.branch.legion/INFRA-123_fix-a_2': 'issue_push',
            'notifications.github.o.r_x.push.branch.main': 'base_push',
            'notifications.github.o.r_x.push.branch.legion/notakey': 'base_push',
            'notifications.github.o.r_x.push.tag.v1_0_0': 'push_other',
        }
        for subject, kind in want.items():
            line = {'timestamp': '2026-01-01T01:00:00Z', 'textPayload': f'github published delivery="d" topic={subject} result=stored resent=false'}
            result = count_mix([line], [], '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z', ['notifications.github.>'], ['q1', 'q2'])
            self.assertEqual(result['counts'], {kind: 1}, subject)
        for subject in ('notifications.github.o.r.ci', 'notifications.github.o.r.check_run.1'):
            line = {'timestamp': '2026-01-01T01:00:00Z', 'textPayload': f'github published topic={subject} result=stored'}
            with self.assertRaises(ValueError, msg=subject):
                count_mix([line], [], '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z', ['notifications.github.>'], ['q1', 'q2'])

    def test_settlement_subject_sanitizes_dotted_names(self):
        settlement = {'timestamp': '2026-01-01T01:00:00Z', 'jsonPayload': {'msg': 'checks settlement published', 'owner': 'o', 'repo': 'my.repo', 'number': '7'}}
        result = count_mix([], [settlement], '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z', ['notifications.github.>'], ['q1', 'q2'])
        self.assertEqual(result['subjectCounts'], {'notifications.github.o.my_repo.pr.7.checks': 1})


if __name__ == '__main__':
    unittest.main()
