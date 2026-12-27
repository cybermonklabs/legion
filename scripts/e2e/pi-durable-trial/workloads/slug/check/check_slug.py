import unittest

from slug import slug


class HeldBackSlugTest(unittest.TestCase):
    def test_cases_the_issue_does_not_name(self):
        for title, want in {
            "A -- B": "a-b",
            "Q3: plan (v2)": "q3-plan-v2",
            "--": "",
            "tab\tand\nline": "tab-and-line",
        }.items():
            with self.subTest(title=title):
                self.assertEqual(slug(title), want)


if __name__ == "__main__":
    unittest.main()
