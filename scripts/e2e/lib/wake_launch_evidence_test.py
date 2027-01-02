import copy
import unittest

from wake_launch_evidence import check_trace


SELECTED_BUILD = "1" * 40
EARLIER_BUILD = "2" * 40
AUTHORITY = {"issue": "TEST-12", "task": "write", "attempt": "attempt-1", "launch": 1, "binding": "binding-1"}


def event(kind, second, **fields):
    return {"kind": kind, "at": f"2027-01-01T00:00:{second:02d}Z", **AUTHORITY, **fields}


def trace():
    return {
        "commit": SELECTED_BUILD,
        "events": [
            event("confirmation", 1),
            event("process-start", 2, process="process-1", provider="provider-1"),
            event("registration", 3, session="session-1", process="process-1"),
            event("first-work", 4, session="session-1", process="process-1", provider="provider-1", reused=False),
        ],
    }


class WakeLaunchEvidenceTest(unittest.TestCase):
    def test_separately_matches_process_start_and_first_work(self):
        self.assertEqual(check_trace(trace(), SELECTED_BUILD), {"starts": 1, "first_turns": 1})

    def test_rejects_an_earlier_build_even_with_the_same_evidence(self):
        data = trace()
        data["commit"] = EARLIER_BUILD
        with self.assertRaisesRegex(ValueError, "tested build.*selected build"):
            check_trace(data, SELECTED_BUILD)

    def test_rejects_positional_launches_despite_the_same_observed_rate(self):
        data = trace()
        data["effective_rate"] = 0
        data["events"] = [record for record in data["events"] if record["kind"] != "confirmation"]
        for record in data["events"]:
            record.pop("task")
            record.pop("attempt")
        with self.assertRaisesRegex(ValueError, "process-start.*missing task"):
            check_trace(data, SELECTED_BUILD)

    def test_rejects_a_start_without_prior_confirmation(self):
        for altered in (None, event("confirmation", 5), {**event("confirmation", 1), "attempt": "another-attempt"}):
            with self.subTest(altered=altered):
                data = trace()
                data["events"][:1] = [altered] if altered else []
                with self.assertRaisesRegex(ValueError, "process-start.*no prior confirmation"):
                    check_trace(data, SELECTED_BUILD)

    def test_rejects_work_without_matching_registered_session(self):
        for altered in (None, event("registration", 5, process="process-1", session="session-1"),
                        event("registration", 3, process="process-1", session="other"),
                        event("registration", 3, process="other", session="session-1")):
            with self.subTest(altered=altered):
                data = trace()
                data["events"][2:3] = [altered] if altered else []
                with self.assertRaisesRegex(ValueError, "first-work.*no prior matching registration"):
                    check_trace(data, SELECTED_BUILD)

    def test_reused_process_has_its_own_binding_and_registration(self):
        data = trace()
        next_launch = [
            event("confirmation", 5),
            event("registration", 6, session="session-1", process="process-1"),
            event("first-work", 7, session="session-1", process="process-1", provider="provider-1", reused=True),
        ]
        for record in next_launch:
            record.update(task="verify", attempt="attempt-2", binding="binding-2")
        data["events"].extend(next_launch)
        self.assertEqual(check_trace(data, SELECTED_BUILD), {"starts": 1, "first_turns": 2})
        bad = copy.deepcopy(data)
        bad["events"][5]["binding"] = "binding-1"
        with self.assertRaisesRegex(ValueError, "first-work.*no prior matching registration"):
            check_trace(bad, SELECTED_BUILD)

    def test_rejects_an_unmatched_first_turn_with_a_valid_registration(self):
        data = trace()
        del data["events"][1]
        with self.assertRaisesRegex(ValueError, "first-work.*no prior matching process-start"):
            check_trace(data, SELECTED_BUILD)

    def test_rejects_a_second_start_or_first_turn_for_one_launch(self):
        for kind, index in (("process-start", 1), ("first-work", 3)):
            with self.subTest(kind=kind):
                data = trace()
                data["events"].append(data["events"][index].copy())
                with self.assertRaisesRegex(ValueError, f"duplicate {kind}"):
                    check_trace(data, SELECTED_BUILD)


if __name__ == "__main__":
    unittest.main()
