"""The collector's reads of large signed logs, in a module of their own so each test target stays inside 60 s."""
import subprocess
import sys
import tracemalloc
import unittest
from unittest import mock

from test_collector import HERE, REFUSAL, REPO, CollectorCase


class LargeLogTest(CollectorCase):
    def test_a_refusal_after_17_mib_of_a_signed_log_is_found_without_a_size_cap(self):
        report, calls = self.run_case('large', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'scan', 'signed 11'])
        self.assertEqual(report['unknown_by_reason'], {})
        refusal = '2026-12-30T00:59:51Z ' + REFUSAL
        self.assertEqual([entry['matched_line'] for entry in report['repositories'][REPO]['refusals']], [refusal])
        self.assertEqual(report['job_log_scans_unavailable'], 0)
        self.assertEqual((self.root / 'scanned').stat().st_size, 17 * 1024 ** 2 + len(refusal))

    def test_a_signed_log_line_over_16_mib_is_unknown(self):
        report, calls = self.run_case('long-line', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        self.assertEqual(report['unknown_by_reason'], {'signed job log has a line over 16 MiB': 1})

    def test_a_signed_log_with_over_16_mib_of_rate_limit_lines_is_unknown_and_its_read_keeps_no_more(self):
        report, calls = self.run_case('all-matching', scanner=str(self.root / 'clean-scanner'))
        self.assertEqual(calls, ['api 11', 'broker', 'signed 11'])
        self.assertEqual(report['unknown_by_reason'], {'signed job log has over 16 MiB of rate-limit lines': 1})
        self.assertEqual((report['logs_read'], report['observed_result']), (0, 'UNKNOWN'))
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        # Exactly 16 MiB of rate-limit lines are kept whole; one byte more is over the limit.
        prefix = '2026-12-30T00:59:50Z gh: API rate limit exceeded (HTTP 403) '
        # Lines of 8 KiB keep the test fast; the read's cost is per line.
        lines = [f'{prefix}{index:0{8192 - len(prefix)}d}' for index in range(2 ** 11)]
        self.assertEqual(sum(len(line) for line in lines), 16 * 2 ** 20)
        self.assertEqual(len(collector.log_outcome(lines)['matches']), len(lines))
        lines[-1] += 'x'
        with self.assertRaisesRegex(RuntimeError, '^signed job log has over 16 MiB of rate-limit lines$'):
            collector.log_outcome(lines)
        # The read stops at the limit: 40 MiB of rate-limit lines take under twice the limit at their peak.
        del lines
        tracemalloc.start()
        try:
            with self.assertRaises(RuntimeError):
                collector.log_outcome(f'{prefix}{index:0{8192 - len(prefix)}d}' for index in range(5 * 2 ** 10))
            peak = tracemalloc.get_traced_memory()[1]
        finally:
            tracemalloc.stop()
        self.assertLess(peak, 32 * 2 ** 20)

    def test_a_signed_log_is_read_a_line_at_a_time_up_to_16_mib_and_an_empty_one_is_unknown(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_inputs as inputs
        log = self.root / 'log'
        # Whitespace is Unicode's: a no-break space, a line separator and an ideographic space are no content.
        for body in (b'', b'\n', b' \r\n\t\n', '\u00a0\n\u2028\u3000\r\n'.encode()):
            log.write_bytes(body)
            with self.assertRaisesRegex(RuntimeError, '^signed job log is empty$'):
                list(inputs.signed_log_lines(log))
        # A line of exactly 16 MiB is whole, ended by LF, by CRLF or by the log's end; one byte more is not.
        limit = 16 * 1024 ** 2
        for body, lengths in ((b'x' * limit + b'\nlast\n', [5, limit, 4]), (b'x' * limit + b'\r\nlast\n', [5, limit, 4]),
                              (b'x' * limit, [5, limit])):
            log.write_bytes(b'first\r\n' + body)
            self.assertEqual([len(line) for line in inputs.signed_log_lines(log)], lengths)
            log.write_bytes(b'first\n' + body.replace(b'x' * limit, b'x' * (limit + 1)))
            with self.assertRaisesRegex(RuntimeError, '^signed job log has a line over 16 MiB$'):
                list(inputs.signed_log_lines(log))
        # A bare CR is no line end for the bound: 16 MiB and a CR at the log's end, or before more text, is over it.
        for body in (b'x' * limit + b'\r', b'x' * limit + b'\rnext\n'):
            log.write_bytes(b'first\n' + body)
            with self.assertRaisesRegex(RuntimeError, '^signed job log has a line over 16 MiB$'):
                list(inputs.signed_log_lines(log))
        # An 8 MiB log of short lines is never held whole.
        log.write_bytes((b'2026-12-30T00:59:50Z ' + b'x' * 106 + b'\n') * (8 * 8192))
        tracemalloc.start()
        try:
            lines = sum(1 for _ in inputs.signed_log_lines(log))
            peak = tracemalloc.get_traced_memory()[1]
        finally:
            tracemalloc.stop()
        self.assertEqual(lines, 8 * 8192)
        self.assertLess(peak, 2 ** 20)

    def test_the_scanner_gets_one_more_second_per_mib_of_log(self):
        sys.path.insert(0, str(HERE))
        import actions_refusal_collector as collector
        timeouts = []

        def download(location, path):
            path.write_bytes((b'2026-12-30T00:59:50Z ' + b'x' * 1002 + b'\n') * (17 * 1024))

        def scan(args, **options):
            timeouts.append(options['timeout'])
            return subprocess.CompletedProcess(args, 0, b'{"records": [], "complete": true}', b'')

        with mock.patch.object(collector, 'ROOT', self.root), mock.patch.object(collector, 'SCANNER', 'scanner'), \
                mock.patch.object(collector.base, 'download_signed_actions_log', download), \
                mock.patch.object(subprocess, 'run', scan):
            outcome = collector.read_signed_outcome('https://fixture.actions.githubusercontent.com/log', {REPO})
        self.assertEqual((outcome['dispatch_scan_complete'], timeouts), (True, [15 + 17]))
        self.assertEqual(list(self.root.glob('scratch/*')), [])


if __name__ == '__main__':
    unittest.main()
