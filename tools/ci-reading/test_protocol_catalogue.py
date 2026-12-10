"""Pin the ordered API42 case/component/operation inventory before integration.

The separate inventory contains ONLY case IDs, ordered component lists and
operations. It was extracted from the authoritative catalogue independently
of the neutralizer. It contains no member paths, source references, digests,
input bytes or expected outcomes. Neither side is sorted before comparison.

OracleKernelTests checks the offline oracle's shared kernel. OracleCLITests
checks native v5 examples, retained operational pairs and repository inventory.
The nine imported helper classes expose each operation family's tests here.
FieldSchemaCases runs all 124 field_schema cases and the corpus negative
controls. API42_NEUTRAL_CATALOGUE must name the committed neutral catalogue.
Mutation controls copy its tree with cp -al under tempfile's directory and
replace each edited hard link with a new file, leaving the source unchanged.
"""

from collections import Counter
import copy
from decimal import Decimal
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True

from api42_oracle import kernel  # noqa: E402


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


ORACLE = HERE / "api-protocol-oracle.py"
DRAFT = "https://json-schema.org/draft/2020-12/schema"
TEST_BASE = "https://schemas.example.invalid/oracle-test/"
# RFC 8785, Appendix B: binary64 bit patterns and their ECMAScript JSON forms.
RFC8785_APPENDIX_B = (
    ("0000000000000000", "0"), ("8000000000000000", "0"), ("0000000000000001", "5e-324"),
    ("8000000000000001", "-5e-324"), ("7fefffffffffffff", "1.7976931348623157e+308"),
    ("ffefffffffffffff", "-1.7976931348623157e+308"), ("4340000000000000", "9007199254740992"),
    ("c340000000000000", "-9007199254740992"), ("4430000000000000", "295147905179352830000"),
    ("44b52d02c7e14af5", "9.999999999999997e+22"), ("44b52d02c7e14af6", "1e+23"),
    ("44b52d02c7e14af7", "1.0000000000000001e+23"), ("444b1ae4d6e2ef4e", "999999999999999700000"),
    ("444b1ae4d6e2ef4f", "999999999999999900000"), ("444b1ae4d6e2ef50", "1e+21"),
    ("3eb0c6f7a0b5ed8c", "9.999999999999997e-7"), ("3eb0c6f7a0b5ed8d", "0.000001"),
    ("41b3de4355555553", "333333333.3333332"), ("41b3de4355555554", "333333333.33333325"),
    ("41b3de4355555555", "333333333.3333333"), ("41b3de4355555556", "333333333.3333334"),
    ("41b3de4355555557", "333333333.33333343"), ("becbf647612f3696", "-0.0000033333333333333333"),
    ("43143ff3c1cb0959", "1424953923781206.2"),
)
# Appendix B's NaN and Infinity rows, and negative infinity: no JSON form.
RFC8785_OUT_OF_RANGE = ("7fffffffffffffff", "7ff0000000000000", "fff0000000000000")


