"""Pin the ordered API42 case/component/operation inventory before integration.

The separate inventory contains ONLY case IDs, ordered component lists and
operations. It was extracted from the authoritative catalogue independently
of the neutralizer. It contains no member paths, source references, digests,
input bytes or expected outcomes. Neither side is sorted before comparison.

OracleKernelTests checks the offline oracle's shared kernel, and
FieldSchemaCases runs all 124 field_schema cases and the corpus negative
controls. API42_NEUTRAL_CATALOGUE must name the committed neutral catalogue.
Mutation controls copy its tree with cp -al under tempfile's directory and
replace each edited hard link with a new file, leaving the source unchanged.
"""

from collections import Counter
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

        @registry.register("demand_shape", "invalid-observation")
        def invalid_observation(inputs, component):
            return kernel.Result("accept", observations={"demand_core_requests": True})

        row = next(row for row in bundle.cases if row.operation == "demand_shape")
        run = kernel.run_case(bundle, row, registry)
        self.assertEqual(run.status, "FAIL")
        self.assertIn("demand_core_requests fails its registry value_schema", run.detail)
        self.assertIn("ill-typed", run.detail)

    def test_cli_self_test_executes_semantic_controls(self):
        run = _oracle("--self-test")
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        lines = run.stdout.splitlines()
        for name in ("kernel.rfc8785-utf16-key-order", "kernel.big-int-decimal-string-ids",
                     "kernel.rfc8785-number-vectors", "kernel.reason-order"):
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
        self.assertIn("digest", run.detail)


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
        self.assertIn("outcome: expected accept, computed reject", bad.detail)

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


if __name__ == "__main__":
    unittest.main()
