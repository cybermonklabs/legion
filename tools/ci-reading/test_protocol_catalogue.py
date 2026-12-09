"""Pin the ordered API42 case/component/operation inventory before integration.

The separate inventory contains ONLY case IDs, ordered component lists and
operations. It was extracted from the authoritative catalogue independently
of the neutralizer. It contains no member paths, source references, digests,
input bytes or expected outcomes. Neither side is sorted before comparison.
"""

from collections import Counter
import json
import os
from pathlib import Path
import unittest


HERE = Path(__file__).resolve().parent
INVENTORY = HERE / "testdata" / "protocol-case-inventory.json"
COMPONENTS = ("producer", "pod", "replay", "runtime")
COMPONENT_COUNTS = {"producer": 476, "pod": 206, "replay": 319, "runtime": 123}
OPERATION_COUNTS = {
    "canonical_connections": 16,
    "check_proof_receipt": 40,
    "demand_shape": 41,
    "family_arithmetic": 12,
    "field_schema": 124,
    "invocation_multiset": 36,
    "journal_progress": 69,
    "not_released_evidence": 15,
    "operational_derivation": 43,
    "population_binding": 75,
    "private_selector_assignment": 12,
    "report_history": 14,
    "sole_health_receipt": 21,
    "weekly_completion": 13,
}


def _pairs(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate JSON member: {key}")
        result[key] = value
    return result


def _constant(token):
    raise ValueError(f"non-finite JSON number: {token}")


def _load(path):
    return json.loads(path.read_bytes().decode("utf-8", errors="strict"),
                      object_pairs_hook=_pairs, parse_constant=_constant)


class ProtocolCatalogueTests(unittest.TestCase):
    def test_declared_case_component_matrix(self):
        value = os.environ.get("API42_NEUTRAL_CATALOGUE")
        self.assertTrue(value, "required neutral input is absent: API42_NEUTRAL_CATALOGUE")
        catalogue_path = Path(value)
        self.assertTrue(catalogue_path.is_file(), "selected neutral catalogue does not exist")
        inventory = _load(INVENTORY)
        self.assertEqual(set(inventory), {"schema_version", "cases"})
        self.assertEqual(inventory["schema_version"], 1)
        expected = inventory["cases"]
        self.assertEqual(len(expected), 531)
        expected_ids = [case["case_id"] for case in expected]
        self.assertEqual(len(set(expected_ids)), 531)
        component_counts, operation_counts = Counter(), Counter()
        for case in expected:
            self.assertEqual(set(case), {"case_id", "components", "operation"})
            self.assertRegex(case["case_id"], r"^[a-z0-9-]+$")
            components = case["components"]
            self.assertTrue(components)
            self.assertEqual(components, [component for component in COMPONENTS if component in components])
            component_counts.update(components)
            operation_counts.update([case["operation"]])
        self.assertEqual(component_counts, COMPONENT_COUNTS)
        self.assertEqual(operation_counts, OPERATION_COUNTS)
        self.assertEqual(sum(component_counts.values()), 1124)

        catalogue = _load(catalogue_path)
        actual = [{"case_id": case["case_id"], "components": case["components"],
                   "operation": case["operation"]} for case in catalogue["cases"]]
        # Full ordered equality catches omitted/extra/repeated/reordered cases,
        # components and operations, rather than just matching aggregate counts.
        self.assertEqual(actual, expected)
        expected_pairs = [(case["case_id"], component, case["operation"])
                          for case in expected for component in case["components"]]
        actual_pairs = [(case["case_id"], component, case["operation"])
                        for case in actual for component in case["components"]]
        self.assertEqual(len(set(actual_pairs)), 1124)
        self.assertEqual(actual_pairs, expected_pairs)
        for case in catalogue["cases"]:
            with self.subTest(case_id=case["case_id"]):
                member = case["member"]
                self.assertFalse(member.startswith("/"))
                self.assertNotIn("..", member.split("/"))
                self.assertNotIn("\\", member)
                wrapper = _load(catalogue_path.parent / member)
                self.assertEqual(
                    {key: wrapper[key] for key in ("case_id", "components", "operation")},
                    {key: case[key] for key in ("case_id", "components", "operation")},
                )


if __name__ == "__main__":
    unittest.main()
