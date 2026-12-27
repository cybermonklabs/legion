import unittest

from ranges import join


class JoinTest(unittest.TestCase):
    def test_apart(self):
        self.assertEqual(join([(1, 2), (5, 6)]), [(1, 2), (5, 6)])

    def test_touching(self):
        self.assertEqual(join([(1, 3), (4, 6)]), [(1, 6)])

    def test_any_order(self):
        self.assertEqual(join([(5, 6), (1, 2)]), [(1, 2), (5, 6)])


if __name__ == "__main__":
    unittest.main()
