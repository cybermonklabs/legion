import unittest

from duration import seconds


class HeldBackDurationTest(unittest.TestCase):
    def test_more_durations(self):
        for text, want in {"2h": 7200, "1h1m1s": 3661, "3h5s": 10805, "0m": 0, "10m30s": 630}.items():
            with self.subTest(text=text):
                self.assertEqual(seconds(text), want)

    def test_more_texts_that_are_no_duration(self):
        for text in ["30m1h", "1h1h", "1h 30m", "-5m", "1.5h", "5m ", "h", "1d"]:
            with self.subTest(text=text), self.assertRaises(ValueError):
                seconds(text)


if __name__ == "__main__":
    unittest.main()
