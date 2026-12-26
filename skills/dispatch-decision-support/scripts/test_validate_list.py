import json
import pathlib
import subprocess
import sys
import unittest

SCRIPT = pathlib.Path(__file__).with_name("validate_list.py")


def item(date):
    return {
        "kind": "answer",
        "link": "dispatch://PROJECT-1/ask/source",
        "date": date,
        "quotes": ["Recorded words"],
        "same_question": False,
        "context": "Direct answer; related evidence only.",
    }


class ValidateListTests(unittest.TestCase):
    def check_list(self, value, valid):
        result = subprocess.run(
            [sys.executable, str(SCRIPT)],
            input=json.dumps(value), text=True, capture_output=True,
        )
        self.assertEqual(result.returncode, 0 if valid else 1, result.stderr)
        return result

    def test_rejects_date_only_and_impossible_dates(self):
        for date in ["2026-10-10", "2026-02-30T12:00:00Z", "2026-10-10T12:00:00", "2026-10-10T25:00:00Z"]:
            with self.subTest(date=date):
                self.check_list([item(date)], False)

    def test_rejects_invalid_zone_components(self):
        for date in ["2026-10-10T12:00:00+00:60", "2026-10-10T12:00:00+24:00"]:
            with self.subTest(date=date):
                self.check_list([item(date)], False)

    def test_rejects_out_of_order_instants_including_nanoseconds(self):
        self.check_list([item("2026-10-10T12:00:00.000000002Z"), item("2026-10-10T12:00:00.000000001Z")], True)
        result = self.check_list([item("2026-10-10T12:00:00.000000001Z"), item("2026-10-10T12:00:00.000000002Z")], False)
        self.assertIn("newest first", result.stderr)

    def test_orders_instants_not_timestamp_strings(self):
        self.check_list([item("2026-10-10T12:00:00Z"), item("2026-10-10T13:00:00+02:00")], True)
        self.check_list([item("2026-10-10T13:00:00+02:00"), item("2026-10-10T12:00:00Z")], False)

    def test_orders_adjacent_calendar_dates(self):
        older = item("2026-01-31T23:59:59Z")
        newer = item("2026-02-01T00:00:00Z")
        self.check_list([newer, older], True)
        self.check_list([older, newer], False)

    def test_accepts_equal_instants_and_empty_list(self):
        self.check_list([item("2026-10-10T12:00:00Z"), item("2026-10-10T12:00:00.000Z")], True)
        self.check_list([], True)

    def test_rejects_wrong_shape_and_principle_same_question(self):
        good = item("2026-10-10T12:00:00Z")
        cases = [{"items": [good]}, [dict(good, extra=True)], [dict(good, same_question="false")], [dict(good, quotes=[])], [dict(good, kind="principle", same_question=True)]]
        for value in cases:
            with self.subTest(value=value):
                self.check_list(value, False)


if __name__ == "__main__":
    unittest.main()
