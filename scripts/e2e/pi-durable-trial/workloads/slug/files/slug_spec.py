import unittest

from slug import slug


class SlugTest(unittest.TestCase):
    def test_one_word(self):
        self.assertEqual(slug("Notes"), "notes")

    def test_two_spaces(self):
        self.assertEqual(slug("Release  notes"), "release-notes")

    def test_punctuation_at_the_ends(self):
        self.assertEqual(slug(" Draft! "), "draft")


if __name__ == "__main__":
    unittest.main()
