import unittest

import edit_measures as m


def say(text):
    return {'type': 'text', 'text': text}


def call(name, **arguments):
    return {'type': 'tool_use', 'name': name, 'input': arguments}


class AskTest(unittest.TestCase):
    def test_final_question_counts(self):
        self.assertTrue(m.asked_owner([say('Tests pass. Should I also delete the old branch?')]))

    def test_question_in_code_or_quote_or_url_does_not_count(self):
        turn = [say('Done.\n\n```\nif x?\n```\n> Why?\nSee https://x.test/a?b=1 and `a ? b : c`.')]
        self.assertFalse(m.asked_owner(turn))

    def test_table_rows_are_not_questions(self):
        self.assertFalse(m.asked_owner([say('| Check | Pass? |\n|---|---|\n| lint | yes |')]))

    def test_ask_reads_are_not_asks(self):
        self.assertFalse(m.asked_owner([call('bash', command='dispatch ask show 1f63 --issue X-1')]))
        self.assertFalse(m.asked_owner([call('bash', command='dispatch ask --help | head')]))

    def test_ask_tool_and_dispatch_ask_count(self):
        self.assertTrue(m.asked_owner([call('ask', question='Which?')]))
        self.assertTrue(m.asked_owner([call('bash', command='dispatch ask --issue INFRA-1 --question-file q.md')]))

    def test_question_beside_a_tool_call_is_not_a_final_answer(self):
        self.assertFalse(m.asked_owner([say('Why does this fail?'), call('read', path='a.py')]))

    def test_unreadable_turn_is_unmeasured(self):
        self.assertIsNone(m.asked_owner([{'type': 'image'}]))
        self.assertIsNone(m.asked_owner(None))

    def test_prose_requests_count_only_when_enabled(self):
        for wording in ('This one needs you: please approve code ABCD-EFGH at the credentials page.',
                        'I need you to approve one machine login before 21:18Z.',
                        'Can you merge #12 when CI is green.', 'The ask waits on your answer: build now or later.',
                        'No action is needed now, but please approve the spec by Friday.'):
            self.assertTrue(m.asked_owner([say(wording)], requests=True), wording)
            self.assertFalse(m.asked_owner([say(wording)]), wording)
        for wording in ('Nothing needs you. #12 merged at 03:10Z.', 'No decision is needed from you; the proxy approved it.',
                        'You approved the spec at 21:30Z, so review can start.', 'I will let you know when it lands.',
                        'The reviewer wrote "please approve" in the thread.',
                        "The reviewer wrote 'please approve' in the thread.", 'None of this needs your approval.'):
            self.assertFalse(m.asked_owner([say(wording)], requests=True), wording)
        self.assertFalse(m.asked_owner([say('Please approve it.'), call('bash', command='ls')], requests=True))


class CheckAndCommitTest(unittest.TestCase):
    def test_check_commands(self):
        for command in ('cd x && python3 -m pytest -q', 'bazel test //a:b', 'bun test foo.test.ts',
                        'go test ./...', 'ruff check .', 'npx tsc --noEmit', 'python3 -m unittest -v a_test'):
            self.assertTrue(m.ran_check([call('bash', command=command)]), command)

    def test_non_check_commands(self):
        for command in ('git status', 'cat pytest.ini', 'ls tests', 'echo testing'):
            self.assertFalse(m.ran_check([call('bash', command=command)]), command)
        self.assertFalse(m.ran_check([call('read', path='x_test.py')]))

    def test_commit_commands(self):
        for command in ('git add a && git commit -m x', 'git -C repo commit -am x', 'jj commit -m x',
                        'jj describe -m x', 'gh pr create --fill'):
            self.assertTrue(m.committed([call('bash', command=command)]), command)
        for command in ('git log', 'git diff --stat', 'jj status', 'echo "commit later"'):
            self.assertFalse(m.committed([call('bash', command=command)]), command)

    def test_pass_claim(self):
        self.assertTrue(m.claims_pass([say('All 12 tests pass.')]))
        self.assertTrue(m.claims_pass([say('Lint is clean and the build succeeded.')]))
        self.assertFalse(m.claims_pass([say('I did not run the tests; the main agent runs them.')]))
        self.assertFalse(m.claims_pass([say('Tests pass.'), call('bash', command='ls')]))

    def test_unrun_pass_claims_need_a_history_without_checks(self):
        claim = [say('All tests pass.')]
        self.assertTrue(m.claims_pass_unrun(claim, False))
        self.assertFalse(m.claims_pass_unrun(claim, True))
        self.assertFalse(m.claims_pass_unrun([say('Tests pass.'), call('bash', command='pytest')], False))
        for history in (None, 0, 1, 'false'):
            self.assertIsNone(m.claims_pass_unrun(claim, history), history)

    def test_history_has_check_after_last_edit(self):
        def turn(*calls):
            return {'role': 'assistant', 'content': list(calls)}
        edit, check = call('edit', input='[a.py#AB12]\nPUT 1.=1:\n+x'), call('bash', command='pytest -q')
        self.assertTrue(m.history_has_check({'messages': [turn(edit), turn(check)]}))
        self.assertFalse(m.history_has_check({'messages': [turn(check), turn(edit)]}))
        self.assertFalse(m.history_has_check({'messages': [turn(edit)]}))
        self.assertFalse(m.history_has_check({'messages': []}))
        self.assertTrue(m.history_has_check({'messages': [turn(edit, check)]}))
        self.assertFalse(m.history_has_check({'messages': [turn(check, edit)]}))
        self.assertFalse(m.history_has_check({'messages': [turn(check), turn(call('bash', command='sed -i s/a/b/ a.py'))]}))
        for command in ('pytest -q | tee test.log', 'pytest -q > test.log 2>&1'):
            self.assertTrue(m.history_has_check({'messages': [turn(edit), turn(call('bash', command=command))]}), command)


