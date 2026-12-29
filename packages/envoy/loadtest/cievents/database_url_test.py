import unittest

from database_url import in_database


class InDatabase(unittest.TestCase):
    def test_the_path_names_the_run_s_database_and_the_rest_stays(self):
        for given, want in (
            ("postgres://u@h:5432/d?sslmode=disable", "postgres://u@h:5432/run?sslmode=disable"),
            ("postgres://h", "postgres://h/run"),
            ("postgres://h?user=u", "postgres://h/run?user=u"),
            ("postgres://u?name@h/d", "postgres://u?name@h/run"),
            ("postgres://u@[::1]/d%2Fx?application_name=x@y/z", "postgres://u@[::1]/run?application_name=x@y/z"),
            ("postgres://u@h/d?application_name=dbname", "postgres://u@h/run?application_name=dbname"),
        ):
            with self.subTest(given):
                self.assertEqual(in_database(given, "run"), want)

    def test_a_dbname_in_the_query_is_refused(self):
        for given in (
            "postgres://u@h/d?dbname=d",
            "postgres://u?name@h/d?dbname=d",
            "postgres://u@h?sslmode=disable&dbname=d&dbname=e",
            "postgres://u@h/d?sslmode=disable&%64bname=d",
            "postgres://u@h/d?%20dbname%20=d",
        ):
            with self.subTest(given), self.assertRaisesRegex(ValueError, "its query holds dbname"):
                in_database(given, "run")


if __name__ == "__main__":
    unittest.main()
