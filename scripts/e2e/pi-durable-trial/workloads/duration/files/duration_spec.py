import unittest

from duration import seconds


class DurationTest(unittest.TestCase):
    def test_one_part(self):
        self.assertEqual(seconds("90s"), 90)
        self.assertEqual(seconds("5m"), 300)
        self.assertEqual(seconds("1h"), 3600)

    def test_two_parts(self):
        self.assertEqual(seconds("1h30m"), 5400)

    def test_no_duration(self):
        for text in ["", "5", "m", "5x"]:
            with self.subTest(text=text), self.assertRaises(ValueError):
                seconds(text)


if __name__ == "__main__":
    unittest.main()
