import unittest
from pathlib import Path

from ranges import join


class HeldBackJoinTest(unittest.TestCase):
    def test_more_ranges(self):
        for given, want in [
            ([], []),
            ([(1, 9), (2, 3)], [(1, 9)]),
            ([(7, 8), (1, 3), (4, 6)], [(1, 8)]),
            ([(1, 1), (1, 1)], [(1, 1)]),
            ([(1, 2), (4, 5)], [(1, 2), (4, 5)]),
        ]:
            with self.subTest(given=given):
                before = list(given)
                self.assertEqual(join(given), want)
                self.assertEqual(given, before)

    def test_the_change_list_has_one_new_line(self):
        lines = Path("CHANGES.md").read_text().rstrip("\n").split("\n")
        self.assertEqual(lines[:4], ["# Changes", "", "- `join` takes a list of pairs.", "- `join` returns a new list."])
        self.assertEqual(len([line for line in lines[4:] if line.strip()]), 1)


if __name__ == "__main__":
    unittest.main()