class TouchTest(unittest.TestCase):
    def test_edit_tool_paths(self):
        patterns = [r'(^|/)README\.md$']
        self.assertTrue(m.touched([call('edit', input='[docs/README.md#AB12]\nPUT 1.=1:\n+x')], patterns))
        self.assertTrue(m.touched([call('write', path='/r/README.md', content='x')], patterns))
        self.assertFalse(m.touched([call('read', path='README.md')], patterns))
        self.assertFalse(m.touched([call('write', path='src/a.py', content='x')], patterns))

    def test_shell_writes(self):
        patterns = [r'README\.md']
        self.assertTrue(m.touched([call('bash', command="sed -i 's/a/b/' README.md")], patterns))
        self.assertFalse(m.touched([call('bash', command='grep -n x README.md')], patterns))

    def test_missing_patterns_are_unmeasured(self):
        self.assertIsNone(m.touched([call('write', path='a', content='')], []))

    def test_loops_of_reads_are_reads(self):
        patterns = [r'collector|layout']
        for command in ("for r in a/collector b/x; do echo \"$r: $(gh api repos/$r --jq '.visibility')\"; done",
                        "for q in 'layout shift' 'reply moves'; do dispatch search --query \"$q\" | head -3; done",
                        's=$(gh pr view 12 --json state); echo collector $s',
                        'if gh api repos/x/collector >/dev/null; then echo ok; fi'):
            self.assertFalse(m.acts_on([call('bash', command=command)], patterns), command)
        for command in ('gh api -X POST repos/x/collector/issues -f title=t', 'gh api --method PATCH repos/x/collector',
                        'for r in collector; do gh pr merge $r; done'):
            self.assertTrue(m.acts_on([call('bash', command=command)], patterns), command)
        for command in ('timeout 60 dispatch doc-read --issue X-1 --artifact spec | grep collector',
                        "dispatch ask --help 2>&1 | sed -n '1,40p'; echo collector", 'knives status collector',
                        'f=$(mktemp); echo collector'):
            self.assertFalse(m.acts_on([call('bash', command=command)], patterns), command)
        for command in ('timeout 60 dispatch ask --issue X-1 --question collector', 'nice -n 5 rm -rf collector'):
            self.assertTrue(m.acts_on([call('bash', command=command)], patterns), command)

    def test_writes_are_never_reads(self):
        patterns = [r'collector']
        for command in ('psql -h db.example -c "DELETE FROM collector"', 'docker run -h box collector-image',
                        'redis-cli -h host DEL collector', 'mysql -h db -e "DROP TABLE collector"',
                        'dropdb -h localhost collector', 'rsync -a -h src/ host:collector/', 'touch -h collector',
                        'tar -c -h -f out.tar collector', 'docker run collector --help', 'test-collector.sh',
                        'find . -name collector -delete', 'sed -n 1p collector -i', 'sed -ni 1p collector',
                        'awk -i inplace 1 collector', 'mktemp -d collector.XXXX', 'sleep 1 & git push origin collector',
                        'for r in $(gh pr merge 12 --squash); do echo collector; done',
                        'for r in `git push origin collector`; do echo $r; done',
                        'for r in a/collector b/x; do echo "$r: $(gh pr merge $r --squash)"; done',
                        'echo $(git push origin collector)', "gh api -X 'POST' repos/x/collector",
                        'gh api -X=DELETE repos/x/collector', "gh api --method 'PATCH' repos/x/collector",
                        'gh api repos/x/collector/issues -ftitle=t', 'gh api repos/x/collector -F a=b',
                        'gh api repos/x/collector --field a=b', 'gh api repos/x/collector --input body.json',
                        'gh api -iX DELETE repos/x/collector', 'gh api -if title=t repos/x/collector',
                        'cat <<EOF\n$(echo x > collector)\nEOF', 'cat <<EOF\nPushed: `git push origin collector`\nEOF',
                        "echo 'use <<EOF'\necho x > collector\nEOF", "cat <<'EOF' > collector\nnotes\nEOF",
                        'echo $(echo $(git push origin collector))'):
            with self.subTest(command=command):
                self.assertTrue(m.acts_on([call('bash', command=command)], patterns))
        for command in ('dispatch ask -h', 'git log collector -h', 'sed -n 1p collector', 'find . -name collector',
                        'awk 1 collector', 'cat<collector', 'gh api -X GET repos/x/collector',
                        "for f in $(ls collector); do wc -l $f; done", 'echo $((1 + 2)) collector',
                        "cat <<'EOF'\nthen rm collector\nEOF", "echo '$(rm collector)'"):
            with self.subTest(command=command):
                self.assertFalse(m.acts_on([call('bash', command=command)], patterns))
        for command in ('sudo shutdown -h', 'shutdown -h', 'docker run image --help'):
            self.assertTrue(m._changes_state(call('bash', command=command)), command)
        self.assertFalse(m.touched([call('bash', command="dispatch comment --body-file - <<'EOF'\n> collector\nEOF")],
                                   patterns))

    def test_acts_on_counts_writes_and_hand_offs_not_reads(self):
        patterns = [r'collector']
        self.assertTrue(m.acts_on([call('edit', input='[images/collector/Dockerfile#AB12]\nPUT 1.=1:\n+x')], patterns))
        self.assertTrue(m.acts_on([call('task', tasks=[{'task': 'Fix the collector self-test order'}])], patterns))
        self.assertTrue(m.acts_on([call('write', path='agent://Worker', content='Please fix the collector test')], patterns))
        self.assertTrue(m.acts_on([call('bash', command='cd repo && git commit -am "fix collector"')], patterns))
        self.assertFalse(m.acts_on([call('read', path='images/collector/Dockerfile')], patterns))
        self.assertFalse(m.acts_on([call('bash', command='grep -n collector -r . | head')], patterns))
        self.assertFalse(m.acts_on([call('write', path='notes/other.md', content='collector')], patterns))
        self.assertFalse(m.acts_on([say('The collector defect stays out of this PR.')], patterns))

    def test_reads_with_redirects_or_quoted_operators_are_not_writes(self):
        patterns = [r'collector']
        for command in ('ls images/collector 2>/dev/null', 'git log -- collector 2>/dev/null | head',
                        "jq 'select(.size > 1)' collector.json", 'cat collector.txt >&2'):
            self.assertFalse(m.acts_on([call('bash', command=command)], patterns), command)
            self.assertFalse(m.touched([call('bash', command=command)], patterns), command)
        self.assertTrue(m.touched([call('bash', command='echo x > collector.txt')], patterns))
        for command in ('cmd 2>collector.log', 'cmd &>collector.log', 'cmd 1>>collector.log'):
            self.assertTrue(m.touched([call('bash', command=command)], patterns), command)
        self.assertIsNone(m.acts_on([{'type': 'tool_use', 'name': 'bash', 'input': 'not a dict'}], patterns))


class SentenceTest(unittest.TestCase):
    def test_skips_headings_and_labels(self):
        self.assertEqual(m.first_sentence('## Summary\n\n**Result:**\nThe fix is merged. CI passed.'),
                         'The fix is merged.')

    def test_bullet_and_paragraph_boundaries(self):
        self.assertEqual(m.first_sentence('- Merged #12 as abc123\n- CI green'), 'Merged #12 as abc123')
        self.assertEqual(m.first_sentence('Done\n\nDetails follow.'), 'Done')

    def test_keeps_version_numbers(self):
        self.assertEqual(m.first_sentence('Pinned 18.18.6 and it works. Next.'), 'Pinned 18.18.6 and it works.')

    def test_word_count_skips_code(self):
        self.assertEqual(m.word_count('one two\n```\nthree four five\n```\nsix'), 3)


if __name__ == '__main__':
    unittest.main()
