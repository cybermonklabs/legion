import unittest

import ci_run_reading


class Reading(unittest.TestCase):
    def test_reads(self):
        self.assertTrue(ci_run_reading.read())