def _sha(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def _binary64(bits):
    return struct.unpack(">d", bytes.fromhex(bits))[0]


def _neutral_catalogue(test):
    value = os.environ.get("API42_NEUTRAL_CATALOGUE")
    test.assertTrue(value, "API42_NEUTRAL_CATALOGUE is not set: it names the neutral catalogue.json")
    path = Path(value).resolve()
    test.assertTrue(path.is_file(), f"API42_NEUTRAL_CATALOGUE is not a file: {value}")
    return path


def _oracle(*args):
    return subprocess.run(
        [sys.executable, "-B", str(ORACLE), *args],
        capture_output=True, text=True, timeout=150, check=False,
    )


class NeutralCopy:
    """A copy of the neutral tree made of hard links; edited files become new files."""

    def __init__(self, test, catalogue):
        tree = catalogue.parent.parent
        scratch = tempfile.mkdtemp(prefix="api42-oracle-test-")
        test.addCleanup(shutil.rmtree, scratch)
        self.tree = Path(scratch) / tree.name
        subprocess.run(["cp", "-al", str(tree), str(self.tree)], check=True)
        self.original = catalogue.parent
        self.bundle = self.tree / catalogue.relative_to(tree).parent
        self.catalogue = self.bundle / catalogue.name
        self.test = test

    def read(self, member):
        return (self.bundle / member).read_bytes()

    def replace(self, member, data):
        path = self.bundle / member
        original = self.original / member
        path.unlink()
        path.write_bytes(data)
        self.test.assertNotEqual(path.stat().st_ino, original.stat().st_ino)

    def add(self, member, data):
        path = self.bundle / member
        self.test.assertFalse(path.exists(), member)
        path.write_bytes(data)

    def rebind_wrapper(self, catalogue, index, wrapper):
        """Write a changed wrapper and bind its new digest in cases[] and source_files[]."""
        member = catalogue["cases"][index]["member"]
        data = (json.dumps(wrapper, ensure_ascii=False, indent=2) + "\n").encode("utf-8")
        self.replace(member, data)
        catalogue["cases"][index]["digest"] = _sha(data)
        for source in catalogue["source_files"]:
            if source["member"] == member:
                source["digest"] = _sha(data)

    def write_catalogue(self, catalogue):
        self.replace("catalogue.json", (json.dumps(catalogue, ensure_ascii=False, indent=2) + "\n").encode("utf-8"))


def _registry(**defs):
    document = {"$schema": DRAFT, "$id": TEST_BASE + "t.schema.json", "$defs": defs}
    other = {
        "$schema": DRAFT,
        "$id": TEST_BASE + "other.schema.json",
        "$defs": {"Id": {"type": "string", "pattern": "^[1-9][0-9]*$"}},
    }
    return kernel.SchemaRegistry({document["$id"]: document, other["$id"]: other})


def _expected(outcome="accept", reasons=(), item_states=(), observations=()):
    return {
        "outcome": outcome,
        "reasons": [{"code": code, "item_id": item} for code, item in reasons],
        "item_states": [dict(row) for row in item_states],
        "observations": [{"name": name, "value": value} for name, value in observations],
    }


class OracleKernelTests(unittest.TestCase):
    def test_strict_json_defects(self):
        cases = [
            (b'{"a":1,"a":2}', "duplicate_key", "a"),
            (b'{"x":{"b":true,"b":true}}', "duplicate_key", "b"),
            (b'[NaN]', "non_finite_number", "NaN"),
            (b'{"v":Infinity}', "non_finite_number", "Infinity"),
            (b'-Infinity', "non_finite_number", "-Infinity"),
            (b'"\xff"', "invalid_utf8", None),
            (b'"\xed\xa0\x80"', "invalid_utf8", None),
            (b'{', "syntax", None),
            (b'1 2', "syntax", None),
            (b"{'a':1}", "syntax", None),
            (b'\xef\xbb\xbf{}', "syntax", None),
            (b'[1,]', "syntax", None),
        ]
        for data, kind, detail in cases:
            with self.subTest(data=data):
                with self.assertRaises(kernel.JSONDefect) as caught:
                    kernel.strict_loads(data)
                self.assertEqual(caught.exception.kind, kind)
                if detail is not None:
                    self.assertEqual(caught.exception.detail, detail)
        value = kernel.strict_loads(b'{"id":"9007199254741001","n":9007199254741001,"f":1.25,"e":1e400}')
        self.assertEqual(value["id"], "9007199254741001")
        self.assertIs(type(value["n"]), int)
        self.assertEqual(value["n"], 9007199254741001)
        self.assertEqual(value["f"], Decimal("1.25"))
        self.assertEqual(value["e"], Decimal("1e400"))

    def test_rfc8785_vectors(self):
        # RFC 8785, section 3.2.3: keys sort by UTF-16 code units, so U+1F600
        # (D83D DE00) precedes U+FB33 although its code point is larger.
        value = {
            "\u20ac": "Euro Sign", "\r": "Carriage Return", "\ufb33": "Hebrew Letter Dalet With Dagesh",
            "1": "One", "\U0001f600": "Emoji: Grinning Face", "\u0080": "Control",
            "\u00f6": "Latin Small Letter O With Diaeresis",
        }
        expected = (
            '{"\\r":"Carriage Return","1":"One","\u0080":"Control",'
            '"\u00f6":"Latin Small Letter O With Diaeresis","\u20ac":"Euro Sign",'
            '"\U0001f600":"Emoji: Grinning Face","\ufb33":"Hebrew Letter Dalet With Dagesh"}'
        ).encode("utf-8")
        self.assertEqual(kernel.canonical_json(value), expected)
        self.assertEqual(
            kernel.canonical_json({"s": "\"\\\b\f\n\r\t\x00\x1f\x7f\u2028/"}),
            b'{"s":"\\"\\\\\\b\\f\\n\\r\\t\\u0000\\u001f\x7f\xe2\x80\xa8/"}',
        )
        self.assertEqual(
            kernel.canonical_json({"run_id": "9007199254741001", "run_attempt": 1, "ok": True, "none": None, "a": [2, -3]}),
            b'{"a":[2,-3],"none":null,"ok":true,"run_attempt":1,"run_id":"9007199254741001"}',
        )
        self.assertEqual(kernel.canonical_json(2**53 - 1), b"9007199254740991")
        self.assertEqual(kernel.canonical_json(-(2**53 - 1)), b"-9007199254740991")
        for refused in ("\ud800", {1: "a"}, {"\udc00": 1}, object()):
            with self.subTest(refused=refused):
                with self.assertRaises(kernel.CanonicalizationError):
                    kernel.canonical_json(refused)
        self.assertEqual(kernel.sha256_digest(b""), "sha256:" + hashlib.sha256(b"").hexdigest())
        self.assertEqual(kernel.canonical_digest({"b": 1, "a": 2}), _sha(b'{"a":2,"b":1}'))

    def test_rfc8785_appendix_b_numbers(self):
        for bits, text in RFC8785_APPENDIX_B:
            with self.subTest(bits=bits):
                self.assertEqual(kernel.canonical_json(_binary64(bits)), text.encode("ascii"))
        for bits in RFC8785_OUT_OF_RANGE:
            with self.subTest(bits=bits):
                with self.assertRaises(kernel.CanonicalizationError):
                    kernel.canonical_json({"matrix": [1, _binary64(bits)]})

    def test_rfc8785_numbers_round_to_binary64(self):
        # RFC 8785, section 3.2.2: numbers are subject to rounding. An int or a
        # Decimal becomes the nearest binary64 value, ties to even, as in
        # ECMAScript's JSON.parse; one that rounds to an infinity has no form.
        rows = [
            (2**53, "9007199254740992"), (2**53 + 1, "9007199254740992"), (-(2**53 + 3), "-9007199254740996"),
            (9007199254741001, "9007199254741000"), (2**68, "295147905179352830000"), (10**21 - 1, "1e+21"),
            (2**1024 - 2**970 - 1, "1.7976931348623157e+308"), (Decimal("333333333.33333329"), "333333333.3333333"),
            (Decimal("1424953923781206.25"), "1424953923781206.2"), (Decimal("-0.0"), "0"), (Decimal("4.50"), "4.5"),
            (Decimal("1E30"), "1e+30"), (Decimal("1E21"), "1e+21"), (Decimal("100.0"), "100"),
            (Decimal("0.000001"), "0.000001"), (Decimal("1e-7"), "1e-7"), (Decimal("-1.5e300"), "-1.5e+300"),
            (Decimal("1.7976931348623158e308"), "1.7976931348623157e+308"), (Decimal("1e-400"), "0"),
            (Decimal("-1e-400"), "0"),
        ]
        for value, text in rows:
            with self.subTest(value=value):
                self.assertEqual(kernel.canonical_json(value), text.encode("ascii"))
        for refused in (2**1024 - 2**970, -(2**1024), Decimal("1e309"), Decimal("-1.7976931348623159e308"),
                        Decimal("NaN"), Decimal("-sNaN"), Decimal("Infinity"), float("nan"), -float("inf")):
            with self.subTest(refused=refused):
                with self.assertRaises(kernel.CanonicalizationError):
                    kernel.canonical_json([refused])

    def test_rfc8785_section_3_2_2_sample(self):
        data = rb'''{
  "numbers": [333333333.33333329, 1E30, 4.50,
              2e-3, 0.000000000000000000000000001],
  "string": "\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/",
  "literals": [null, true, false]
}'''
        expected = ('{"literals":[null,true,false],"numbers":[333333333.3333333,1e+30,4.5,0.002,1e-27],"string":"\u20ac$'
                    r'''\u000f\nA'B\"\\\\\"/"}''').encode("utf-8")
        self.assertEqual(kernel.canonical_json(kernel.strict_loads(data)), expected)

    def test_numeric_matrix_keeps_decimal_string_ids(self):
        data = (b'{"repository_id":"9007199254740993","matrix":[{"run_id":"18446744073709551615","run_attempt":2,'
                b'"cells":[[0.1,-0.0,2.50,1E21],[1e-7,0.000001,-1.5e300,9007199254740993]]}],"scale":100.0}')
        expected = (b'{"matrix":[{"cells":[[0.1,0,2.5,1e+21],[1e-7,0.000001,-1.5e+300,9007199254740992]],'
                    b'"run_attempt":2,"run_id":"18446744073709551615"}],"repository_id":"9007199254740993","scale":100}')
        parsed = kernel.strict_loads(data)
        self.assertEqual(kernel.canonical_json(parsed), expected)
        self.assertEqual(kernel.canonical_digest(parsed), _sha(expected))
        built = {"scale": 100.0, "repository_id": "9007199254740993", "matrix": [{
            "run_attempt": 2, "run_id": "18446744073709551615",
            "cells": [[0.1, -0.0, 2.5, 1e21], [1e-7, 1e-6, -1.5e300, 9007199254740993]],
        }]}
        self.assertEqual(kernel.canonical_json(built), expected)
        self.assertEqual(parsed["repository_id"], "9007199254740993")
        self.assertEqual(parsed["matrix"][0]["run_id"], "18446744073709551615")

    def test_canonical_numbers_are_fixed_points(self):
        # Canonical bytes parse back to a value with the same canonical bytes. Some
        # outputs are integer spellings beyond 2**53 - 1, which strict_loads reads
        # as an exact int; that int must round to the same binary64 value.
        unsafe = []
        for bits, text in RFC8785_APPENDIX_B:
            with self.subTest(bits=bits):
                first = kernel.canonical_json(_binary64(bits))
                parsed = kernel.strict_loads(first)
                self.assertEqual(kernel.canonical_json(parsed), first)
                self.assertEqual(first, text.encode("ascii"))
                if type(parsed) is int and abs(parsed) > 2**53 - 1:
                    unsafe.append(text)
        self.assertEqual(unsafe, ["9007199254740992", "-9007199254740992", "295147905179352830000",
                                  "999999999999999700000", "999999999999999900000"])

    def test_reason_normalization(self):
        reasons = kernel.normalize_reasons([
            ("source_coverage", None), ("cost_unknown", "item-2"), ("cost_unknown", None),
            ("cost_unknown", "item-10"), ("cost_unknown", "item-2"), kernel.Reason("cost_unknown", None),
        ])
        self.assertEqual(reasons, (
            kernel.Reason("cost_unknown", None), kernel.Reason("cost_unknown", "item-10"),
            kernel.Reason("cost_unknown", "item-2"), kernel.Reason("source_coverage", None),
        ))
        result = kernel.Result("incomplete", reasons=[("b", "item-1"), ("a", "item-1")])
        self.assertEqual(result.to_expected_form()["reasons"],
                         [{"code": "a", "item_id": "item-1"}, {"code": "b", "item_id": "item-1"}])

    def test_validator_keyword_families(self):
        registry = _registry(
            Int={"type": "integer"},
            Num={"type": "number"},
            Union={"type": ["string", "null"]},
            Ref={"$ref": "#/$defs/Int"},
            Other={"$ref": "other.schema.json#/$defs/Id"},
            Escaped={"$ref": "#/$defs/a~1b"},
            **{"a/b": {"const": "slash"}},
            Closed={"type": "object", "properties": {"a": {"type": "integer"}}, "required": ["a"],
                    "additionalProperties": False},
            Typed={"type": "object", "additionalProperties": {"type": "boolean"}},
            Const={"const": 1},
            Enum={"enum": [False, "x", None]},
            Items={"type": "array", "prefixItems": [{"type": "string"}], "items": {"type": "integer"}},
            Bounds={"type": "array", "minItems": 1, "maxItems": 2},
            Contains={"type": "array", "contains": {"const": 1}, "minContains": 2, "maxContains": 3},
            Unique={"type": "array", "uniqueItems": True},
            Length={"type": "string", "minLength": 2},
            Pattern={"type": "string", "pattern": "^ab$"},
            Dot={"type": "string", "pattern": "^a.b$"},
            Space={"type": "string", "pattern": "^[^/\\s]+$"},
            Range={"minimum": 1, "maximum": 3},
            AnyOf={"anyOf": [{"type": "integer"}, {"type": "string"}]},
            AllOf={"allOf": [{"minimum": 0}, {"maximum": 5}]},
            OneOf={"oneOf": [{"type": "integer"}, {"minimum": 0}]},
            Not={"not": {"type": "string"}},
            Cond={"if": {"properties": {"k": {"const": "a"}}, "required": ["k"]},
                  "then": {"required": ["a"]}, "else": {"required": ["b"]}},
            Date={"type": "string", "format": "date"},
            DateTime={"type": "string", "format": "date-time"},
            Uuid={"type": "string", "format": "uuid"},
            Never=False,
            Always=True,
        )
        rows = [
            ("Int", 3, True), ("Int", True, False), ("Int", "3", False), ("Int", Decimal("2.0"), True),
            ("Int", Decimal("2.5"), False), ("Num", Decimal("2.5"), True), ("Num", False, False),
            ("Union", None, True), ("Union", "s", True), ("Union", 1, False),
            ("Ref", 1, True), ("Ref", "1", False), ("Other", "12", True), ("Other", "012", False),
            ("Escaped", "slash", True), ("Escaped", "other", False),
            ("Closed", {"a": 1}, True), ("Closed", {}, False), ("Closed", {"a": 1, "b": 2}, False),
            ("Closed", {"a": "1"}, False), ("Closed", [], False),
            ("Typed", {"x": True}, True), ("Typed", {"x": 1}, False),
            ("Const", 1, True), ("Const", Decimal("1.0"), True), ("Const", True, False),
            ("Enum", False, True), ("Enum", 0, False), ("Enum", None, True), ("Enum", "y", False),
            ("Items", ["a", 1, 2], True), ("Items", [1], False), ("Items", ["a", "b"], False),
            ("Bounds", [1], True), ("Bounds", [], False), ("Bounds", [1, 2, 3], False),
            ("Contains", [1, 1], True), ("Contains", [1, 2], False), ("Contains", [1, 1, 1, 1], False),
            ("Contains", [True, True, 1], False),
            ("Unique", [1, True, "1"], True), ("Unique", [1, Decimal("1.0")], False),
            ("Unique", [{"a": 1}, {"a": 1}], False),
            ("Length", "\U0001f600\U0001f600", True), ("Length", "\U0001f600", False),
            ("Pattern", "ab", True), ("Pattern", "ab\n", False),
            ("Dot", "a-b", True), ("Dot", "a\nb", False), ("Dot", "a\u2028b", False),
            ("Space", "ab", True), ("Space", "a\u00a0b", False), ("Space", "a\ufeffb", False),
            ("Range", 1, True), ("Range", 3, True), ("Range", 0, False), ("Range", 4, False), ("Range", "9", True),
            ("AnyOf", "s", True), ("AnyOf", None, False), ("AllOf", 5, True), ("AllOf", 6, False),
            ("OneOf", -1, True), ("OneOf", 1, False), ("OneOf", Decimal("0.5"), True),
            ("OneOf", Decimal("-1.5"), False),
            ("Not", 1, True), ("Not", "s", False),
            ("Cond", {"k": "a", "a": 1}, True), ("Cond", {"k": "a", "b": 1}, False),
            ("Cond", {"k": "z", "b": 1}, True), ("Cond", {"k": "z", "a": 1}, False),
            ("Date", "2024-02-29", True), ("Date", "2023-02-29", False), ("Date", "2024-13-01", False),
            ("DateTime", "2026-12-04T01:00:00Z", True), ("DateTime", "2026-12-04T01:00:00.25+05:30", True),
            ("DateTime", "1998-12-31T23:59:60Z", True), ("DateTime", "1998-12-31T22:59:60Z", False),
            ("DateTime", "2026-02-30T01:00:00Z", False), ("DateTime", "2026-12-04T24:00:00Z", False),
            ("DateTime", "2026-12-04 01:00:00Z", False),
            ("Uuid", "2d9b4b4e-7f3c-5a1e-9a8b-0c1d2e3f4a5b", True), ("Uuid", "2d9b4b4e7f3c5a1e9a8b0c1d2e3f4a5b", False),
            ("Never", 1, False), ("Always", {"any": [1]}, True),
        ]
        for name, instance, valid in rows:
            with self.subTest(schema=name, instance=instance):
                self.assertEqual(registry.is_valid(instance, TEST_BASE + "t.schema.json#/$defs/" + name), valid)
                self.assertEqual(registry.first_error(instance, "t.schema.json#/$defs/" + name) is None, valid)

    def test_validator_refuses_unknown_keywords_formats_and_references(self):
        for schema in ({"maxLength": 3}, {"format": "email"}, {"$ref": "missing.schema.json"},
                       {"$ref": "#/$defs/Absent"}, {"pattern": "\\p{L}"}):
            with self.subTest(schema=schema):
                with self.assertRaises(kernel.SchemaError):
                    _registry(Bad=schema)
        registry = _registry(Ok={"type": "string"})
        with self.assertRaises(kernel.SchemaError):
            registry.is_valid("x", TEST_BASE + "absent.schema.json")

    def test_format_annotation_mode_ignores_formats(self):
        document = {"$schema": DRAFT, "$id": TEST_BASE + "f.schema.json", "format": "date-time", "type": "string"}
        asserting = kernel.SchemaRegistry({document["$id"]: document})
        annotating = kernel.SchemaRegistry({document["$id"]: document}, format_assertion=False)
        self.assertFalse(asserting.is_valid("2026-02-30T00:00:00Z", "f.schema.json"))
        self.assertTrue(annotating.is_valid("2026-02-30T00:00:00Z", "f.schema.json"))

    def test_comparison_is_exact(self):
        expected = _expected(
            "incomplete",
            reasons=[("cost_unknown", None), ("source_coverage", "item-1")],
            item_states=[{"item_id": "item-1", "state": "partial"}],
            observations=[("journal_complete", False), ("r5_credit", False)],
        )
        computed = kernel.Result(
            "incomplete", reasons=[("source_coverage", "item-1"), ("cost_unknown", None)],
            item_states=[{"item_id": "item-1", "state": "partial"}],
            observations={"r5_credit": False, "journal_complete": False, "unknown_requests": 0},
        )
        self.assertEqual(kernel.compare(computed, expected, ("r5_credit",)), [])

        reordered = json.loads(json.dumps(expected))
        reordered["reasons"].reverse()
        self.assertTrue(any("reasons" in line for line in kernel.compare(computed, reordered, ("r5_credit",))))

        contained = kernel.Result(
            "incomplete", reasons=[("cost_unknown", None), ("source_coverage", "item-1"), ("source_coverage", None)],
            item_states=[{"item_id": "item-1", "state": "partial"}],
            observations={"r5_credit": False, "journal_complete": False},
        )
        self.assertTrue(any("reasons" in line for line in kernel.compare(contained, expected, ("r5_credit",))))

        missing = kernel.Result(
            "incomplete", reasons=[("cost_unknown", None), ("source_coverage", "item-1")],
            item_states=[{"item_id": "item-1", "state": "partial"}], observations={"r5_credit": False},
        )
        differences = kernel.compare(missing, expected, ("r5_credit",))
        self.assertTrue(any("journal_complete" in line and "not computed" in line for line in differences))

        states = kernel.Result(
            "incomplete", reasons=[("cost_unknown", None), ("source_coverage", "item-1")],
            item_states=[{"item_id": "item-1", "state": "complete"}],
            observations={"r5_credit": False, "journal_complete": False},
        )
        self.assertTrue(any("item_states" in line for line in kernel.compare(states, expected, ("r5_credit",))))

        wrong_value = kernel.Result(
            "incomplete", reasons=[("cost_unknown", None), ("source_coverage", "item-1")],
            item_states=[{"item_id": "item-1", "state": "partial"}],
            observations={"r5_credit": 0, "journal_complete": False},
        )
        self.assertTrue(any("r5_credit" in line for line in kernel.compare(wrong_value, expected, ("r5_credit",))))

        outcome = kernel.Result("accept", reasons=computed.reasons, item_states=computed.item_states,
                                observations=computed.observations)
        self.assertTrue(any("outcome" in line for line in kernel.compare(outcome, expected, ("r5_credit",))))

        unlisted = _expected("accept", observations=[("journal_complete", False)])
        differences = kernel.compare(kernel.Result("accept", observations={"journal_complete": False}),
                                     unlisted, ("r5_credit",))
        self.assertTrue(any("invalid case" in line and "r5_credit" in line for line in differences))
        self.assertEqual(kernel.compare(kernel.Result("reject"), _expected("reject"), ("r5_credit",)), [])

    def test_dispatch_selects_exactly_one_handler(self):
        registry = kernel.OperationRegistry()
        inputs = kernel.CaseInputs("population_binding", ("producer",), (), None)
        with self.assertRaises(kernel.NotImplementedOperation) as caught:
            registry.select(inputs)
        self.assertIn("population_binding", str(caught.exception))

        registry.register("population_binding", "reader", selector=lambda case: True)(lambda case, component: None)
        registry.register("population_binding", "opening", selector=lambda case: False)(lambda case, component: None)
        self.assertEqual(registry.select(inputs).name, "reader")
        registry.register("population_binding", "index", selector=lambda case: True)(lambda case, component: None)
        with self.assertRaises(kernel.AmbiguousDispatch) as caught:
            registry.select(inputs)
        self.assertIn("reader", str(caught.exception))
        self.assertIn("index", str(caught.exception))

        with self.assertRaises(ValueError):
            registry.register("no_such_operation", "x")(lambda case, component: None)
        with self.assertRaises(ValueError):
            registry.register("population_binding", "reader", selector=lambda case: True)(lambda case, component: None)
        with self.assertRaises(ValueError):
            registry.register("population_binding", "plain")(lambda case, component: None)

    def test_numeric_limits_are_typed_refusals(self):
        with self.assertRaises(kernel.JSONDefect) as caught:
            kernel.strict_loads(b"1e999999999999999999999999999999")
        self.assertEqual(caught.exception.kind, "limit")
        with self.assertRaises(kernel.CanonicalizationError):
            kernel.canonical_json(10**5000)
        registry = _registry(Number={"type": "number"})
        for value in (float("nan"), float("inf"), -float("inf"), Decimal("NaN"), Decimal("Infinity")):
            with self.subTest(value=value):
                self.assertFalse(registry.is_valid(value, "t.schema.json#/$defs/Number"))

    def test_fixture_resolution_and_input_answer_separation(self):
        bundle = kernel.Bundle(_neutral_catalogue(self))
        entry = bundle.parse_bound(kernel.FIXTURE_MEMBER)["entries"][0]
        file = {key: entry[key] for key in ("artifact", "version", "digest")}

        def reference(files):
            return {"files": files, "digest": kernel.canonical_digest(files)}

        resolver = bundle.fixtures
        resolved = resolver.resolve(reference([file]))
        self.assertEqual(len(resolved), 1)
        self.assertEqual(resolved[0].raw, bundle.bound_bytes(entry["member"]))
        self.assertEqual(resolved[0].digest, _sha(resolved[0].raw))

        bad_cases = [
            ({"files": [dict(file, version=1)], "digest": "sha256:" + "0" * 64}, "evidence_ref_shape"),
            ({"files": [file], "digest": "sha256:" + "0" * 64}, "evidence_ref_digest"),
            (reference([dict(file, artifact="dispatch://ACME-9/artifact/absent")]), "unknown_reference"),
            (reference([dict(file, digest="sha256:" + "0" * 64)]), "file_digest"),
            (reference([file, dict(file, digest="sha256:" + "0" * 64)]), "conflicting_identity"),
        ]
        for value, code in bad_cases:
            with self.subTest(code=code):
                with self.assertRaises(kernel.ResolutionError) as caught:
                    resolver.resolve(value)
                self.assertEqual(caught.exception.code, code)
        referrer = kernel.Document("referrer", "producer_source", None, resolved[0].raw, entry["member"])
        with self.assertRaises(kernel.ResolutionError) as caught:
            resolver.resolve(reference([file]), referrer=referrer)
        self.assertEqual(caught.exception.code, "self_reference")
        with self.assertRaises(kernel.ResolutionError) as caught:
            resolver.resolve(reference([file]), artifact_prefix="dispatch://ACME-9/artifact/not-this-slice-")
        self.assertEqual(caught.exception.code, "unknown_reference")
        for name in ("../outside", "/absolute", "a/../b", "a/./b", "a\\b", "a//b", "a\x00b"):
            with self.subTest(member=name):
                with self.assertRaises(kernel.MemberError):
                    bundle.read_member(name, "sha256:" + "0" * 64)

        receipt_row = next(row for row in bundle.cases if row.operation == "sole_health_receipt")
        loaded = bundle.load_case(receipt_row)
        self.assertEqual(len(loaded.answers), 1)
        self.assertEqual(loaded.answers[0].role, "expected_receipt")
        self.assertFalse(loaded.inputs.with_role("expected_receipt"))
        for name in ("expected", "description", "case_id"):
            self.assertFalse(hasattr(loaded.inputs, name))

    def test_computed_observations_are_registry_typed(self):
        bundle = kernel.Bundle(_neutral_catalogue(self))
        registry = kernel.OperationRegistry()
        observations = {}

        @registry.register("demand_shape", "typed-observation-control")
        def typed_observation(inputs, component):
            return kernel.Result("reject", (("demand_invalid", None),), observations=observations)

        row = bundle.case("c42-invalid-demand-both-branch-members")
        self.assertEqual(kernel.run_case(bundle, row, registry).status, "PASS")
        # The expected projection is empty. An ill-typed extra observation must
        # fail even though outcome, reasons and every selected value agree.
        observations["demand_core_requests"] = True
        self.assertEqual(kernel.run_case(bundle, row, registry).status, "FAIL")

    def test_cli_self_test_executes_semantic_controls(self):
        run = _oracle("--self-test")
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        lines = run.stdout.splitlines()
        for name in ("kernel.rfc8785-utf16-key-order", "kernel.big-int-decimal-string-ids",
                     "kernel.rfc8785-number-vectors", "kernel.reason-order",
                     "operational_pair.OPAIR01-05", "inventory.K03-mapped-repositories"):
            self.assertIn(f"PASS {name}", lines)
        self.assertFalse([line for line in lines if line.startswith("FAIL")])

    def test_changed_member_fails_digest_verification_naming_the_case(self):
        copy = NeutralCopy(self, _neutral_catalogue(self))
        catalogue = json.loads(copy.read("catalogue.json"))
        row = next(row for row in catalogue["cases"] if row["operation"] == "field_schema")
        data = bytearray(copy.read(row["member"]))
        data[len(data) // 2] ^= 0x20
        copy.replace(row["member"], bytes(data))
        bundle = kernel.Bundle(copy.catalogue)
        self.assertIn(row["member"], {failure.member for failure in bundle.digest_failures})
        kernel.load_operation_modules()
        case = next(case for case in bundle.cases if case.case_id == row["case_id"])
        run = kernel.run_case(bundle, case)
        self.assertEqual(run.status, "FAIL")
        self.assertIn(row["case_id"], run.detail)


class FieldSchemaCases(unittest.TestCase):
    def test_every_field_schema_case_passes(self):
        bundle = kernel.Bundle(_neutral_catalogue(self))
        self.assertEqual(bundle.digest_failures, ())
        kernel.load_operation_modules()
        rows = [row for row in bundle.cases if row.operation == "field_schema"]
        self.assertEqual(len(rows), 124)
        failures = [(run.case_id, run.status, run.detail)
                    for run in (kernel.run_case(bundle, row) for row in rows) if run.status != "PASS"]
        self.assertEqual(failures, [])

    def test_every_schema_bound_document_is_validated_whatever_its_role(self):
        copy = NeutralCopy(self, _neutral_catalogue(self))
        catalogue = json.loads(copy.read("catalogue.json"))
        chosen = []
        for index, row in enumerate(catalogue["cases"]):
            if row["operation"] != "field_schema" or row["expected"]["outcome"] != "accept":
                continue
            wrapper = json.loads(copy.read(row["member"]))
            bound = [document for document in wrapper["documents"] if document["schema_uri"] is not None]
            if bound:
                chosen.append((index, row["case_id"], wrapper, bound[0]))
            if len(chosen) == 2:
                break
        (bad_index, bad_id, bad_wrapper, bad_source), (good_index, good_id, good_wrapper, good_source) = chosen
        for index, case_id, wrapper, source, data in (
                (bad_index, bad_id, bad_wrapper, bad_source, b'{"same":1,"same":1}\n'),
                (good_index, good_id, good_wrapper, good_source, copy.read(good_source["member"]))):
            member = catalogue["cases"][index]["member"].rsplit("/", 1)[0] + f"/{case_id}.receipt-under-test.json"
            copy.add(member, data)
            wrapper["documents"].append({"digest": _sha(data), "document_id": "receipt-under-test", "member": member,
                                         "role": "expected_receipt", "schema_uri": source["schema_uri"]})
            copy.rebind_wrapper(catalogue, index, wrapper)
        copy.write_catalogue(catalogue)

        bundle = kernel.Bundle(copy.catalogue)
        self.assertEqual(bundle.digest_failures, ())
        kernel.load_operation_modules()
        loaded = bundle.load_case(bundle.case(good_id))
        self.assertFalse(loaded.inputs.with_role("expected_receipt"))
        self.assertIn(("receipt-under-test", "expected_receipt", good_source["schema_uri"], True),
                      loaded.inputs.schema_checks())
        good = kernel.run_case(bundle, bundle.case(good_id))
        self.assertEqual(good.status, "PASS", good.detail)
        bad = kernel.run_case(bundle, bundle.case(bad_id))
        self.assertEqual(bad.status, "FAIL")

    def test_field_schema_refuses_an_empty_validation_set(self):
        from api42_oracle import field_schema as operation

        schemaless = kernel.Document("source", "producer_source", None, b"{}", "cases/unused.json")
        inputs = kernel.CaseInputs("field_schema", ("producer",), (schemaless,), None)
        self.assertEqual(inputs.schema_checks(), ())
        with self.assertRaises(ValueError):
            operation.field_schema(inputs, "producer")

    def test_negative_control_reordered_reasons_fails_the_case(self):
        copy = NeutralCopy(self, _neutral_catalogue(self))
        catalogue = json.loads(copy.read("catalogue.json"))
        index, row = next((index, row) for index, row in enumerate(catalogue["cases"])
                          if len(row["expected"]["reasons"]) >= 2
                          and row["expected"]["reasons"][0] != row["expected"]["reasons"][1])
        case_id = row["case_id"]
        before = _oracle("--catalogue", str(copy.catalogue), "--case", case_id)
        self.assertNotIn(f"FAIL {case_id} ", before.stdout, before.stdout + before.stderr)

        wrapper = json.loads(copy.read(row["member"]))
        reasons = wrapper["expected"]["reasons"]
        reasons[0], reasons[1] = reasons[1], reasons[0]
        reasons = catalogue["cases"][index]["expected"]["reasons"]
        reasons[0], reasons[1] = reasons[1], reasons[0]
        copy.rebind_wrapper(catalogue, index, wrapper)
        copy.write_catalogue(catalogue)

        after = _oracle("--catalogue", str(copy.catalogue), "--case", case_id)
        self.assertEqual(after.returncode, 1, after.stdout + after.stderr)
        self.assertFalse([line for line in after.stdout.splitlines() if line.startswith("BUNDLE_FAIL")], after.stdout)
        failing = [line for line in after.stdout.splitlines() if line.startswith(f"FAIL {case_id} ")]
        self.assertEqual(len(failing), 1, after.stdout)
        self.assertIn("reasons", failing[0])

    def test_negative_control_changed_bound_member_fails_digest(self):
        catalogue_path = _neutral_catalogue(self)
        copy = NeutralCopy(self, catalogue_path)
        catalogue = json.loads(copy.read("catalogue.json"))
        wrappers = {row["case_id"]: json.loads(copy.read(row["member"])) for row in catalogue["cases"]}
        row = next(row for row in catalogue["cases"] if row["operation"] == "field_schema")
        member = wrappers[row["case_id"]]["documents"][0]["member"]
        binding = {case_id for case_id, wrapper in wrappers.items()
                   if any(document["member"] == member for document in wrapper["documents"])}
        self.assertIn(row["case_id"], binding)
        data = bytearray(copy.read(member))
        data[0] ^= 0x01
        copy.replace(member, bytes(data))

        run = _oracle("--catalogue", str(copy.catalogue), "--operation", "field_schema")
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        lines = run.stdout.splitlines()
        self.assertTrue([line for line in lines if line.startswith("BUNDLE_FAIL") and member in line], run.stdout)
        failed = {line.split()[1]: line for line in lines if line.startswith("FAIL ")}
        field_schema = {r["case_id"] for r in catalogue["cases"] if r["operation"] == "field_schema"}
        self.assertEqual(set(failed), binding & field_schema, run.stdout)
        self.assertIn("digest", failed[row["case_id"]])
        passed = {line.split()[1] for line in lines if line.startswith("PASS ")}
        self.assertEqual(passed, field_schema - binding, run.stdout)


class OracleCLITests(unittest.TestCase):
    def _scratch(self):
        path = Path(tempfile.mkdtemp(prefix="api42-cli-"))
        self.addCleanup(shutil.rmtree, path)
        return path

    def _write(self, path, value):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(kernel.canonical_json(value))

    def _run_pair(self, root, context, *, valid, state=None, check=None):
        run = _oracle("--operational-pair", str(root), "--expected-context", str(context),
                      "--catalogue", str(_neutral_catalogue(self)))
        self.assertEqual(run.returncode, 0 if valid else 1, run.stdout + run.stderr)
        report = kernel.strict_loads(run.stdout.splitlines()[0].encode())
        self.assertIs(report["valid"], valid)
        for name in ("r5_credit", "serves_seeded", "c_production_two_day_pass"):
            self.assertIs(report[name], False)
        if state is not None:
            self.assertEqual(report["state"], state)
            self.assertIs(report["closed_data_credit"], state != "partial")
            self.assertIs(report["r7_data_closed"], state != "partial")
        if check:
            self.assertEqual(report["errors"][0]["check"], check, report)
        return report

    def _pair_fixture(self):
        catalogue = _neutral_catalogue(self)
        source = catalogue.parent / "cases/index-format/01-operational-valid/members/400-1"
        root = self._scratch()
        day = source / "ci-inventory-day-2026-12-01"
        shutil.copytree(day, root, dirs_exist_ok=True)
        shutil.copy2(source / "ci-reader-mode/mode.json", root / "mode.json")
        shutil.copy2(source / "ci-operational-inventory-report/reading-run-report.json",
                     root / "reading-run-report.json")
        index = _load(root / "index.json")
        report = _load(root / "reading-run-report.json")
        scope = report["part"]["items"][0]["inventory"]
        expected = {"repository": index["repository"], "repository_id": index["repository_id"],
                    "default_branch": "custom-default-branch", "workflow_path": ".github/workflows/inventory.yaml",
                    "accepted_source_revisions": [index["producer_revision"]],
                    "query_profile_digest": scope["query_profile_digest"],
                    "expected_run_id": report["run_id"], "expected_run_attempt": 1}
        provenance = {"event": "schedule", "head_branch": expected["default_branch"],
                      "head_sha": index["producer_revision"], "run_id": report["run_id"], "run_attempt": 1,
                      "workflow_path": expected["workflow_path"], "repository": expected["repository"],
                      "repository_id": expected["repository_id"],
                      "artifacts": {"mode_marker_name": "ci-reader-mode",
                                    "report_artifact_name": "ci-operational-inventory-report",
                                    "day_artifact_name": "ci-inventory-day-2026-12-01"}}
        context = root / "expected-context.json"
        self._write(context, expected)
        self._write(root / "provenance.json", provenance)
        return root, context

    # The helpers below add evidence to the canonical layout above and bind each
    # digest again from the retained bytes. They never derive an expected result.

    def _retain(self, root, name, data):
        """Keep new bytes in this run's day artifact; return their bound reference."""
        path = root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
        index = _load(root / "index.json")
        if name not in {row["name"] for row in index["parts"]}:
            index["parts"].append({"name": name, "digest": _sha(data)})
        self._write(root / "index.json", index)
        report = _load(root / "reading-run-report.json")
        return {"payload": {"run_id": report["run_id"], "run_attempt": report["run_attempt"], "member": name},
                "digest": _sha(data)}

    def _rebind(self, root):
        """Bind the journal parts, the view and the manifest to the retained bytes."""
        report = _load(root / "reading-run-report.json")
        run = {"run_id": report["run_id"], "run_attempt": report["run_attempt"]}
        transport = {"report": _sha((root / "reading-run-report.json").read_bytes()),
                     "marker": _sha((root / "mode.json").read_bytes())}
        index = _load(root / "index.json")
        # Census parts first: a verification part binds its census bytes.
        for prefix, invocation in (("proof/census/", "produced_by"), ("proof/verification/", "verifier")):
            for row in index["parts"]:
                if not row["name"].startswith(prefix):
                    continue
                part = _load(root / row["name"])
                for field, digest in transport.items():
                    part[invocation][field]["digest"] = digest
                census = part.get("census")
                if census is not None and {key: census["payload"][key] for key in run} == run:
                    census["digest"] = _sha((root / census["payload"]["member"]).read_bytes())
                self._write(root / row["name"], part)
        inventory = report["items"][0]["inventory"]
        index["request_inventory_view"] = {
            "inventory_ref": {**inventory["acquisition"], "result_digest": inventory["result_digest"]}}
        for row in index["parts"]:
            row["digest"] = _sha((root / row["name"]).read_bytes())
        index["parts"].sort(key=lambda row: row["name"].encode("utf-8"))
        index["source_digest"] = kernel.canonical_digest(index["parts"])
        self._write(root / "index.json", index)

    def _proof(self, root, kind):
        return next(row["name"] for row in _load(root / "index.json")["parts"]
                    if row["name"].startswith(f"proof/{kind}/"))

    def _closed_pair(self):
        """Bind run 200's actual artifacts through retained-artifacts.json.

        The canonical report keeps the page in run 200's artifact, completed by
        run 200's paid request. The registry binds run 200's unchanged report
        and page bytes from the catalogue case, so the page owner never changes
        and run 400 holds no relabeled copy.
        """
        root, context = self._pair_fixture()
        expected, provenance = _load(context), _load(root / "provenance.json")
        page = _load(root / "reading-run-report.json")["items"][0]["inventory"]["pages"][0]
        payload = page["payload"]
        source = (_neutral_catalogue(self).parent / "cases/index-format/01-operational-valid/members"
                  / f"{payload['run_id']}-{payload['run_attempt']}")
        day_artifact = provenance["artifacts"]["day_artifact_name"]
        report = (source / "ci-operational-inventory-report/reading-run-report.json").read_bytes()
        day = {payload["member"]: (source / day_artifact / payload["member"]).read_bytes()}
        self.assertEqual(_sha(day[payload["member"]]), page["digest"])
        day["index.json"] = kernel.canonical_json(
            self._day_index(expected, provenance["head_sha"], kernel.strict_loads(report), day))
        entry = self._history_run_entry(root, payload["run_id"], expected, provenance["head_sha"], [
            ("run_report", "ci-operational-inventory-report", {"reading-run-report.json": report}),
            ("inventory_day", day_artifact, day),
        ], 7000)
        self._write(root / "retained-artifacts.json", {"schema_revision": 1, "runs": [entry]})
        return root, context

    def _claim_complete(self, root):
        report = _load(root / "reading-run-report.json")
        entry = report["items"][0]
        entry["inventory"]["request_journal_complete"] = True
        entry["state"], entry["unread_reason"] = "complete", None
        entry["slices"][0]["state"] = "complete"
        self._write(root / "reading-run-report.json", report)

    def _day_index(self, expected, head_sha, report, member_bytes, *, cost=None):
        """Build an ordered InventoryIndex bound to exact day-artifact member bytes."""
        entry = report["items"][0]
        scope = report["part"]["items"][0]["inventory"]
        inventory = entry["inventory"]
        empty = {"count": 0, "digest": _sha(b"")}
        parts = [{"name": name, "digest": _sha(raw)}
                 for name, raw in sorted(member_bytes.items(), key=lambda row: row[0].encode("utf-8"))]
        return {
            "repository": expected["repository"], "repository_id": expected["repository_id"],
            "day": scope["read_day"]["start"][:10], "capture_at": scope["capture_at"],
            "producer_revision": head_sha, "source_digest": kernel.canonical_digest(parts),
            "traversal_complete": True, "unknown_reasons": [],
            "completed_identity_sets": {"jobs": dict(empty), "run_attempts": dict(empty)},
            "ambiguous_attempts": [], "deleted_runs": [], "parts": parts,
            "cost": cost or {"raw_requests": 1, "charged_rest_units": 1, "graphql_points": 0, "unknown_requests": 0},
            "request_inventory_view": {"inventory_ref": {**inventory["acquisition"],
                                                         "result_digest": inventory["result_digest"]}},
        }

    def _history_run_entry(self, root, run_id, expected, head_sha, artifacts, artifact_id_start):
        """Write one earlier run's pod GET responses and extracted members; return its registry Run row."""
        repo = expected["repository"]
        charge = {"principal": "pod_app", "resource": "core", "units": 1}
        base = f"/repos/{repo}/actions/runs/{run_id}"
        prefix = f"history/{run_id}-1"
        metadata = {
            "id": int(run_id), "run_attempt": 1, "event": "schedule", "path": expected["workflow_path"],
            "head_branch": expected["default_branch"], "head_sha": head_sha,
            "repository": {"id": expected["repository_id"], "full_name": repo},
        }
        meta_bytes = kernel.canonical_json(metadata)
        responses = {}
        for field in ("run", "attempt"):
            rel = f"{prefix}/{field}.json"
            target = root / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(meta_bytes)
            responses[field] = {"path": rel, "digest": _sha(meta_bytes)}
        artifact_rows = []
        for offset, (kind, name, members) in enumerate(sorted(artifacts, key=lambda row: row[1].encode("utf-8"))):
            artifact_id = str(artifact_id_start + offset)
            member_rows = []
            for member, raw in sorted(members.items(), key=lambda row: row[0].encode("utf-8")):
                rel = f"{prefix}/{kind}/{member}"
                target = root / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(raw)
                member_rows.append({"member": member, "path": rel, "digest": _sha(raw)})
            archive_digest = _sha(b"".join(members[row["member"]] for row in member_rows))
            listing = {"total_count": 1, "artifacts": [{
                "id": int(artifact_id), "name": name, "expired": False, "digest": archive_digest,
                "workflow_run": {"id": int(run_id), "head_branch": expected["default_branch"], "head_sha": head_sha},
            }]}
            listing_bytes = kernel.canonical_json(listing)
            listing_rel = f"{prefix}/listing-{kind}.json"
            (root / listing_rel).write_bytes(listing_bytes)
            artifact_rows.append({
                "kind": kind, "mode": "operational", "artifact_id": artifact_id, "name": name,
                "listing": {"request": f"{base}/artifacts?name={name}&per_page=100", "status": 200,
                            "charge": charge, "response": {"path": listing_rel, "digest": _sha(listing_bytes)}},
                "download": {"request": f"/repos/{repo}/actions/artifacts/{artifact_id}/zip", "status": 302,
                             "charge": charge, "archive_digest": archive_digest},
                "members": member_rows,
            })
        return {
            "repository": repo, "repository_id": expected["repository_id"],
            "run_id": run_id, "run_attempt": 1,
            "run": {"request": base, "status": 200, "charge": charge, "response": responses["run"]},
            "attempt": {"request": f"{base}/attempts/1", "status": 200, "charge": charge,
                        "response": responses["attempt"]},
            "artifacts": artifact_rows,
        }

    def _rebind_derived_case(self, source, transform=None):
        """Recompute connections_digest, result_digest and claim_digest over a derived case's public members.

        Catalogue cases 40 and 61 are journal_progress cases whose synthetic
        frontier connections_digest was a placeholder. Rebinding in scratch lets
        the strict pair validator verify every digest end to end without editing
        any catalogue file. Each fixture-only release envelope becomes the raw
        reader bytes it carries, retained once as proof/source/<sha256>.bin, and
        every reader_release refers to that member. ``transform(run_id, kind,
        part, members)`` may change one journal part before its references are
        rebound.
        """
        import base64
        from api42_oracle import core, journal

        day_artifact = "ci-inventory-day-2026-12-02"
        run_ids = ("200", "300", "301", "302", "303", "304", "305", "306", "307")
        reports = {run_id: _load(source / f"{run_id}-1/ci-operational-inventory-report/reading-run-report.json")
                   for run_id in run_ids}
        inv_200 = reports["200"]["items"][0]["inventory"]
        entries = [{"source_domain": "runtime", "family": page["family"], "connection": page["connection"]}
                   for page in inv_200["pages"]]
        connections_digest = kernel.canonical_digest(core.connection_set({"domain": "runtime", "entries": entries}))
        inv_200["frontier"]["connections_digest"] = connections_digest
        result_digest = journal._result_digest(reports["200"], reports["200"]["items"][0])
        report_bytes = {}
        for run_id, report in reports.items():
            inv = report["items"][0]["inventory"]
            inv["frontier"]["connections_digest"] = connections_digest
            inv["result_digest"] = result_digest
            report_bytes[run_id] = kernel.canonical_json(report)
        v307 = _load(next((source / "307-1" / day_artifact / "proof/verification").rglob("307-1.json")))
        old_claim_hex = v307["claim"]["claim_digest"].split(":", 1)[1]
        v307["binding"]["result_digest"] = result_digest
        new_claim_digest = journal._claim_digest(v307)
        new_claim_hex = new_claim_digest.split(":", 1)[1]
        digests = {("reading-run-report.json", run_id): _sha(raw) for run_id, raw in report_bytes.items()}

        def rewrite_refs(value):
            if isinstance(value, dict):
                payload = value.get("payload")
                if set(value) == {"payload", "digest"} and isinstance(payload, dict) and "member" in payload:
                    member = payload["member"].replace(old_claim_hex, new_claim_hex)
                    payload["member"] = member
                    key = (member, payload["run_id"])
                    if key in digests:
                        value["digest"] = digests[key]
                    return
                for child in value.values():
                    rewrite_refs(child)
            elif isinstance(value, list):
                for child in value:
                    rewrite_refs(child)

        day_files, releases = {}, {}

        def convert(value):
            if isinstance(value, dict):
                reference = value.get("reader_release")
                if isinstance(reference, dict):
                    key = reference["payload"]["run_id"], reference["payload"]["member"]
                    value["reader_release"] = copy.deepcopy(releases.get(key, reference))
                for child in value.values():
                    convert(child)
            elif isinstance(value, list):
                for child in value:
                    convert(child)

        for run_id in run_ids:
            run_day = source / f"{run_id}-1" / day_artifact
            members = {}
            # Copy raw source bytes unchanged; rebind census before verification in chronological order.
            for path in sorted(run_day.rglob("*")):
                if path.is_file() and not path.name.endswith(".json"):
                    members[path.relative_to(run_day).as_posix()] = path.read_bytes()
            for name, raw in list(members.items()):
                try:
                    envelope = kernel.strict_loads(raw)
                except ValueError:
                    continue
                if isinstance(envelope, dict) and {"content", "decoded_source_digest"} <= envelope.keys():
                    reader = base64.b64decode(envelope["content"], validate=True)
                    self.assertEqual(_sha(reader), envelope["decoded_source_digest"])
                    member = "proof/source/" + _sha(reader)[7:] + ".bin"
                    del members[name]
                    members[member] = reader
                    releases[run_id, name] = {"payload": {"run_id": run_id, "run_attempt": 1, "member": member},
                                              "digest": _sha(reader)}
            for kind in ("census", "verification"):
                for path in sorted((run_day / "proof" / kind).rglob("*.json")) if (run_day / "proof" / kind).exists() else ():
                    doc = _load(path)
                    doc["binding"]["result_digest"] = result_digest
                    doc["claim"]["claim_digest"] = new_claim_digest
                    for cause in doc.get("causes", ()):
                        cause["cause_digest"] = kernel.canonical_digest(
                            {"claim_digest": new_claim_digest, "subject": cause["subject"]})
                    if transform is not None:
                        transform(run_id, kind, doc, members)
                    convert(doc)
                    rewrite_refs(doc)
                    if kind == "verification":
                        census_ref = doc["census"]
                        census_doc = kernel.strict_loads(
                            day_files[census_ref["payload"]["run_id"]][census_ref["payload"]["member"]]
                            if census_ref["payload"]["run_id"] != run_id else members[census_ref["payload"]["member"]])
                        causes = sorted(census_doc["causes"], key=lambda row: row["cause_digest"])
                        for field, state in (("closed_causes", "closed"), ("pending_causes", "pending"),
                                             ("terminal_causes", "terminal_unresolved")):
                            doc["progress"][field] = [row["cause_digest"] for row in causes if row["state"] == state]
                    member = path.relative_to(run_day).as_posix().replace(old_claim_hex, new_claim_hex)
                    raw = kernel.canonical_json(doc)
                    members[member] = raw
                    digests[(member, run_id)] = _sha(raw)
            day_files[run_id] = members
        return reports, report_bytes, day_files, new_claim_digest

    def _derived_pin(self, source):
        """One release pin for a derived case's fixture revision.

        It is built from the catalogue case's own controlled inputs, never from
        the pair under test. Its approval_ref is labelled derived: the fixture
        revision passed no review, and the pin proves no real release.
        """
        import base64

        note = _load(source.parent / "controlled-inputs/released-path-source.json")
        payload = note["release_metadata"]["payload"]
        envelope = _load(source / f"{payload['run_id']}-{payload['run_attempt']}/ci-inventory-day-2026-12-02"
                         / payload["member"])
        reader = note["source_utf8"].encode("utf-8")
        self.assertEqual(base64.b64decode(envelope["content"], validate=True), reader)
        return {"producer_revision": envelope["sha"], "reader_path": "tools/ci-reading/ci-reading.py",
                "reader_source_digest": _sha(reader), "query_profile_digest": envelope["query_profile_digest"],
                "approval_ref": f"derived: catalogue {source.parent.name} fixture revision; no reviewed commit"}

    def _derived_pair(self, case, current, *, transform=None, extend=None, pins=None):
        """Assemble one operational pair of run ``current`` from a derived journal case's public members.

        No producer log or controlled input is copied into the pair. Every
        earlier run is bound through retained-artifacts.json. ``extend(reports,
        report_bytes, day_files, markers)`` may add a later derived run. The
        expected context carries ``pins``, by default the case's one derived
        release pin. A pass proves only this derived fixture, not a reviewed
        release, actual source or service.
        """
        source = _neutral_catalogue(self).parent / "cases/journal-format" / case / "members"
        day_artifact = "ci-inventory-day-2026-12-02"
        reports, report_bytes, day_files, _ = self._rebind_derived_case(source, transform)
        markers = {run_id: (source / f"{run_id}-1/ci-reader-mode/mode.json").read_bytes() for run_id in reports
                   if (source / f"{run_id}-1/ci-reader-mode/mode.json").is_file()}
        if extend is not None:
            extend(reports, report_bytes, day_files, markers)
        verification = next(name for name in day_files[current] if name.startswith("proof/verification/"))
        binding = kernel.strict_loads(day_files[current][verification])["binding"]
        head_sha = binding["producer_revision"]
        expected = {
            "repository": "fixture-owner/fixture-repository", "repository_id": binding["repository_id"],
            "default_branch": "main", "workflow_path": binding["workflow_path"],
            "accepted_source_revisions": [head_sha],
            "query_profile_digest": binding["query_profile_digest"],
            "expected_run_id": current, "expected_run_attempt": 1,
            "release_pins": [self._derived_pin(source)] if pins is None else pins,
        }
        root = self._scratch()
        identities = kernel.canonical_json({"jobs": [], "run_attempts": []})
        (root / "mode.json").write_bytes(markers[current])
        (root / "reading-run-report.json").write_bytes(report_bytes[current])
        current_members = {"identities.json": identities, **day_files[current]}
        for rel, raw in current_members.items():
            target = root / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(raw)
        self._write(root / "index.json", self._day_index(expected, head_sha, reports[current], current_members))
        self._write(root / "provenance.json", {
            "event": "schedule", "head_branch": expected["default_branch"], "head_sha": head_sha,
            "run_id": current, "run_attempt": 1, "workflow_path": expected["workflow_path"],
            "repository": expected["repository"], "repository_id": expected["repository_id"],
            "artifacts": {"mode_marker_name": "ci-reader-mode",
                          "report_artifact_name": "ci-operational-inventory-report",
                          "day_artifact_name": day_artifact},
        })
        context = root / "expected-context.json"
        self._write(context, expected)
        runs = []
        earlier = sorted((run_id for run_id in reports if int(run_id) < int(current)), key=int)
        for offset, run_id in enumerate(earlier):
            artifacts = [("run_report", "ci-operational-inventory-report",
                          {"reading-run-report.json": report_bytes[run_id]})]
            if run_id in markers:
                artifacts.append(("mode_marker", "ci-reader-mode", {"mode.json": markers[run_id]}))
            day_members = dict(day_files[run_id])
            day_index = self._day_index(expected, head_sha, reports[run_id], day_members)
            day_members["index.json"] = kernel.canonical_json(day_index)
            artifacts.append(("inventory_day", day_artifact, day_members))
            runs.append(self._history_run_entry(root, run_id, expected, head_sha, artifacts, 5000 + offset * 10))
        self._write(root / "retained-artifacts.json", {"schema_revision": 1, "runs": runs})
        return root, context

    def _complete_journal_pair(self, transform=None, pins=None):
        """Case 40's derived history as run 307's pair, whose journal derives complete."""
        return self._derived_pair("40-operational-field-schema-semantic-positive", "307",
                                  transform=transform, pins=pins)

    def _unresolved_terminal_pair(self, *, release=None, pins=None):
        """Case 61's history plus a derived run 308 that fails target 777/4 again.

        Runs 307 and 308 are distinct served operational verifiers. Each one
        downloads the archive that holds job 9204, whose public witness has no
        acknowledged close (J19). Both are actual failed attempts (J21), so the
        target becomes terminal_unresolved while the census stays closed and the
        other targets keep their verified credit. Run 308 is derived from run
        307's public members; it is fixture evidence, not a real run.
        ``release`` replaces run 308's reader_release: "null", "unretained", or
        "envelope" (case 40's old envelope without its bound fields).
        """
        from api42_oracle import journal

        run = {"run_id": "308", "run_attempt": 1}
        start, read_at, read_done = ("2026-12-04T03:08:00.000000Z", "2026-12-04T03:08:20.000000Z",
                                     "2026-12-04T03:08:21.000000Z")
        instance = "00000000-0000-4000-8000-000000009708"
        catalogue = _neutral_catalogue(self).parent / "cases/journal-format"

        def extend(reports, report_bytes, day_files, markers):
            day = day_files["307"]
            earlier_name = next(name for name in day if name.startswith("proof/verification/"))
            part = kernel.strict_loads(day[earlier_name])
            members = {}

            def retain(raw):
                name = "proof/source/" + _sha(raw)[7:] + ".bin"
                members[name] = raw
                return {"payload": {**run, "member": name}, "digest": _sha(raw)}

            def retained(value):
                reference = retain(kernel.canonical_json(value))
                return {"member": reference, "pointer": "", "value_digest": reference["digest"]}

            def row(source):
                return kernel.strict_loads(day[source["member"]["payload"]["member"]])

            run_source = retained({**row(part["verifier"]["attempt_sources"][0]), "id": "308",
                                   "created_at": start, "run_started_at": start})
            own = next(witness for witness in part["jobs"] if witness["job"]["run"]["run_id"] == "307")
            job_source = retained({**row(own["inventory_join"]["sources"][0]), "id": "9708",
                                   "job_instance_id": instance, "run_id": "308", "started_at": start})
            call = copy.deepcopy(own)
            call["job"] = {"job_id": "9708", "run": dict(run)}
            call["inventory_join"].update(job_instance_id=instance, job_started_at=start, sources=[job_source])
            call["evidence"]["source_rows"] = [job_source]
            call["request_ids"] = [{"request": instance + "/1", **run}]
            call["first_read_by"] = dict(run)
            for name in ("log_digest", "job_open_digest", "job_close_digest"):
                call[name] = _sha(f"derived-308-{name}".encode())
            call["close_observation_digest"] = call["recomputed_observation_digest"] = _sha(b"derived-308-observations")
            unresolved = next(witness for witness in part["jobs"] if witness["job"]["job_id"] == "9204")
            self.assertNotEqual(unresolved["state"], "verified")
            reread = {**copy.deepcopy(unresolved), "first_read_by": dict(run)}
            report = copy.deepcopy(reports["307"])
            report.update(run_id="308", continues={"run_id": "307", "run_attempt": 1})
            reports["308"], report_bytes["308"] = report, kernel.canonical_json(report)
            markers["308"] = kernel.canonical_json({"mode": "operational", **run})
            earlier = {"payload": {"run_id": "307", "run_attempt": 1, "member": earlier_name},
                       "digest": _sha(day[earlier_name])}
            calls = [journal._witness_digest(call)]
            part["verifier"].update(
                run=dict(run), attempt_sources=[run_source], call_sources=calls,
                report={"payload": {**run, "member": "reading-run-report.json"}, "digest": _sha(report_bytes["308"])},
                marker={"payload": {**run, "member": "mode.json"}, "digest": _sha(markers["308"])})
            part["previous"], part["journal_state"] = earlier, "terminal_unknown"
            part["phase"].update(run=dict(run), started_at=start, attempt_sources=[run_source],
                                 call_sources=calls, control_tail_sources=calls)
            if release == "null":
                part["phase"]["reader_release"] = None
            elif release == "unretained":
                part["phase"]["reader_release"] = {"payload": {**run, "member": "proof/source/" + _sha(b"absent")[7:]
                                                               + ".bin"}, "digest": _sha(b"absent")}
            elif release == "envelope":
                old = _load(next((catalogue / "40-operational-field-schema-semantic-positive/members/300-1")
                                 .rglob("eac955f9b31f243acfb6c98cc5c58bc0c0b6716fe66a61690b48c0ece0adcd88.bin")))
                stripped = {key: value for key, value in old.items()
                            if key not in ("archive_bound", "conditional_fallback_bound", "sha")}
                part["phase"]["reader_release"] = retain(kernel.canonical_json(stripped))
            attempt = copy.deepcopy(part["target_attempts"][0])
            held = [journal._witness_digest(reread)]
            attempt["attempted_at"] = read_at
            attempt["archive"].update(request_ids=copy.deepcopy(call["request_ids"]), started_at=read_at,
                                      completed_at=read_done, download_digest=_sha(b"derived-308-archive"),
                                      witness_digests=held)
            attempt["archive"]["evidence"]["witness_digests"] = held
            part["target_attempts"] = [attempt]
            target = next(row for row in part["targets"] if row["target"] == attempt["target"])
            first = target["attempts"][0]
            first["part"] = earlier
            second = {**copy.deepcopy(first), "verifier": dict(run), "part": None,
                      "evidence": copy.deepcopy(attempt["archive"]["evidence"])}
            target["attempts"], target["state"] = [first, second], "terminal_unresolved"
            part["progress"]["pending_targets"] = []
            part["progress"]["terminal_targets"] = [attempt["target"]]
            part["jobs"] = [witness for witness in part["jobs"] if witness is not unresolved] + [reread, call]
            members[earlier_name.replace("/307-1.json", "/308-1.json")] = kernel.canonical_json(part)
            day_files["308"] = members

        return self._derived_pair("61-operational-missing-close", "308", extend=extend, pins=pins)

    def _exclusion_pair(self, excluded, phase_run, *, relabel=False):
        """Case 40's complete pair whose closed census 303 also excludes one verifier-only run.

        The exclusion inlines the public phase of run ``phase_run``'s retained
        verification part (J14). ``relabel`` names the excluded run in that
        phase while keeping the other run's metadata and call witnesses.
        """
        source = (_neutral_catalogue(self).parent
                  / "cases/journal-format/40-operational-field-schema-semantic-positive/members")

        def transform(run_id, kind, part, members):
            if (run_id, kind) != ("303", "census"):
                return
            proof = _load(next((source / f"{phase_run}-1/ci-inventory-day-2026-12-02/proof/verification")
                               .rglob(f"{phase_run}-1.json")))
            phase = proof["phase"]
            if relabel:
                phase["run"] = {"run_id": excluded, "run_attempt": 1}
            part["exclusions"] = [{
                "run": {"run_id": excluded, "run_attempt": 1}, "kind": "retained_byte_verifier",
                "report": {"payload": {"run_id": excluded, "run_attempt": 1, "member": "reading-run-report.json"},
                           "digest": _sha(b"rebound below")},
                "evidence": {"source_rows": [], "witness_digests": []}, "phase": phase}]

        return self._complete_journal_pair(transform)

    def _terminal_unknown_pair(self):
        """Build an operational pair whose retained public history derives terminal_unknown.

        Run 200 closes data; runs 300 and 301 are distinct served operational
        verifiers whose witnessed archive downloads fail on target 200-1 while
        the fixed census has unaddressable boundary and range causes. Unknown
        charges remain null rather than zero.
        """
        from api42_oracle import journal

        source = (_neutral_catalogue(self).parent
                  / "cases/journal-format/40-operational-field-schema-semantic-positive/members")
        day_artifact = "ci-inventory-day-2026-12-02"
        reports, report_bytes, day_files, new_claim_digest = self._rebind_derived_case(source)
        v307_member = next(name for name in day_files["307"] if name.startswith("proof/verification/"))
        c300_member = next(name for name in day_files["300"] if name.startswith("proof/census/"))
        c301_member = next(name for name in day_files["301"] if name.startswith("proof/census/"))
        v307 = kernel.strict_loads(day_files["307"][v307_member])
        c300_orig = kernel.strict_loads(day_files["300"][c300_member])
        c301_orig = kernel.strict_loads(day_files["301"][c301_member])
        binding, claim = copy.deepcopy(c300_orig["binding"]), copy.deepcopy(c300_orig["claim"])
        head_sha = binding["producer_revision"]
        expected = {
            "repository": "fixture-owner/fixture-repository", "repository_id": binding["repository_id"],
            "default_branch": "main", "workflow_path": binding["workflow_path"],
            "accepted_source_revisions": [head_sha],
            "query_profile_digest": binding["query_profile_digest"],
            "expected_run_id": "301", "expected_run_attempt": 1,
        }
        report_200_raw, report_300_raw, report_301_raw = report_bytes["200"], report_bytes["300"], report_bytes["301"]
        marker_300_raw = (source / "300-1/ci-reader-mode/mode.json").read_bytes()
        marker_301_raw = (source / "301-1/ci-reader-mode/mode.json").read_bytes()
        report_200, report_300, report_301 = reports["200"], reports["300"], reports["301"]
        claim_hex = new_claim_digest.split(":", 1)[1]
        w9700 = copy.deepcopy(next(j for j in v307["jobs"] if j["job"]["job_id"] == "9700"))
        w9701 = copy.deepcopy(next(j for j in v307["jobs"] if j["job"]["job_id"] == "9701"))
        w9700_digest, w9701_digest = journal._witness_digest(w9700), journal._witness_digest(w9701)
        causes = []
        for kind in ("history_boundary", "range"):
            subject = {"kind": kind, "connection": None, "run_id": None, "run_attempt": None, "page_index": None}
            causes.append({
                "cause_digest": kernel.canonical_digest({"claim_digest": claim["claim_digest"], "subject": subject}),
                "subject": subject, "addressing_families": [], "attempts": [], "state": "terminal_unresolved",
            })
        causes.sort(key=lambda row: row["cause_digest"])
        census_300 = {
            "schema_id": c300_orig["schema_id"], "schema_revision": 1, "mode": "operational",
            "binding": binding, "claim": claim, "produced_by": {
                "run": {"run_id": "300", "run_attempt": 1}, "mode": "operational",
                "report": {"payload": {"run_id": "300", "run_attempt": 1, "member": "reading-run-report.json"},
                           "digest": _sha(report_300_raw)},
                "marker": {"payload": {"run_id": "300", "run_attempt": 1, "member": "mode.json"},
                           "digest": _sha(marker_300_raw)},
                "attempt_sources": copy.deepcopy(c300_orig["produced_by"]["attempt_sources"]),
                "call_sources": [w9700_digest],
            },
            "previous": None, "state": "terminal_unknown",
            "history_boundary": {"at": None, "method": "unknown", "sources": [],
                                 "checkpoint": None, "retained_from": None},
            "range_policy": copy.deepcopy(c300_orig["range_policy"]),
            "ranges": [], "attempt_traversals": [], "runs": [], "attempts": [],
            "exclusions": [], "causes": causes, "raw_sources": [], "invalidation": None,
        }
        census_300_member = f"proof/census/{claim_hex}/300-1.json"
        census_300_raw = kernel.canonical_json(census_300)
        census_300_ref = {"payload": {"run_id": "300", "run_attempt": 1, "member": census_300_member},
                          "digest": _sha(census_300_raw)}
        page_200 = report_301["items"][0]["inventory"]["pages"][0]
        retained_pages = [{"page": {"family_id": page_200["family"], "connection": page_200["connection"],
                                    "index": page_200["index"]},
                           "bytes": {"payload": page_200["payload"], "digest": page_200["digest"]}}]
        report_200_ref = {"payload": {"run_id": "200", "run_attempt": 1, "member": "reading-run-report.json"},
                          "digest": _sha(report_200_raw)}
        part_slice_200 = {"member": report_200_ref, "pointer": "/part",
                          "value_digest": kernel.canonical_digest(report_200["part"])}
        target_200 = {"run_id": "200", "run_attempt": 1}
        verif_300 = {
            "schema_id": v307["schema_id"], "schema_revision": 1, "mode": "operational",
            "binding": binding, "claim": claim,
            "verifier": copy.deepcopy(census_300["produced_by"]),
            "previous": None, "census": census_300_ref, "journal_state": "open",
            "item_requests_digest": kernel.canonical_digest(report_300["items"][0]["inventory"]["requests"]),
            "phase": {
                "run": {"run_id": "300", "run_attempt": 1}, "started_at": claim["fence"],
                "reader_release": None, "phase_input_report": report_200_ref, "phase_input_part": part_slice_200,
                "attempt_sources": copy.deepcopy(c300_orig["produced_by"]["attempt_sources"]),
                "retained_pages": retained_pages, "observed_item_sends": 0,
                "call_sources": [w9700_digest], "control_tail_sources": [w9700_digest],
            },
            "targets": [{
                "target": target_200, "state": "pending", "relevant_jobs": [], "verified_jobs": [], "pending_jobs": [],
                "attempts": [{"verifier": {"run_id": "300", "run_attempt": 1}, "mode": "operational",
                              "outcome": "failure", "part": None,
                              "evidence": {"source_rows": [], "witness_digests": []}}],
                "source_rows": [],
            }],
            "exclusions": [],
            "jobs": [w9700],
            "target_attempts": [{
                "target": target_200, "attempted_at": "2026-12-04T01:00:20.000000Z", "outcome": "failure",
                "archive": {
                    "kind": "archive", "selected_job": None, "request_ids": [w9700["request_ids"][0]],
                    "started_at": "2026-12-04T01:00:20.000000Z", "completed_at": "2026-12-04T01:00:21.000000Z",
                    "outcome": "http_failure", "download_digest": None, "held_jobs": [], "witness_digests": [],
                    "evidence": {"source_rows": [], "witness_digests": []},
                },
                "fallback": None, "new_verified_jobs": [], "pending_jobs": [], "retained_witnesses": [],
                "failure_reason": "http_failure", "evidence": {"source_rows": [], "witness_digests": []},
            }],
            "progress": {
                "verified_targets": [], "pending_targets": [target_200], "terminal_targets": [],
                "verified_jobs": [], "pending_jobs": [], "closed_causes": [], "pending_causes": [],
                "terminal_causes": [row["cause_digest"] for row in causes],
            },
            "invalidation": None, "replaces_claim": None, "reopen_report": None,
        }
        verif_300_member = f"proof/verification/{claim_hex}/300-1.json"
        verif_300_raw = kernel.canonical_json(verif_300)
        verif_300_ref = {"payload": {"run_id": "300", "run_attempt": 1, "member": verif_300_member},
                         "digest": _sha(verif_300_raw)}
        verif_301 = {
            "schema_id": v307["schema_id"], "schema_revision": 1, "mode": "operational",
            "binding": binding, "claim": claim,
            "verifier": {
                "run": {"run_id": "301", "run_attempt": 1}, "mode": "operational",
                "report": {"payload": {"run_id": "301", "run_attempt": 1, "member": "reading-run-report.json"},
                           "digest": _sha(report_301_raw)},
                "marker": {"payload": {"run_id": "301", "run_attempt": 1, "member": "mode.json"},
                           "digest": _sha(marker_301_raw)},
                "attempt_sources": copy.deepcopy(c301_orig["produced_by"]["attempt_sources"]),
                "call_sources": [w9701_digest],
            },
            "previous": verif_300_ref, "census": census_300_ref, "journal_state": "terminal_unknown",
            "item_requests_digest": kernel.canonical_digest(report_301["items"][0]["inventory"]["requests"]),
            "phase": {
                "run": {"run_id": "301", "run_attempt": 1}, "started_at": "2026-12-04T02:01:00.000000Z",
                "reader_release": None, "phase_input_report": report_200_ref, "phase_input_part": part_slice_200,
                "attempt_sources": copy.deepcopy(c301_orig["produced_by"]["attempt_sources"]),
                "retained_pages": retained_pages, "observed_item_sends": 0,
                "call_sources": [w9701_digest], "control_tail_sources": [w9701_digest],
            },
            "targets": [{
                "target": target_200, "state": "terminal_unresolved", "relevant_jobs": [],
                "verified_jobs": [], "pending_jobs": [],
                "attempts": [
                    {"verifier": {"run_id": "300", "run_attempt": 1}, "mode": "operational",
                     "outcome": "failure", "part": verif_300_ref,
                     "evidence": {"source_rows": [], "witness_digests": []}},
                    {"verifier": {"run_id": "301", "run_attempt": 1}, "mode": "operational",
                     "outcome": "failure", "part": None,
                     "evidence": {"source_rows": [], "witness_digests": []}},
                ],
                "source_rows": [],
            }],
            "exclusions": [],
            "jobs": [w9701],
            "target_attempts": [{
                "target": target_200, "attempted_at": "2026-12-04T02:01:20.000000Z", "outcome": "failure",
                "archive": {
                    "kind": "archive", "selected_job": None, "request_ids": [w9701["request_ids"][0]],
                    "started_at": "2026-12-04T02:01:20.000000Z", "completed_at": "2026-12-04T02:01:21.000000Z",
                    "outcome": "timeout", "download_digest": None, "held_jobs": [], "witness_digests": [],
                    "evidence": {"source_rows": [], "witness_digests": []},
                },
                "fallback": None, "new_verified_jobs": [], "pending_jobs": [], "retained_witnesses": [],
                "failure_reason": "timeout", "evidence": {"source_rows": [], "witness_digests": []},
            }],
            "progress": {
                "verified_targets": [], "pending_targets": [], "terminal_targets": [target_200],
                "verified_jobs": [], "pending_jobs": [], "closed_causes": [], "pending_causes": [],
                "terminal_causes": [row["cause_digest"] for row in causes],
            },
            "invalidation": None, "replaces_claim": None, "reopen_report": None,
        }
        verif_301_member = f"proof/verification/{claim_hex}/301-1.json"
        verif_301_raw = kernel.canonical_json(verif_301)
        root = self._scratch()
        identities = kernel.canonical_json({"jobs": [], "run_attempts": []})
        (root / "mode.json").write_bytes(marker_301_raw)
        (root / "reading-run-report.json").write_bytes(report_301_raw)
        src_301_run = c301_orig["produced_by"]["attempt_sources"][0]["member"]["payload"]["member"]
        src_301_job = w9701["inventory_join"]["sources"][0]["member"]["payload"]["member"]
        current_members = {
            "identities.json": identities,
            src_301_run: (source / "301-1" / day_artifact / src_301_run).read_bytes(),
            src_301_job: (source / "301-1" / day_artifact / src_301_job).read_bytes(),
            verif_301_member: verif_301_raw,
        }
        for rel, raw in current_members.items():
            target = root / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(raw)
        unknown_cost = {"raw_requests": 1, "charged_rest_units": 1, "graphql_points": 0, "unknown_requests": None}
        self._write(root / "index.json", self._day_index(expected, head_sha, report_301, current_members,
                                                         cost=unknown_cost))
        self._write(root / "provenance.json", {
            "event": "schedule", "head_branch": expected["default_branch"], "head_sha": head_sha,
            "run_id": "301", "run_attempt": 1, "workflow_path": expected["workflow_path"],
            "repository": expected["repository"], "repository_id": expected["repository_id"],
            "artifacts": {"mode_marker_name": "ci-reader-mode",
                          "report_artifact_name": "ci-operational-inventory-report",
                          "day_artifact_name": day_artifact},
        })
        context = root / "expected-context.json"
        self._write(context, expected)
        # Earlier runs 200-1 and 300-1 in retained-artifacts.json.
        day_200 = {page_200["payload"]["member"]: (source / "200-1" / day_artifact
                                                   / page_200["payload"]["member"]).read_bytes()}
        day_200["index.json"] = kernel.canonical_json(self._day_index(expected, head_sha, report_200, day_200))
        src_300_run = c300_orig["produced_by"]["attempt_sources"][0]["member"]["payload"]["member"]
        src_300_job = w9700["inventory_join"]["sources"][0]["member"]["payload"]["member"]
        day_300 = {
            src_300_run: (source / "300-1" / day_artifact / src_300_run).read_bytes(),
            src_300_job: (source / "300-1" / day_artifact / src_300_job).read_bytes(),
            census_300_member: census_300_raw,
            verif_300_member: verif_300_raw,
        }
        day_300["index.json"] = kernel.canonical_json(self._day_index(expected, head_sha, report_300, day_300,
                                                                      cost=unknown_cost))
        runs = [
            self._history_run_entry(root, "200", expected, head_sha, [
                ("run_report", "ci-operational-inventory-report", {"reading-run-report.json": report_200_raw}),
                ("inventory_day", day_artifact, day_200),
            ], 6000),
            self._history_run_entry(root, "300", expected, head_sha, [
                ("mode_marker", "ci-reader-mode", {"mode.json": marker_300_raw}),
                ("run_report", "ci-operational-inventory-report", {"reading-run-report.json": report_300_raw}),
                ("inventory_day", day_artifact, day_300),
            ], 6010),
        ]
        self._write(root / "retained-artifacts.json", {"schema_revision": 1, "runs": runs})
        return root, context

    def test_examples_v5_cli_and_exact_reason_failure(self):
        path = _neutral_catalogue(self).with_name("legacy-examples-v5.json")
        run = _oracle("--examples-v5", str(path))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertEqual(sum(line.startswith("PASS ") for line in run.stdout.splitlines()), 29)
        self.assertIn("TOTAL legacy_v5 PASS=29 FAIL=0 NOT_IMPLEMENTED=0", run.stdout)
        examples = _load(path)
        examples["invalid"][0]["expected"]["reasons"][0]["code"] = "source_coverage"
        mutated = self._scratch() / "examples.json"
        self._write(mutated, examples)
        run = _oracle("--examples-v5", str(mutated))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn("FAIL mapping-to-consumer-source legacy_v5 -- reasons:", run.stdout)
        self.assertIn("TOTAL legacy_v5 PASS=28 FAIL=1 NOT_IMPLEMENTED=0", run.stdout)

    def test_examples_v5_refuses_missing_and_malformed_cases(self):
        original = _load(_neutral_catalogue(self).with_name("legacy-examples-v5.json"))
        target = self._scratch() / "examples.json"
        for fault in ("missing", "duplicate", "invalid-list", "expected", "missing-observation", "strict-json"):
            with self.subTest(fault=fault):
                examples = copy.deepcopy(original)
                if fault == "missing":
                    examples["invalid"].pop()
                elif fault == "duplicate":
                    examples["valid"].append(copy.deepcopy(examples["valid"][0]))
                elif fault == "invalid-list":
                    examples["invalid"] = {}
                elif fault == "expected":
                    examples["valid"][0]["expected"] = None
                elif fault == "missing-observation":
                    del examples["valid"][0]["expected"]["part_digest"]
                self._write(target, examples)
                if fault == "strict-json":
                    target.write_bytes(b'{"valid":[],"valid":[],"invalid":[]}')
                run = _oracle("--examples-v5", str(target))
                self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                self.assertIn("FAIL", run.stdout)
                self.assertIn("NOT_IMPLEMENTED=0", run.stdout)

    def test_self_test_combines_examples_and_selected_catalogue(self):
        catalogue = _neutral_catalogue(self)
        path = catalogue.with_name("legacy-examples-v5.json")
        row = next(row for row in kernel.Bundle(catalogue).cases if row.operation == "field_schema")
        run = _oracle("--self-test", "--examples-v5", str(path), "--catalogue", str(catalogue),
                      "--operation", "field_schema", "--case", row.case_id)
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn("PASS operational_pair.OPAIR01-05", run.stdout)
        self.assertIn("PASS inventory.K03-mapped-repositories", run.stdout)
        self.assertLess(run.stdout.index("TOTAL self-test"), run.stdout.index("PASS window-join legacy_v5"))
        self.assertLess(run.stdout.index("TOTAL legacy_v5"), run.stdout.index(f"PASS {row.case_id} field_schema"))
        self.assertIn("TOTAL all PASS=1 FAIL=0 NOT_IMPLEMENTED=0", run.stdout)
        run = _oracle("--self-test", "--examples-v5", str(path))
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn("TOTAL legacy_v5 PASS=29 FAIL=0 NOT_IMPLEMENTED=0", run.stdout)
        examples = _load(path)
        examples["invalid"][0]["expected"]["reasons"][0]["code"] = "source_coverage"
        mutated = self._scratch() / "examples.json"
        self._write(mutated, examples)
        run = _oracle("--self-test", "--examples-v5", str(mutated))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn("TOTAL legacy_v5 PASS=28 FAIL=1 NOT_IMPLEMENTED=0", run.stdout)

    def test_operational_pair_provenance_and_usage_controls(self):
        root, context = self._closed_pair()
        self._run_pair(root, context, valid=True, state="data_closed")
        original = _load(root / "provenance.json")
        for key, value, check in (
            ("event", "push", "OPAIR01"), ("event", "workflow_dispatch", "OPAIR01"),
            ("run_attempt", 2, "OPAIR01"), ("run_id", "401", "OPAIR01"), ("head_branch", "wrong-branch", "OPAIR01"),
            ("repository", "example-org/repo-7", "OPAIR01"), ("repository_id", "999", "OPAIR01"),
            ("head_sha", "f" * 40, "OPAIR04"),
        ):
            with self.subTest(key=key, value=value):
                self._write(root / "provenance.json", {**original, key: value})
                self._run_pair(root, context, valid=False, check=check)
        self._write(root / "provenance.json", original)
        for args in (("--operational-pair", str(root)),
                     ("--operational-pair", str(root), "--catalogue", str(_neutral_catalogue(self))),
                     ("--operational-pair", str(root), "--expected-context", str(context)),
                     ("--expected-context", str(context), "--catalogue", str(_neutral_catalogue(self)))):
            with self.subTest(args=args):
                run = _oracle(*args)
                self.assertEqual(run.returncode, 2, run.stdout + run.stderr)

    def test_operational_pair_artifact_profile_and_scope_controls(self):
        root, context = self._closed_pair()
        self._run_pair(root, context, valid=True, state="data_closed")
        originals = {name: _load(root / name) for name in
                     ("provenance.json", "mode.json", "reading-run-report.json", "index.json", context.name)}
        for fault, check in (("artifact", "OPAIR02"), ("profile", "OPAIR04"), ("revision", "OPAIR04"),
                             ("caps", "OPAIR02"), ("seeded", "OPAIR05"), ("two-items", "OPAIR05"),
                             ("view", "OPAIR02"), ("source-digest", "OPAIR02"), ("part-bytes", "OPAIR02"),
                             ("part-order", "OPAIR02"), ("part-missing", "OPAIR02"), ("symlink", "OPAIR02")):
            with self.subTest(fault=fault):
                values = copy.deepcopy(originals)
                if fault == "artifact":
                    values["provenance.json"]["artifacts"]["report_artifact_name"] = "reading-run-report"
                elif fault == "profile":
                    values[context.name]["query_profile_digest"] = _sha(b"changed-profile")
                elif fault == "revision":
                    values["index.json"]["producer_revision"] = "e" * 40
                elif fault == "caps":
                    report = values["reading-run-report.json"]
                    report["part"]["caps"]["core"] = 999
                    report["part_digest"] = kernel.canonical_digest(report["part"])
                elif fault == "seeded":
                    values["mode.json"]["mode"] = "seeded"
                elif fault == "two-items":
                    report = values["reading-run-report.json"]
                    report["part"]["items"].append(copy.deepcopy(report["part"]["items"][0]))
                    report["part_digest"] = kernel.canonical_digest(report["part"])
                elif fault == "view":
                    values["index.json"]["request_inventory_view"]["inventory_ref"]["root"]["run_id"] = "201"
                elif fault == "source-digest":
                    values["index.json"]["source_digest"] = _sha(b"wrong")
                elif fault == "part-order":
                    values["index.json"]["parts"].reverse()
                    values["index.json"]["source_digest"] = kernel.canonical_digest(values["index.json"]["parts"])
                elif fault == "part-missing":
                    values["index.json"]["parts"][0]["name"] = "missing.json"
                    values["index.json"]["source_digest"] = kernel.canonical_digest(values["index.json"]["parts"])
                for name, value in values.items():
                    self._write(root / name, value)
                member = root / originals["index.json"]["parts"][0]["name"]
                raw = member.read_bytes()
                if fault == "part-bytes":
                    member.write_bytes(raw + b" ")
                elif fault == "symlink":
                    member.unlink()
                    member.symlink_to(context)
                self._run_pair(root, context, valid=False, check=check)
                if fault == "symlink":
                    member.unlink()
                member.write_bytes(raw)

    def test_operational_pair_partial_and_journal_unknown_states(self):
        # The canonical continuation keeps its page in run 200's artifact.
        root, context = self._pair_fixture()
        report = self._run_pair(root, context, valid=True, state="partial")
        self.assertEqual(len(report["unverified"]), 1, report)
        self.assertIn("run 200 attempt 1", report["unverified"][0]["detail"])

        # Retained page bytes close the data. An open census is not open data,
        # and unknown charges stay null rather than zero.
        root, context = self._closed_pair()
        census_name, verification_name = self._proof(root, "census"), self._proof(root, "verification")
        self.assertEqual(_load(root / census_name)["state"], "open")
        report = self._run_pair(root, context, valid=True, state="data_closed")
        self.assertEqual(report["unverified"], [])
        index = _load(root / "index.json")
        index["cost"] = {**index["cost"], "charged_rest_units": None, "unknown_requests": None}
        self._write(root / "index.json", index)
        self._run_pair(root, context, valid=True, state="data_closed")

        # A terminal label without source-backed finalization is not evidence.
        part = _load(root / verification_name)
        part["journal_state"] = "terminal_unknown"
        self._write(root / verification_name, part)
        self._rebind(root)
        self._run_pair(root, context, valid=False, check="OPAIR03")

        # Real terminal_unknown positive control: closed R7 data survives with
        # null unknown_requests when retained public history derives terminal_unknown.
        unknown_root, unknown_context = self._terminal_unknown_pair()
        unknown_report = self._run_pair(unknown_root, unknown_context, valid=True, state="terminal_unknown")
        self.assertEqual(unknown_report["unverified"], [])
        self.assertIs(unknown_report["r7_data_closed"], True)
        # Removing the earlier verifier run leaves terminal_unknown unproven.
        registry = _load(unknown_root / "retained-artifacts.json")
        registry["runs"] = [row for row in registry["runs"] if row["run_id"] != "300"]
        shutil.rmtree(unknown_root / "history/300-1")
        self._write(unknown_root / "retained-artifacts.json", registry)
        self._run_pair(unknown_root, unknown_context, valid=False, check="OPAIR03")

        # Open data: no journal part may claim this acquisition yet.
        report = _load(root / "reading-run-report.json")
        inventory = report["items"][0]["inventory"]
        inventory["result_digest"] = None
        inventory["frontier"].update(state="open", connections_digest=None, read_completed_at=None)
        self._write(root / "reading-run-report.json", report)
        index = _load(root / "index.json")
        for name in (census_name, verification_name):
            (root / name).unlink()
        index["parts"] = [row for row in index["parts"] if row["name"] not in (census_name, verification_name)]
        index["traversal_complete"] = False
        index["unknown_reasons"] = ["traversal_incomplete"]
        self._write(root / "index.json", index)
        self._rebind(root)
        self._run_pair(root, context, valid=True, state="partial")
        inventory["request_journal_complete"] = True
        self._write(root / "reading-run-report.json", report)
        self._rebind(root)
        self._run_pair(root, context, valid=False, check="OPAIR03")

    def test_operational_pair_complete_journal_needs_bound_final_proof(self):
        """Complete journals require retained public history, never state labels."""
        # terminal_complete under a derived release pin, never real release qualification.
        complete_root, complete_context = self._complete_journal_pair()
        report = self._run_pair(complete_root, complete_context, valid=True, state="terminal_complete")
        self.assertEqual(report["unverified"], [])

        # Final labels without retained public history or source proof fail.
        for state in ("complete", "terminal_unknown"):
            with self.subTest(state=state):
                root, context = self._closed_pair()
                name = self._proof(root, "verification")
                part = _load(root / name)
                part["journal_state"] = state
                self._write(root / name, part)
                if state == "complete":
                    self._claim_complete(root)
                self._rebind(root)
                self._run_pair(root, context, valid=False, check="OPAIR03")

        # Omitting the optional registry refuses a complete journal that cites earlier runs.
        (complete_root / "retained-artifacts.json").unlink()
        shutil.rmtree(complete_root / "history")
        self._run_pair(complete_root, complete_context, valid=False, check="OPAIR03")

    def test_operational_pair_retained_artifacts_registry_controls(self):
        """Negative controls for the closed retained-artifacts.json registry."""
        for fault, check in (
            ("current-path-alias", "OPAIR02"),
            ("current-hardlink-alias", "OPAIR02"),
            ("digest-mismatch", "OPAIR02"),
            ("foreign-repository", "OPAIR02"),
            ("foreign-branch", "OPAIR01"),
            ("unaccepted-revision", "OPAIR04"),
            ("seeded-artifact-mode", "OPAIR05"),
            ("closed-schema-extra-key", "OPAIR02"),
            ("missing-required-binding", "OPAIR03"),
        ):
            with self.subTest(fault=fault):
                root, context = self._complete_journal_pair()
                registry = _load(root / "retained-artifacts.json")
                if fault == "current-path-alias":
                    run_306 = next(row for row in registry["runs"] if row["run_id"] == "306")
                    marker = next(row for row in run_306["artifacts"] if row["kind"] == "mode_marker")
                    old = root / marker["members"][0]["path"]
                    old.unlink()
                    marker["members"][0]["path"] = "mode.json"
                    marker["members"][0]["digest"] = _sha((root / "mode.json").read_bytes())
                elif fault == "current-hardlink-alias":
                    run_306 = next(row for row in registry["runs"] if row["run_id"] == "306")
                    marker = next(row for row in run_306["artifacts"] if row["kind"] == "mode_marker")
                    target = root / marker["members"][0]["path"]
                    target.unlink()
                    os.link(root / "mode.json", target)
                    marker["members"][0]["digest"] = _sha(target.read_bytes())
                elif fault == "digest-mismatch":
                    run_200 = next(row for row in registry["runs"] if row["run_id"] == "200")
                    day = next(row for row in run_200["artifacts"] if row["kind"] == "inventory_day")
                    member = next(row for row in day["members"] if row["member"] != "index.json")
                    path = root / member["path"]
                    path.write_bytes(path.read_bytes() + b" ")
                elif fault == "foreign-repository":
                    run_306 = next(row for row in registry["runs"] if row["run_id"] == "306")
                    run_306["repository"] = "foreign-org/foreign-repo"
                elif fault == "foreign-branch":
                    run_306 = next(row for row in registry["runs"] if row["run_id"] == "306")
                    for field in ("run", "attempt"):
                        path = root / run_306[field]["response"]["path"]
                        data = _load(path)
                        data["head_branch"] = "other-branch"
                        self._write(path, data)
                        run_306[field]["response"]["digest"] = _sha(path.read_bytes())
                elif fault == "unaccepted-revision":
                    run_306 = next(row for row in registry["runs"] if row["run_id"] == "306")
                    for field in ("run", "attempt"):
                        path = root / run_306[field]["response"]["path"]
                        data = _load(path)
                        data["head_sha"] = "f" * 40
                        self._write(path, data)
                        run_306[field]["response"]["digest"] = _sha(path.read_bytes())
                elif fault == "seeded-artifact-mode":
                    run_306 = next(row for row in registry["runs"] if row["run_id"] == "306")
                    run_306["artifacts"][0]["mode"] = "seeded"
                elif fault == "closed-schema-extra-key":
                    registry["unexpected"] = True
                elif fault == "missing-required-binding":
                    registry["runs"] = [row for row in registry["runs"] if row["run_id"] != "303"]
                    shutil.rmtree(root / "history/303-1")
                self._write(root / "retained-artifacts.json", registry)
                self._run_pair(root, context, valid=False, check=check)

    def _public_reduction(self, root, context):
        """Reduce real retained public files through the adapter; return evidence, part and result."""
        from api42_oracle import journal
        from api42_oracle import operational_pair as pair

        expected, provenance = _load(context), _load(root / "provenance.json")
        index, report = _load(root / "index.json"), _load(root / "reading-run-report.json")
        members = {row["name"]: (root / row["name"]).read_bytes() for row in index["parts"]}
        transport = {name: (root / name).read_bytes() for name in ("mode.json", "reading-run-report.json")}
        registry, _ = pair._registry(root, set(members) | set(pair._PAIR_FILES) | {context.name, pair._REGISTRY})
        schemas = kernel.Bundle(_neutral_catalogue(self)).schemas
        files, runs = pair._history(registry, schemas, expected, provenance, report["part"],
                                    report["items"][0]["inventory"], members, transport)
        evidence = pair._PublicJournalEvidence(files, runs, expected, schemas)
        part = kernel.strict_loads(next(raw for name, raw in members.items() if name.startswith("proof/verification/")))
        parts, censuses, reports = pair._journal_history(evidence, part, report)
        return evidence, part, pair._derive_journal(evidence, reports, censuses, parts)

    def test_operational_pair_unresolved_witness_failures_reach_terminal_unknown(self):
        # The first four targets' witnesses are valid. The last archive really
        # holds 9204, but its missing close is an unresolved job, not no attempt.
        root, context = self._unresolved_terminal_pair()
        evidence, part, result = self._public_reduction(root, context)
        state, targets, _, verified, failures = result[:5]
        self.assertEqual({key[:2] for key in verified}, {(200, 1), (777, 1), (777, 2), (777, 3)})
        self.assertEqual(failures[777, 4], {(307, 1), (308, 1)})
        self.assertEqual(targets[777, 4], "terminal_unresolved")
        self.assertEqual(state, "terminal_unknown")
        unresolved = next(row for row in part["jobs"] if row["job"]["job_id"] == "9204")
        self.assertEqual(evidence.witness(unresolved), (False, True))
        self._run_pair(root, context, valid=True, state="terminal_unknown")
        # An unresolved job receives no positive closure credit.
        part["journal_state"] = "complete"
        self._write(root / self._proof(root, "verification"), part)
        self._claim_complete(root)
        self._rebind(root)
        self._run_pair(root, context, valid=False, check="OPAIR03")

    def test_operational_pair_missing_release_fields_do_not_crash_terminal_unknown(self):
        for release in ("envelope", "null", "unretained"):
            with self.subTest(release=release):
                # An old envelope without optional fields is not a released
                # reader. With no matching pin it is unverified, never a crash.
                root, context = self._unresolved_terminal_pair(release=release, pins=[])
                evidence, part, result = self._public_reduction(root, context)
                self.assertIs(evidence.phase(part), False)
                self.assertEqual(result[0], "terminal_unknown")
                self._run_pair(root, context, valid=True, state="terminal_unknown")

    def test_operational_pair_verifier_exclusion_uses_public_phase(self):
        root, context = self._exclusion_pair("303", "303")
        evidence, part, result = self._public_reduction(root, context)
        self.assertEqual(evidence.attempts, {})  # no controlled-attempt companions
        self.assertEqual(evidence.nonpublic_by_digest, {})
        self.assertEqual(result[2]["state"], "closed")
        self.assertEqual(result[0], "complete")
        self._run_pair(root, context, valid=True, state="terminal_complete")

    def test_operational_pair_verifier_exclusion_rejects_foreign_phase(self):
        root, context = self._exclusion_pair("303", "303")
        _, _, positive = self._public_reduction(root, context)
        self.assertEqual(positive[0], "complete")
        self._run_pair(root, context, valid=True, state="terminal_complete")
        for relabel in (False, True):
            with self.subTest(relabel=relabel):
                root, context = self._exclusion_pair("302", "303", relabel=relabel)
                self._run_pair(root, context, valid=False, check="OPAIR03")

    def test_operational_pair_release_pins_bind_raw_reader_bytes(self):
        root, context = self._complete_journal_pair()
        # The retained release is the entire raw fixture reader, not an
        # envelope; source hashing no longer depends on an AST allowlist.
        part = _load(root / self._proof(root, "verification"))
        reference = part["phase"]["reader_release"]
        registry = _load(root / "retained-artifacts.json")
        member = next(member for run in registry["runs"] for artifact in run["artifacts"]
                      for member in artifact["members"] if member["member"] == reference["payload"]["member"])
        reader = (root / member["path"]).read_bytes()
        self.assertEqual(_sha(reader), _load(context)["release_pins"][0]["reader_source_digest"])
        self._run_pair(root, context, valid=True, state="terminal_complete")
        from api42_oracle import operational_pair as pair

        cases = (
            ("missing-pin", "307", "release_pin_missing", "unverified"),
            ("other-revision", "307", "release_pin_missing", "unverified"),
            ("missing-member", "307", "release_member_missing", "unverified"),
            ("profile-differs", "307", "release_profile_differs", "invalid"),
            ("bytes-differ", "307", "release_source_differs", "invalid"),
            ("historical-bytes-differ", "303", "release_source_differs", "invalid"),
        )
        for fault, target_run, expected_issue, expected_kind in cases:
            with self.subTest(fault=fault):
                def transform(run_id, kind, value, members):
                    if (run_id, kind) != (target_run, "verification"):
                        return
                    if fault in ("bytes-differ", "historical-bytes-differ"):
                        # Internally consistent retained member and binding; only
                        # the independently supplied release pin disagrees.
                        raw = b"not the independently pinned reader"
                        ref = {"payload": {"run_id": run_id, "run_attempt": 1,
                                           "member": "proof/source/" + _sha(raw)[7:] + ".bin"}, "digest": _sha(raw)}
                        members[ref["payload"]["member"]] = raw
                        value["phase"]["reader_release"] = ref
                        value["binding"]["reader_source_digest"] = _sha(raw)
                    elif fault == "missing-member":
                        raw = b"absent reader member"
                        value["phase"]["reader_release"] = {
                            "payload": {"run_id": run_id, "run_attempt": 1,
                                        "member": "proof/source/" + _sha(raw)[7:] + ".bin"},
                            "digest": _sha(raw),
                        }
                root, context = self._complete_journal_pair(transform)
                expected = _load(context)
                if fault == "missing-pin":
                    expected["release_pins"] = []
                elif fault == "other-revision":
                    expected["release_pins"][0]["producer_revision"] = "f" * 40
                elif fault == "profile-differs":
                    expected["release_pins"][0]["query_profile_digest"] = _sha(b"other-profile")
                self._write(context, expected)
                _, _, derived = self._public_reduction(root, context)
                derived_state, _, _, _, failures, release_issues = derived
                self.assertEqual(derived_state, "open")
                self.assertFalse(any(failures.values()), failures)
                matched = [issue for run, issue in release_issues if run["run_id"] == target_run]
                self.assertEqual(matched, [expected_issue], release_issues)
                self.assertEqual(pair._RELEASE_ISSUES[expected_issue], expected_kind)
                report = self._run_pair(root, context, valid=False, check="OPAIR03")
                self.assertIn(expected_issue, report["errors"][0]["detail"], report)

    def test_mapped_repository_class_scope_and_identity(self):
        from api42_oracle.operational_pair import _self_repositories, validate_mapped_repositories

        snapshot, records = _self_repositories()
        result = validate_mapped_repositories(snapshot, records)
        self.assertEqual(result.outcome, "accept")
        self.assertEqual(result.observations["required_repositories"],
                         ["cybermonklabs/legion"] + [f"example-org/repo-{number}" for number in range(2, 8)])
        self.assertEqual(result.observations["capacity_repository"], "cybermonklabs/legion")
        self.assertFalse(any(result.observations["proven_service"].values()))
        self.assertEqual(records[6]["demand"]["repository"]["default_branch"], "custom-default-branch")
        self.assertEqual(result.observations["later_repositories"], [])
        self.assertEqual(set(result.observations["repository_status"].values()), {"valid"})
        for fault in ("missing", "branch", "id", "owner", "population", "workflow", "exclude-twice",
                      "mixed-other", "service-transfer", "shared-id", "empty-snapshot", "unreadable-snapshot"):
            with self.subTest(fault=fault):
                changed, frozen = copy.deepcopy(records), copy.deepcopy(snapshot)
                if fault == "missing":
                    changed.pop()
                elif fault == "branch":
                    changed[6]["demand"]["repository"]["default_branch"] = "main"
                elif fault == "id":
                    changed[1]["population"]["repository_id"] = changed[0]["population"]["repository_id"]
                elif fault == "owner":
                    changed[1]["budget_owner_id"] = changed[0]["budget_owner_id"]
                elif fault == "population":
                    changed[1]["demand"]["items"][1]["control"]["population_ref"] = {}
                elif fault == "workflow":
                    changed[1]["operational_workflow_path"] = ".github/workflows/other.yaml"
                elif fault == "exclude-twice":
                    changed[1]["excluded_workflow_paths"].append(changed[1]["operational_workflow_path"])
                elif fault == "mixed-other":
                    changed[1]["demand"]["items"].append({"item_id": "item-3", "kind": "r1_window"})
                elif fault == "service-transfer":
                    changed[1]["measured"] = {"repository_id": changed[0]["population"]["repository_id"]}
                    changed[1]["measurement_ref"] = {}
                elif fault == "shared-id":
                    frozen["projects"][1]["repository_id"] = frozen["projects"][0]["repository_id"]
                elif fault == "empty-snapshot":
                    frozen["projects"] = []
                elif fault == "unreadable-snapshot":
                    frozen = None
                self.assertEqual(validate_mapped_repositories(frozen, changed).outcome, "reject")

    def test_mapped_repository_service_is_independent(self):
        from api42_oracle.operational_pair import _self_repositories, _self_service, validate_mapped_repositories

        snapshot, records = _self_repositories()
        _self_service(records[1])
        result = validate_mapped_repositories(snapshot, records)
        self.assertEqual(result.outcome, "accept")
        # A recomputed binding of a derived measurement is structure, not service.
        self.assertTrue(result.observations["measurement_bound"]["example-org/repo-2"])
        self.assertFalse(result.observations["measurement_bound"]["cybermonklabs/legion"])
        self.assertFalse(any(result.observations["proven_service"].values()))
        self.assertFalse(result.observations["r5_credit"])
        # A schema-shaped demand measurement without independent bytes binds nothing.
        records[2]["demand"]["proven_service"] = copy.deepcopy(records[1]["demand"]["proven_service"])
        result = validate_mapped_repositories(snapshot, records)
        self.assertEqual(result.outcome, "accept")
        self.assertFalse(result.observations["measurement_bound"]["example-org/repo-3"])
        measured = records[1]["measured"]
        measured["repository_id"] = records[0]["population"]["repository_id"]
        reference = records[1]["measurement_ref"]
        reference["files"][0]["digest"] = kernel.canonical_digest(measured)
        reference["digest"] = kernel.canonical_digest(reference["files"])
        self.assertEqual(validate_mapped_repositories(snapshot, records).outcome, "reject")

    def test_mapped_repository_t0_and_later_additions(self):
        from api42_oracle.operational_pair import _self_repositories, validate_mapped_repositories

        snapshot, records = _self_repositories()
        before = copy.deepcopy(snapshot)
        before["captured_at"] = "2026-01-31T00:00:00Z"
        before["projects"].pop()
        at_t0 = {**snapshot, "previous": before}
        self.assertEqual(validate_mapped_repositories(at_t0, records[:-1]).outcome, "reject")
        self.assertEqual(validate_mapped_repositories(at_t0, records).outcome, "accept")
        # Snapshots from before and after T0 cannot show whether repo-7 was mapped at T0.
        after = {**snapshot, "captured_at": "2026-02-02T00:00:00Z", "previous": before}
        self.assertEqual(validate_mapped_repositories(after, records[:-1]).outcome, "reject")
        after["previous"] = at_t0
        self.assertEqual(validate_mapped_repositories(after, records[:-1]).outcome, "reject")
        after["projects"] = after["projects"][1:]
        result = validate_mapped_repositories(after, records)
        self.assertEqual(result.outcome, "accept")
        self.assertIn("cybermonklabs/legion", result.observations["required_repositories"])
        # A repository first mapped after T0 is reported and changes no other result.
        later = {**snapshot, "captured_at": "2026-02-02T00:00:00Z",
                 "previous": {**before, "captured_at": snapshot["t0"]}}
        result = validate_mapped_repositories(later, records[:-1])
        self.assertEqual(result.outcome, "accept")
        self.assertEqual(result.observations["later_repositories"], ["example-org/repo-7"])
        self.assertEqual(result.observations["repository_status"]["example-org/repo-7"], "missing")
        self.assertEqual(len(result.observations["required_repositories"]), 6)
        duplicate = copy.deepcopy(snapshot)
        duplicate["projects"].append(copy.deepcopy(duplicate["projects"][0]))
        self.assertEqual(validate_mapped_repositories(duplicate, records).outcome, "accept")


class PairAdmissionRegressionTests(unittest.TestCase):
    """Local admission controls, not actual-source or measured-service proof.

    Contract basis: v42 Physical request and page rows, Data closure, journals
    and view binding, Operational scheduled execution, and One own-token
    inventory. The recorded cost/reason rulings and mapped-repository K03 row
    apply too. No withdrawn eight-template member list is used here.

    The v1 index example has no closed traversal proof. These tests retain its
    native open census and verification objects, and claim no real source,
    authority, R7 day, price, backlog, service or production qualification.
    Missing identity/source members are tested using delivered fixture members,
    not an invented traversal filename or schema. Arbitrary-name rejection
    needs the writer's delivered artifact/member table, not a guessed allowlist.
    """

    @staticmethod
    def _bytes(value):
        # ASCII keys and fixture numbers make sorted compact JSON their RFC
        # 8785 representation, independent of the checker's implementation.
        return json.dumps(value, sort_keys=True, ensure_ascii=False,
                          separators=(",", ":"), allow_nan=False).encode("utf-8")

    def _digest(self, value):
        return _sha(self._bytes(value))

    def _write(self, path, value):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(self._bytes(value))

    def _fixture(self, *, refetch=True):
        """Return acquisition-only closed data with an explicitly journaled refetch.

        Run 200's paid request stays byte-equal. Run 400 may issue a new paid
        request and retain the byte-identical response under its own payload.
        No census or verification claim is retained: a refetch ends any old
        verification phase, and a new verifier must run after data recloses.
        Without refetch the copy alone never changes the page owner, run 200.
        """
        # Composition preserves the CLI owner's methods without discovering
        # or rerunning its tests through inheritance.
        helper = OracleCLITests()
        self.addCleanup(helper.doCleanups)
        root, context = helper._pair_fixture()
        report, index = _load(root / "reading-run-report.json"), _load(root / "index.json")
        inventory = report["items"][0]["inventory"]
        page = inventory["pages"][0]
        source = (_neutral_catalogue(self).parent
                  / "cases/index-format/01-operational-valid/members/200-1"
                  / ("ci-inventory-day-" + index["day"]) / page["payload"]["member"])
        retained = helper._retain(root, page["payload"]["member"], source.read_bytes())
        self.assertEqual(retained["digest"], page["digest"])
        index = _load(root / "index.json")
        removed = [row for row in index["parts"] if row["name"].startswith(("proof/census/", "proof/verification/"))]
        index["parts"] = [row for row in index["parts"] if row not in removed]
        for row in removed:
            (root / row["name"]).unlink()
        self._write(root / "index.json", index)
        if refetch:
            earlier = next(request for request in inventory["requests"]
                           if request["request"] == page["completed_by"])
            fresh = {**copy.deepcopy(earlier), "run_id": report["run_id"], "run_attempt": report["run_attempt"],
                     "request": "00000000-0000-4000-8000-000000000400/1"}
            inventory["requests"].append(fresh)
            page["completed_by"], page["payload"] = fresh["request"], retained["payload"]
            self._write(root / "reading-run-report.json", report)
            index = _load(root / "index.json")
            for name in ("raw_requests", "charged_rest_units"):
                index["cost"][name] += 1
            self._write(root / "index.json", index)
        self._bind(root)
        return root, context

    def _journal_fixture(self):
        """Retain the open claim without a refetch, using registry-bound run 200 bytes."""
        helper = OracleCLITests()
        self.addCleanup(helper.doCleanups)
        return helper._closed_pair()

    def _bind(self, root):
        """Rebind exact transport bytes, never derive an expected verdict."""
        report = _load(root / "reading-run-report.json")
        inventory = report["items"][0]["inventory"]
        index = _load(root / "index.json")
        index["request_inventory_view"]["inventory_ref"] = {
            **copy.deepcopy(inventory["acquisition"]), "result_digest": inventory["result_digest"]}
        report_digest = _sha((root / "reading-run-report.json").read_bytes())
        marker_digest = _sha((root / "mode.json").read_bytes())
        census_rows = [row for row in index["parts"] if row["name"].startswith("proof/census/")]
        for row in census_rows:
            value = _load(root / row["name"])
            value["produced_by"]["report"]["digest"] = report_digest
            value["produced_by"]["marker"]["digest"] = marker_digest
            self._write(root / row["name"], value)
        for row in index["parts"]:
            if row["name"].startswith("proof/verification/"):
                value = _load(root / row["name"])
                value["verifier"]["report"]["digest"] = report_digest
                value["verifier"]["marker"]["digest"] = marker_digest
                if value["census"] is not None:
                    name = value["census"]["payload"]["member"]
                    value["census"]["digest"] = _sha((root / name).read_bytes())
                self._write(root / row["name"], value)
        self._manifest(root, index)

    def _manifest(self, root, index):
        index["parts"].sort(key=lambda row: row["name"].encode("utf-8"))
        for row in index["parts"]:
            row["digest"] = _sha((root / row["name"]).read_bytes())
        index["source_digest"] = self._digest(index["parts"])
        self._write(root / "index.json", index)

    def _verdict(self, root, context):
        run = _oracle("--operational-pair", str(root), "--expected-context", str(context),
                      "--catalogue", str(_neutral_catalogue(self)))
        self.assertIn(run.returncode, (0, 1), run.stdout + run.stderr)
        value = json.loads(run.stdout.splitlines()[0])
        self.assertEqual(run.returncode, 0 if value["valid"] else 1, run.stdout + run.stderr)
        for name in ("r5_credit", "serves_seeded", "c_production_two_day_pass"):
            self.assertIs(value[name], False, value)
        return value

    def _baseline(self, root, context, state="data_closed"):
        value = self._verdict(root, context)
        self.assertIs(value["valid"], True, value)
        self.assertEqual(value["state"], state, value)

    def _no_closed_credit(self, root, context):
        value = self._verdict(root, context)
        self.assertFalse(value["closed_data_credit"], value)
        self.assertFalse(value["r7_data_closed"], value)

    def _rejected(self, root, context):
        value = self._verdict(root, context)
        self.assertIs(value["valid"], False, value)

    def _complete_claim(self, root):
        report = _load(root / "reading-run-report.json")
        entry = report["items"][0]
        entry["inventory"]["request_journal_complete"] = True
        entry["state"], entry["unread_reason"] = "complete", None
        entry["slices"][0]["state"] = "complete"
        self._write(root / "reading-run-report.json", report)
        self._bind(root)

    def test_page_digest_must_match_retained_bytes(self):
        # v42 Page.payload hashes its retained bytes, independently of index.parts.
        root, context = self._fixture()
        self._baseline(root, context)
        report = _load(root / "reading-run-report.json")
        member = report["items"][0]["inventory"]["pages"][0]["payload"]["member"]
        (root / member).write_bytes((root / member).read_bytes() + b"\n")
        # The manifest is valid for the changed bytes. Only the Page digest
        # still describes the original response.
        self._manifest(root, _load(root / "index.json"))
        self._no_closed_credit(root, context)

    def test_missing_page_bytes_cannot_retain_closed_credit(self):
        root, context = self._fixture()
        self._baseline(root, context)
        report = _load(root / "reading-run-report.json")
        member = report["items"][0]["inventory"]["pages"][0]["payload"]["member"]
        index = _load(root / "index.json")
        index["parts"] = [row for row in index["parts"] if row["name"] != member]
        (root / member).unlink()
        self._manifest(root, index)
        self._no_closed_credit(root, context)

    def test_predecessor_payload_needs_bound_retained_bytes(self):
        root, context = self._fixture()
        self._baseline(root, context)
        # Identical member bytes in run 400 do not prove bytes in run 200.
        # Without run 400's refetch, run 200's paid request still completes
        # the page in run 200's artifact, which no registry entry binds.
        root, context = self._fixture(refetch=False)
        self._no_closed_credit(root, context)
        # The missing binding withholds credit. The page owner is consistent,
        # so the pair stays a valid partial input with one named gap.
        value = self._verdict(root, context)
        self.assertIs(value["valid"], True, value)
        self.assertEqual(value["state"], "partial", value)
        self.assertEqual(len(value["unverified"]), 1, value)
        self.assertIn("run 200 attempt 1", value["unverified"][0]["detail"], value)

    def test_page_completing_request_matches_payload_identity(self):
        # v42 Physical request and page rows: Page.completed_by names one
        # physical request of the payload's run and attempt. The retained
        # bytes stay digest-correct, and the request, transport and manifest
        # bindings are rebound, so only the completing identity differs.
        for field in ("run_id", "run_attempt"):
            with self.subTest(field=field):
                root, context = self._fixture()
                self._baseline(root, context)
                report = _load(root / "reading-run-report.json")
                inventory = report["items"][0]["inventory"]
                page = inventory["pages"][0]
                if field == "run_id":
                    # Run 200's paid request cannot complete a page in run 400's artifact.
                    other = next(request for request in inventory["requests"]
                                 if request["run_id"] != page["payload"]["run_id"])
                    self.assertEqual(other["run_attempt"], page["payload"]["run_attempt"])
                    page["completed_by"] = other["request"]
                else:
                    completing = next(request for request in inventory["requests"]
                                      if request["request"] == page["completed_by"])
                    completing["run_attempt"] = page["payload"]["run_attempt"] + 1
                self._write(root / "reading-run-report.json", report)
                self._bind(root)
                value = self._verdict(root, context)
                self.assertIs(value["valid"], False, value)
                self.assertEqual([row["check"] for row in value["errors"]], ["OPAIR02"], value)

    def test_complete_journal_requires_a_verification_part(self):
        root, context = self._journal_fixture()
        index = _load(root / "index.json")
        removed = [row for row in index["parts"] if row["name"].startswith("proof/verification/")]
        index["parts"] = [row for row in index["parts"] if row not in removed]
        for row in removed:
            (root / row["name"]).unlink()
        self._manifest(root, index)
        self._baseline(root, context)
        self._complete_claim(root)
        self._rejected(root, context)

    def test_complete_journal_cannot_use_open_verification(self):
        root, context = self._journal_fixture()
        self._baseline(root, context)
        self._complete_claim(root)
        self._rejected(root, context)

    def test_complete_journal_cannot_use_invalidated_verification(self):
        root, context = self._journal_fixture()
        index = _load(root / "index.json")
        name = next(row["name"] for row in index["parts"] if row["name"].startswith("proof/verification/"))
        proof = _load(root / name)
        page = _load(root / "reading-run-report.json")["items"][0]["inventory"]["pages"][0]
        proof["journal_state"] = "invalidated"
        proof["invalidation"] = {
            "invalidated_claim_digest": proof["claim"]["claim_digest"],
            "reason": "source_refetch_required", "detected_by": proof["verifier"]["run"],
            "detected_at": "2026-12-04T00:00:03.000000Z",
            "affected_pages": [{"family_id": page["family"], "connection": page["connection"], "index": page["index"]}],
            "reopening_run": None, "reopening_report": None,
            "first_new_item_send": None, "replacement_claim_digest": None}
        self._write(root / name, proof)
        self._bind(root)
        self._baseline(root, context)
        self._complete_claim(root)
        self._rejected(root, context)

    def test_verifier_report_and_marker_bind_exact_file_digests(self):
        for target in ("report", "marker"):
            with self.subTest(target=target):
                root, context = self._journal_fixture()
                self._baseline(root, context)
                index = _load(root / "index.json")
                name = next(row["name"] for row in index["parts"] if row["name"].startswith("proof/verification/"))
                proof = _load(root / name)
                proof["verifier"][target]["digest"] = _sha(b"different-retained-file")
                self._write(root / name, proof)
                # Do not repair the deliberately wrong inner file binding.
                self._manifest(root, index)
                self._rejected(root, context)

    def test_manifest_cannot_omit_retained_identity_or_source_members(self):
        # v42 parts is the complete manifest, not a caller-chosen subset.
        for member_kind in ("identities", "source"):
            with self.subTest(member_kind=member_kind):
                root, context = self._fixture()
                self._baseline(root, context)
                index = _load(root / "index.json")
                if member_kind == "identities":
                    member = "identities.json"
                else:
                    member = next(row["name"] for row in index["parts"]
                                  if row["name"].startswith("proof/source/")
                                  and row["name"] != _load(root / "reading-run-report.json")[
                                      "items"][0]["inventory"]["pages"][0]["payload"]["member"])
                index["parts"] = [row for row in index["parts"] if row["name"] != member]
                # Bytes remain present. Recomputing source_digest must not
                # make an incomplete manifest complete.
                self._manifest(root, index)
                self._no_closed_credit(root, context)

    def test_identity_rows_must_match_completed_identity_sets(self):
        root, context = self._fixture()
        self._baseline(root, context)
        index = _load(root / "index.json")
        # Empty retained rows cannot prove one completed job. No row schema
        # is invented to make this inconsistent assertion.
        index["completed_identity_sets"]["jobs"] = {"count": 1, "digest": _sha(b"unretained-job\n")}
        self._write(root / "index.json", index)
        self._no_closed_credit(root, context)

    def test_index_cost_has_exact_fixed_nullable_integer_fields(self):
        faults = ({}, {"extra": 0}, {"raw_requests": -1}, {"graphql_points": True},
                  {"unknown_requests": "0"}, {"charged_rest_units": 1.5})
        for fault in faults:
            with self.subTest(fault=fault):
                root, context = self._fixture()
                self._baseline(root, context)
                index = _load(root / "index.json")
                index["cost"] = {} if not fault else {**index["cost"], **fault}
                self._write(root / "index.json", index)
                self._rejected(root, context)

    def _partial(self, root):
        report = _load(root / "reading-run-report.json")
        inventory = report["items"][0]["inventory"]
        inventory["result_digest"] = None
        inventory["frontier"]["state"] = "open"
        inventory["frontier"]["connections_digest"] = None
        inventory["frontier"]["read_completed_at"] = None
        self._write(root / "reading-run-report.json", report)
        index = _load(root / "index.json")
        # No verification attempt is claimed for this acquisition-in-progress.
        removed = [row for row in index["parts"] if row["name"].startswith(("proof/census/", "proof/verification/"))]
        index["parts"] = [row for row in index["parts"] if row not in removed]
        for row in removed:
            (root / row["name"]).unlink()
        index["traversal_complete"] = False
        index["unknown_reasons"] = ["traversal_incomplete"]
        self._write(root / "index.json", index)
        self._bind(root)

    def test_unknown_reasons_obey_adopted_codes_order_and_closure_pairing(self):
        faults = ([], ["unfinished"], ["traversal_incomplete", "traversal_incomplete"],
                  ["unclosed_cursor", "traversal_incomplete"])
        for reasons in faults:
            with self.subTest(reasons=reasons):
                root, context = self._fixture()
                self._partial(root)
                self._baseline(root, context, "partial")
                index = _load(root / "index.json")
                index["unknown_reasons"] = reasons
                self._write(root / "index.json", index)
                self._rejected(root, context)

    def test_expected_context_requires_independent_run_and_attempt(self):
        for key in ("expected_run_id", "expected_run_attempt"):
            with self.subTest(missing=key):
                root, context = self._fixture()
                self._baseline(root, context)
                expected = _load(context)
                del expected[key]
                self._write(context, expected)
                self._rejected(root, context)

    def test_continuation_predecessor_is_earlier_and_attempt_one(self):
        for predecessor in ({"run_id": "500", "run_attempt": 1},
                            {"run_id": "200", "run_attempt": 2}):
            with self.subTest(predecessor=predecessor):
                root, context = self._fixture()
                self._baseline(root, context)
                report = _load(root / "reading-run-report.json")
                report["continues"] = predecessor
                self._write(root / "reading-run-report.json", report)
                self._bind(root)
                self._rejected(root, context)

    def test_required_repository_cannot_be_excluded_by_caller(self):
        import inspect
        from api42_oracle.operational_pair import _self_repositories, validate_mapped_repositories

        snapshot, records = _self_repositories()
        self.assertEqual(validate_mapped_repositories(snapshot, records).outcome, "accept")
        self.assertEqual(validate_mapped_repositories(snapshot, records[:-1]).outcome, "reject")
        # A clean removal of the unsafe keyword is also a valid correction.
        if "excluded" in inspect.signature(validate_mapped_repositories).parameters:
            result = validate_mapped_repositories(
                snapshot, records[:-1], excluded=(snapshot["projects"][-1]["default_repo"],))
            self.assertEqual(result.outcome, "reject", result.observations)

    def test_unobserved_t0_cannot_classify_new_repository_as_later(self):
        from api42_oracle.operational_pair import _self_repositories, validate_mapped_repositories

        snapshot, records = _self_repositories()
        self.assertEqual(validate_mapped_repositories(snapshot, records).outcome, "accept")
        earlier = copy.deepcopy(snapshot)
        earlier["captured_at"] = "2026-01-31T00:00:00Z"
        earlier["projects"].pop()
        # The same seven mappings were observed at T0 in the positive input.
        # Moving that observation after T0 leaves the addition time unknown.
        observed = {**copy.deepcopy(snapshot), "previous": earlier}
        self.assertEqual(validate_mapped_repositories(observed, records[:-1]).outcome, "reject")
        unobserved = {**observed, "captured_at": "2026-02-02T00:00:00Z"}
        result = validate_mapped_repositories(unobserved, records[:-1])
        self.assertNotEqual(result.outcome, "accept", result.observations)

    def _later_repository(self):
        from api42_oracle.operational_pair import _self_repositories

        snapshot, records = _self_repositories()
        # These are structural records, not completed real service proofs.
        later = copy.deepcopy(records[-1])
        name, identity = "example-org/repo-8", "8"
        later["demand"]["repository"] = {"name": name, "default_branch": "main"}
        later["population"]["repository_id"] = identity
        later["budget_owner_id"] = identity
        for item in later["demand"]["items"]:
            if "inventory" in item:
                item["inventory"]["repository_id"] = identity
            branch = item.get("inventory", item.get("control"))
            reference = branch["population_ref"]
            reference["files"][0]["digest"] = self._digest(later["population"])
            reference["digest"] = self._digest(reference["files"])
        after = {**copy.deepcopy(snapshot), "captured_at": "2026-02-02T00:00:00Z",
                 "previous": copy.deepcopy(snapshot)}
        after["projects"].append({"default_repo": name, "repository_id": identity, "default_branch": "main"})
        return snapshot, records, after, later

    def test_missing_later_repository_is_reported_without_erasing_required_results(self):
        from api42_oracle.operational_pair import validate_mapped_repositories

        snapshot, records, after, later = self._later_repository()
        expected_required = sorted(row["default_repo"] for row in snapshot["projects"])
        self.assertEqual(validate_mapped_repositories(after, records + [later]).outcome, "accept")
        result = validate_mapped_repositories(after, records)
        self.assertEqual(result.observations.get("required_repositories"), expected_required)
        # Do not prescribe a new result schema. The failed addition must be
        # named somewhere in the public result rather than silently omitted.
        self.assertIn(later["demand"]["repository"]["name"],
                      json.dumps({"outcome": result.outcome, "reasons": result.reasons,
                                  "observations": result.observations}, sort_keys=True))

    def test_malformed_later_repository_preserves_required_repository_results(self):
        from api42_oracle.operational_pair import validate_mapped_repositories

        snapshot, records, after, later = self._later_repository()
        expected_required = sorted(row["default_repo"] for row in snapshot["projects"])
        expected_service = {name: False for name in expected_required}
        self.assertEqual(validate_mapped_repositories(after, records + [later]).outcome, "accept")
        later["budget_owner_id"] = "999"
        result = validate_mapped_repositories(after, records + [later])
        self.assertEqual(result.observations.get("required_repositories"), expected_required, result.observations)
        self.assertEqual({name: result.observations.get("proven_service", {}).get(name)
                          for name in expected_required}, expected_service)
        self.assertIn(later["demand"]["repository"]["name"],
                      json.dumps({"outcome": result.outcome, "reasons": result.reasons,
                                  "observations": result.observations}, sort_keys=True))

    def test_synthetic_measurement_binding_is_not_proven_service(self):
        from api42_oracle.operational_pair import _self_repositories, _self_service, validate_mapped_repositories

        snapshot, records = _self_repositories()
        baseline = validate_mapped_repositories(snapshot, records)
        self.assertEqual(baseline.outcome, "accept")
        self.assertFalse(any(baseline.observations["proven_service"].values()))
        # This helper explicitly supplies derived synthetic data. Matching its
        # hashes proves no actual source, own-token authority or backlog.
        _self_service(records[1])
        result = validate_mapped_repositories(snapshot, records)
        self.assertFalse(result.observations.get("proven_service", {}).get("example-org/repo-2", False),
                         result.observations)

    def test_repository_names_cannot_duplicate_an_immutable_repository_id(self):
        from api42_oracle.operational_pair import _self_repositories, validate_mapped_repositories

        snapshot, records = _self_repositories()
        self.assertEqual(validate_mapped_repositories(snapshot, records).outcome, "accept")
        identity = snapshot["projects"][0]["repository_id"]
        snapshot["projects"][1]["repository_id"] = identity
        record = records[1]
        record["population"]["repository_id"] = record["budget_owner_id"] = identity
        for item in record["demand"]["items"]:
            branch = item.get("inventory", item.get("control"))
            if "inventory" in item:
                branch["repository_id"] = identity
            reference = branch["population_ref"]
            reference["files"][0]["digest"] = self._digest(record["population"])
            reference["digest"] = self._digest(reference["files"])
        result = validate_mapped_repositories(snapshot, records)
        self.assertEqual(result.outcome, "reject", result.observations)

    def test_capacity_role_cannot_move_to_another_repository(self):
        # K03 and contract v42 "Capacity-replay scope": cybermonklabs/legion,
        # with its pinned ID and default branch, is the sole capacity-replay
        # stream and the only holder of legacy windows. Each refused class
        # below is internally consistent, so only that fixed role decides it.
        from api42_oracle.operational_pair import _self_repositories, validate_mapped_repositories

        snapshot, records = _self_repositories()
        accepted = validate_mapped_repositories(snapshot, records)
        self.assertEqual(accepted.outcome, "accept", accepted.observations)
        self.assertEqual(accepted.observations["capacity_repository"], "cybermonklabs/legion")
        names = [record["demand"]["repository"]["name"] for record in records]
        legion, recipient = names.index("cybermonklabs/legion"), names.index("example-org/repo-2")
        for scenario in ("transfer", "no-legion", "unpinned-legion-id"):
            with self.subTest(scenario=scenario):
                changed, frozen = copy.deepcopy(records), copy.deepcopy(snapshot)
                if scenario in ("transfer", "no-legion"):
                    # Move the unique flag and every legacy window together.
                    source, target = changed[legion], changed[recipient]
                    legacy = [item for item in source["demand"]["items"]
                              if "inventory" not in item and "control" not in item]
                    self.assertTrue(legacy)
                    source["demand"]["items"] = [item for item in source["demand"]["items"] if item not in legacy]
                    target["demand"]["items"].extend(legacy)
                    source["capacity_replay"], target["capacity_replay"] = False, True
                if scenario == "no-legion":
                    frozen["projects"] = [row for row in frozen["projects"] if row["default_repo"] != names[legion]]
                    del changed[legion]
                if scenario == "unpinned-legion-id":
                    # Another immutable repository under Legion's name is not Legion.
                    identity = "8"
                    next(row for row in frozen["projects"]
                         if row["default_repo"] == names[legion])["repository_id"] = identity
                    record = changed[legion]
                    record["population"]["repository_id"] = record["budget_owner_id"] = identity
                    for item in record["demand"]["items"]:
                        branch = item.get("inventory", item.get("control"))
                        if branch is None:
                            continue
                        if "inventory" in item:
                            branch["repository_id"] = identity
                        reference = branch["population_ref"]
                        reference["files"][0]["digest"] = self._digest(record["population"])
                        reference["digest"] = self._digest(reference["files"])
                result = validate_mapped_repositories(frozen, changed)
                self.assertEqual(result.outcome, "reject", result.observations)
                self.assertNotEqual(result.observations.get("capacity_repository"), names[recipient],
                                    result.observations)


# Public unittest owner: import these classes before unittest.main discovers them.
from test_api42_oracle_core import CoreOracleTests  # noqa: E402,F401
from test_api42_oracle_opening import OpeningOracleTests  # noqa: E402,F401
from test_api42_oracle_invocation import InvocationOracleTests  # noqa: E402,F401
from test_api42_oracle_operational import OperationalOracleTests  # noqa: E402,F401
from test_api42_oracle_index import IndexOracleTests  # noqa: E402,F401
from test_api42_oracle_journal import JournalOracleTests  # noqa: E402,F401
from test_api42_oracle_health import HealthOracleTests  # noqa: E402,F401
from test_api42_oracle_check import CheckOracleTests  # noqa: E402,F401
from test_api42_oracle_legacy_v5 import LegacyV5OracleTests  # noqa: E402,F401


if __name__ == "__main__":
    unittest.main()
