"""Offline neutralizer controls and checks of the selected complete neutral tree.

The CLI fixture mapping is an explicit allowlist, not search-and-replace:
  {schema_version: 1, revision: str, input_root: str, outside_members: [...],
   transforms: [...]}, a closed envelope of five required keys.
input_root is relative to the catalogue's directory; member paths are relative
POSIX paths within that root. The output mirrors that root: every file under
the catalogue directory, plus each outside_members file, which must lie outside
the catalogue directory. No other sibling of the catalogue directory is copied.
Mapping and ledger paths are private, outside the output tree.

A pointer entry is {kind: "pointer", member, pointer, type, old, value, reason}.
A raw entry is {kind: "raw", member, start, end, old_hex, value_hex, type, reason};
its half-open offsets refer to ORIGINAL bytes, even after length-changing edits.
In a valid JSON member a raw span lies inside one string value, and the edit
keeps every key, array length, value kind and unedited value.
Types used here are string and decimal_id (canonical positive int64 string).
Reasons are private_authority, private_document, private_repository,
private_actor, private_deployment, private_machine and private_source_path.

A digest entry is {kind: "digest", member, pointer, old, reason: "bound_digest",
recipe}. A file_sha256 recipe names its source member. A jcs_sha256 recipe
names a source member, pointer and omit list of object keys. Digest recipes
must reproduce old on ORIGINAL input, then hash the transformed SOURCE, never
an answer from the program under test. Dependency order is not mapping order.
A deliberately mismatched digest may refer to the wrong source, but must not
be repaired to refer to the intended source. An undeclared bad digest stays bad.

The private ledger has mapping_revision, mapping_sha256, inputs, outputs,
transforms and manifest_digest. File rows are {path, sha256}, with bare hex.
Each ledger transform retains its mapping entry and records value for a digest.
The public manifest is a sorted array of {path, sha256}, with bare hex hashes.
The digest file is sha256:<hash of RFC8785 manifest bytes> followed by newline.
The manifest and digest are excluded when placed inside the output tree.
Publication claims each destination with an exclusive create, so one that
another writer creates after the checks is refused and left as it is.

The tiny CLI fixtures are authored here from invented example values. They do
not stand in for the G35/G36/G37 methods: those require all three selected real
neutral inputs, never fall back to fixtures, and never skip missing inputs.
"""

import contextlib
import copy
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
from urllib.parse import urlsplit


HERE = Path(__file__).resolve().parent
NEUTRALIZER = HERE / "api42-neutralize.py"


class StrictJSONError(ValueError):
    def __init__(self, defect, detail):
        super().__init__(f"{defect}: {detail}")
        self.defect = defect
        self.detail = detail


def _pairs(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise StrictJSONError("duplicate_key", key)
        result[key] = value
    return result


def _constant(token):
    raise StrictJSONError("non_finite_number", token)


def strict_json(data):
    try:
        text = data.decode("utf-8", errors="strict")
    except UnicodeDecodeError as exc:
        raise StrictJSONError("invalid_utf8", exc.reason) from exc
    try:
        return json.loads(text, object_pairs_hook=_pairs, parse_constant=_constant)
    except json.JSONDecodeError as exc:
        raise StrictJSONError("syntax", exc.msg) from exc


def _canonical(value):
    """RFC8785 for this corpus's string/bool/null/safe-integer JSON domain.

    Do not silently use Python float formatting as an ECMAScript serializer.
    This independent checker refuses floats and unsafe JSON integers instead.
    Decimal-string IDs above 2**53 remain strings and are never coerced.
    """
    if value is None:
        return b"null"
    if value is True:
        return b"true"
    if value is False:
        return b"false"
    if isinstance(value, int):
        if abs(value) > 2**53 - 1:
            raise ValueError("unsafe JSON integer in canonical digest source")
        return str(value).encode("ascii")
    if isinstance(value, str):
        return json.dumps(value, ensure_ascii=False).encode("utf-8")
    if isinstance(value, list):
        return b"[" + b",".join(_canonical(item) for item in value) + b"]"
    if isinstance(value, dict):
        keys = sorted(value, key=lambda key: key.encode("utf-16-be"))
        return b"{" + b",".join(
            _canonical(key) + b":" + _canonical(value[key]) for key in keys
        ) + b"}"
    raise ValueError(f"unsupported canonical digest value: {type(value).__name__}")


def _sha(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def _json_bytes(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8") + b"\n"


def _at(value, pointer):
    if pointer == "":
        return value
    if not pointer.startswith("/"):
        raise ValueError("not a JSON pointer")
    for token in pointer[1:].split("/"):
        token = token.replace("~1", "/").replace("~0", "~")
        value = value[int(token)] if isinstance(value, list) else value[token]
    return value


def _walk(value, pointer=""):
    yield pointer, value
    if isinstance(value, dict):
        for key, child in value.items():
            escaped = key.replace("~", "~0").replace("/", "~1")
            yield from _walk(child, pointer + "/" + escaped)
    elif isinstance(value, list):
        for index, child in enumerate(value):
            yield from _walk(child, pointer + "/" + str(index))


def _tree(root):
    return {
        path.relative_to(root).as_posix(): path.read_bytes()
        for path in root.rglob("*") if path.is_file()
    }


def _rows(files):
    return [
        {"path": name, "sha256": hashlib.sha256(files[name]).hexdigest()}
        for name in sorted(files, key=lambda name: name.encode("utf-8"))
    ]


def _neutralizer_module():
    """The neutralizer as a module, for the publication controls that run it in this process."""
    spec = importlib.util.spec_from_file_location("api42_neutralize", NEUTRALIZER)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


OLD = {
    "authority": "dispatch://PRIVATE-7/artifact/authority",
    "artifact": "dispatch://PRIVATE-7/artifact/source",
    "repo": "private.example/secret-repository",
    "actor": "private-actor-long-name",
    "machine": "runner.private.example",
    "deployment": "private-deployment-east",
    "path": "/private-checkout/source-long-path",
    "repository_id": "9007199254741011",
    "run_id": "9007199254741013",
    "attempt_id": "177",
}
NEW = {
    "authority": "dispatch://ACME-7/artifact/authority",
    "artifact": "dispatch://ACME-7/artifact/source",
    "repo": "example/neutral-repository",
    "actor": "actor-1",
    "machine": "machine-1.example.invalid",
    "deployment": "deployment-1",
    "path": "/example/source",
    "repository_id": "9007199254742011",
    "run_id": "9007199254742013",
    "attempt_id": "61",
}
REASONS = {
    "authority": "private_authority", "artifact": "private_document",
    "repo": "private_repository", "actor": "private_actor",
    "machine": "private_machine", "deployment": "private_deployment",
    "path": "private_source_path", "repository_id": "private_repository",
    "run_id": "private_source_path", "attempt_id": "private_source_path",
}
BUNDLE = "bundle/"
INPUT = BUNDLE + "cases/input.json"
EVIDENCE = BUNDLE + "cases/evidence.json"
ALPHA = BUNDLE + "cases/alpha.case.json"
BETA = BUNDLE + "cases/beta.case.json"
CATALOGUE = BUNDLE + "catalogue.json"
BROKEN = [BUNDLE + "cases/" + name for name in (
    "duplicate.json", "nonfinite.json", "utf8.json", "truncated.json", "trailing.json"
)]
# A sibling of the catalogue directory that outside_members does not name.
UNBOUND = "definitions/unbound-review.md"
UNBOUND_BYTES = b"Review notes outside the bound tree, in neutral words only.\n"


def _fixture_files(values):
    """Author original/neutral fixtures independently, with explicit raw spans."""
    files, spans = {}, []

    def raw(member, pieces):
        data = bytearray()
        for piece in pieces:
            if isinstance(piece, tuple):
                key, = piece
                token = values[key].encode("utf-8")
                spans.append((member, len(data), len(data) + len(token), key))
                data.extend(token)
            else:
                data.extend(piece)
        files[member] = bytes(data)

    # Keep whitespace, escaped key spelling, escaped slash, numeric spelling,
    # null/absent and array/reason order. Pointer rewriting cannot reserialize it.
    files[INPUT] = (
        '{\n  "repo": "%s", "repository_id": "%s",\n'
        ' "runs": ["%s", "%s"], "attempt_id": "%s",\n'
        ' "actor": "%s", "a/b": {"~key":"%s"},\n'
        ' "count": 11, "spelled_number": 1e2, "nullable": null,\n'
        ' "ordered": [3,1,2], "escaped": "\\u00e9\\/",\n'
        ' "unmapped_large_id":"9007199254743999"\n}\n'
        % (values["repo"], values["repository_id"], values["repository_id"],
           values["run_id"], values["attempt_id"], values["actor"], values["path"])
    ).encode("utf-8")
    # The float-looking token above is never a canonical-digest source.
    evidence_files = [{"artifact": values["artifact"], "version": "1", "digest": _sha(files[INPUT])}]
    plan = {"repository": values["repo"], "connections": [], "count": 11}
    plan["revision"] = _sha(_canonical(plan))
    files[EVIDENCE] = _json_bytes({
        "reference": {"files": evidence_files, "digest": _sha(_canonical(evidence_files))},
        "plan": plan,
    })
    raw(BROKEN[0], [b'{ "machine":"', ("machine",), b'", "same":1, "same":2, "again":"',
                    ("machine",), b'", "number":1e+02 }\n'])
    raw(BROKEN[1], [b'{"deployment":"', ("deployment",), b'","amount":NaN}\n'])
    raw(BROKEN[2], [b'{"actor":"', ("actor",), b'","note":"\xff\xfe"}\r\n'])
    raw(BROKEN[3], [b'{"path":"', ("path",), b'","run":"', ("run_id",), b'","tail":['])
    raw(BROKEN[4], [b'{"machine":"', ("machine",), b'"} trailing\x00\n'])
    raw(BUNDLE + "README.md", [b"Derived authority: ", ("authority",), b"\n"])
    raw("definitions/spec.md", [b"Deployment label: ", ("deployment",), b"\n"])
    files[BUNDLE + "governing-sources.json"] = _json_bytes({"documents": [{
        "artifact": values["authority"], "retained_archive_member": "definitions/spec.md",
        "retained_byte_digest": _sha(files["definitions/spec.md"]),
    }]})
    expected = {
        "outcome": "reject", "reasons": [
            {"code": "demand_invalid", "item_id": None},
            {"code": "source_coverage", "item_id": values["run_id"]},
        ], "item_states": [], "observations": [],
    }
    files[ALPHA] = _json_bytes({
        "case_id": "tiny-alpha", "components": ["producer", "replay"],
        "operation": "demand_shape", "documents": [
            {"document_id": "input", "member": "cases/input.json", "digest": _sha(files[INPUT])},
            {"document_id": "evidence", "member": "cases/evidence.json", "digest": _sha(files[EVIDENCE])},
        ], "expected": expected,
    })
    docs = [{"document_id": str(i), "member": path[len(BUNDLE):], "digest": _sha(files[path])}
            for i, path in enumerate(BROKEN)]
    # These two negative relationships must stay WRONG, not be repaired.
    docs.append({"document_id": "wrong-source", "member": "cases/nonfinite.json", "digest": _sha(files[BROKEN[0]])})
    docs.append({"document_id": "corrupt", "member": "cases/duplicate.json", "digest": "sha256:" + "0" * 64})
    files[BETA] = _json_bytes({
        "case_id": "tiny-beta", "components": ["pod"], "operation": "field_schema",
        "documents": docs, "expected": {"outcome": "reject", "reasons": [], "item_states": [], "observations": []},
    })
    for name in ("Zeta.txt", "alpha.txt", "x-y.txt", "x/child.txt", "é.txt", "😀.txt", "Ｚ.txt"):
        files[BUNDLE + "notes/" + name] = b"unchanged neutral bytes\n"
    source_names = sorted(name for name in files if name.startswith(BUNDLE))
    files[CATALOGUE] = _json_bytes({
        "schema_revision": 1, "contract": {"artifact": values["authority"], "version": "42"},
        "cases": [
            {"case_id": "tiny-alpha", "components": ["producer", "replay"], "operation": "demand_shape",
             "member": "cases/alpha.case.json", "digest": _sha(files[ALPHA]), "expected": expected},
            {"case_id": "tiny-beta", "components": ["pod"], "operation": "field_schema",
             "member": "cases/beta.case.json", "digest": _sha(files[BETA]),
             "expected": {"outcome": "reject", "reasons": [], "item_states": [], "observations": []}},
        ],
        "source_files": [{"member": name[len(BUNDLE):], "digest": _sha(files[name])} for name in source_names],
        "schemas": [],
    })
    return files, spans


def _mapping(original, neutral, spans):
    transforms = []

    def digest(member, pointer, recipe):
        transforms.append({"kind": "digest", "member": member, "pointer": pointer,
                           "old": _at(strict_json(original[member]), pointer),
                           "reason": "bound_digest", "recipe": recipe})

    def file_digest(member, pointer, source):
        digest(member, pointer, {"kind": "file_sha256", "member": source})

    # Deliberately reverse dependency order: catalogue -> wrapper -> evidence -> input.
    catalogue = strict_json(original[CATALOGUE])
    for i, row in enumerate(catalogue["cases"]):
        file_digest(CATALOGUE, f"/cases/{i}/digest", BUNDLE + row["member"])
    for i, row in enumerate(catalogue["source_files"]):
        source = BUNDLE + row["member"]
        if original[source] != neutral[source]:
            file_digest(CATALOGUE, f"/source_files/{i}/digest", source)
    for i, source in enumerate((INPUT, EVIDENCE)):
        file_digest(ALPHA, f"/documents/{i}/digest", source)
    for i, source in enumerate(BROKEN):
        file_digest(BETA, f"/documents/{i}/digest", source)
    file_digest(BETA, "/documents/5/digest", BROKEN[0])
    file_digest(EVIDENCE, "/reference/files/0/digest", INPUT)
    digest(EVIDENCE, "/reference/digest", {
        "kind": "jcs_sha256", "member": EVIDENCE, "pointer": "/reference/files", "omit": [],
    })
    digest(EVIDENCE, "/plan/revision", {
        "kind": "jcs_sha256", "member": EVIDENCE, "pointer": "/plan", "omit": ["revision"],
    })
    file_digest(BUNDLE + "governing-sources.json", "/documents/0/retained_byte_digest", "definitions/spec.md")
    pointers = [
        (CATALOGUE, "/contract/artifact", "authority"),
        (CATALOGUE, "/cases/0/expected/reasons/1/item_id", "run_id"),
        (ALPHA, "/expected/reasons/1/item_id", "run_id"),
        (BUNDLE + "governing-sources.json", "/documents/0/artifact", "authority"),
        (INPUT, "/repo", "repo"), (INPUT, "/repository_id", "repository_id"),
        (INPUT, "/runs/0", "repository_id"), (INPUT, "/runs/1", "run_id"),
        (INPUT, "/attempt_id", "attempt_id"), (INPUT, "/actor", "actor"),
        (INPUT, "/a~1b/~0key", "path"),
        (EVIDENCE, "/reference/files/0/artifact", "artifact"),
        (EVIDENCE, "/plan/repository", "repo"),
    ]
    for member, pointer, key in pointers:
        transforms.append({
            "kind": "pointer", "member": member, "pointer": pointer,
            "type": "decimal_id" if key.endswith("_id") else "string",
            "old": OLD[key], "value": NEW[key], "reason": REASONS[key],
        })
    for member, start, end, key in spans:
        transforms.append({
            "kind": "raw", "member": member, "start": start, "end": end,
            "old_hex": original[member][start:end].hex(), "value_hex": NEW[key].encode().hex(),
            "type": "decimal_id" if key.endswith("_id") else "string", "reason": REASONS[key],
        })
    return {"schema_version": 1, "revision": "derived-fixture-1", "input_root": "..",
            "outside_members": ["definitions/spec.md"],
            "transforms": transforms}


class NeutralizerCLITests(unittest.TestCase):
    def setUp(self):
        # tempfile honours TMPDIR, which the issue pod sets to its scratch volume; a CI runner
        # and a Bazel test give their own temporary directory.
        directory = tempfile.TemporaryDirectory(prefix="neutralizer-test-")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.source = self.root / "source"
        self.original, self.spans = _fixture_files(OLD)
        self.neutral, _ = _fixture_files(NEW)
        for name, data in {**self.original, UNBOUND: UNBOUND_BYTES}.items():
            path = self.source / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
        self.mapping = _mapping(self.original, self.neutral, self.spans)
        self.mapping_path = self.root / "mapping.json"

    def output_paths(self, tag, outputs=None):
        paths = {
            "out": self.root / (tag + "-tree"), "ledger-out": self.root / (tag + "-ledger.json"),
            "manifest-out": self.root / (tag + "-manifest.json"), "digest-out": self.root / (tag + "-digest.txt"),
        }
        paths.update(outputs or {})
        return paths

    def cli_args(self, paths):
        args = ["--catalogue", str(self.source / CATALOGUE), "--mapping", str(self.mapping_path)]
        for flag, path in paths.items():
            args.extend(("--" + flag, str(path)))
        return args

    def run_neutralizer(self, mapping=None, tag="run", outputs=None):
        self.assertTrue(NEUTRALIZER.is_file(), "missing neutralizer implementation: api42-neutralize.py")
        self.mapping_path.write_bytes(_json_bytes(self.mapping if mapping is None else mapping))
        paths = self.output_paths(tag, outputs)
        argv = [sys.executable, str(NEUTRALIZER)] + self.cli_args(paths)
        result = subprocess.run(argv, cwd=self.root, env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"},
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60, check=False)
        self.assertEqual(_tree(self.source), {**self.original, UNBOUND: UNBOUND_BYTES},
                         "neutralizer changed its immutable inputs")
        self.assertEqual(self.mapping_path.read_bytes(), _json_bytes(self.mapping if mapping is None else mapping))
        return result, paths

    def success(self, **kwargs):
        result, paths = self.run_neutralizer(**kwargs)
        self.assertEqual(result.returncode, 0, result.stderr.decode(errors="replace"))
        return paths

    def refusal(self, mapping, tag, outputs=None):
        result, paths = self.run_neutralizer(mapping=mapping, tag=tag, outputs=outputs)
        self.assertNotEqual(result.returncode, 0, "invalid transform was accepted")
        self.assertTrue(result.stderr.strip(), "refusal must explain the failed constraint")
        self.assertNotIn(b"Traceback (most recent call last)", result.stderr)
        for path in paths.values():
            if not (outputs and path in outputs.values()):
                self.assertFalse(path.exists(), f"refusal published partial output: {path.name}")
        return result

    def raw_entry(self, member, start, end, value, reason="private_source_path"):
        return {"kind": "raw", "member": member, "start": start, "end": end,
                "old_hex": self.original[member][start:end].hex(), "value_hex": value.hex(),
                "type": "string", "reason": reason}

    def without_input_pointers(self, *pointers):
        mapping = copy.deepcopy(self.mapping)
        mapping["transforms"] = [entry for entry in mapping["transforms"] if not (
            entry["kind"] == "pointer" and entry["member"] == INPUT and entry["pointer"] in pointers)]
        return mapping

    def test_typed_pointer_replacements_preserve_every_other_value(self):
        paths = self.success()
        actual = _tree(paths["out"])
        self.assertEqual(set(actual), set(self.neutral), "missing/extra member, including sibling source")
        for member, expected in self.neutral.items():
            with self.subTest(member=member):
                self.assertEqual(actual[member], expected)
        value = strict_json(actual[INPUT])
        self.assertEqual(value["repository_id"], value["runs"][0])
        self.assertGreater(int(value["repository_id"]), 2**53)
        self.assertLess(int(value["runs"][0]), int(value["runs"][1]))
        self.assertIsInstance(value["runs"][1], str)
        self.assertIsNone(value["nullable"])
        self.assertNotIn("absent", value)

    def test_raw_spans_preserve_all_unselected_bytes_and_defects(self):
        paths = self.success()
        by_member = {}
        for entry in self.mapping["transforms"]:
            if entry["kind"] == "raw":
                by_member.setdefault(entry["member"], []).append(entry)
        defects = set()
        for member, entries in by_member.items():
            before, after = self.original[member], (paths["out"] / member).read_bytes()
            chunks, cursor = [], 0
            for entry in sorted(entries, key=lambda entry: entry["start"]):
                chunks.extend((before[cursor:entry["start"]], bytes.fromhex(entry["value_hex"])))
                cursor = entry["end"]
            chunks.append(before[cursor:])
            with self.subTest(member=member):
                self.assertEqual(after, b"".join(chunks), "byte outside an approved span changed")
                if member in BROKEN:
                    with self.assertRaises(StrictJSONError) as original_error:
                        strict_json(before)
                    with self.assertRaises(StrictJSONError) as neutral_error:
                        strict_json(after)
                    left, right = original_error.exception, neutral_error.exception
                    self.assertEqual((right.defect, right.detail), (left.defect, left.detail))
                    defects.add(left.defect)
        self.assertEqual(defects, {"duplicate_key", "non_finite_number", "invalid_utf8", "syntax"})

    def test_raw_edit_inside_a_valid_json_string_value_keeps_every_other_value(self):
        data = self.original[INPUT]
        actor = data.index(b'"' + OLD["actor"].encode() + b'"') + 1
        neutral_actor = b'"actor": "' + NEW["actor"].encode() + b'"'
        for tag, end, value, spliced in (
            ("whole-content", actor + len(OLD["actor"]), NEW["actor"], NEW["actor"]),
            ("substring", actor + len("private-actor"), "actor-2", "actor-2-long-name"),
        ):
            with self.subTest(tag=tag):
                mapping = self.without_input_pointers("/actor")
                mapping["transforms"].append(self.raw_entry(INPUT, actor, end, value.encode(), REASONS["actor"]))
                result, paths = self.run_neutralizer(mapping=mapping, tag=tag)
                self.assertEqual(result.returncode, 0, result.stderr.decode(errors="replace"))
                actual = _tree(paths["out"])
                expected = self.neutral[INPUT].replace(neutral_actor, b'"actor": "' + spliced.encode() + b'"')
                self.assertEqual(actual[INPUT], expected, "a byte outside the raw span changed")
                self.assertEqual(strict_json(actual[INPUT]), {**strict_json(self.neutral[INPUT]), "actor": spliced})
                if spliced == NEW["actor"]:
                    self.assertEqual(actual, self.neutral)
                self.assertEqual(strict_json(actual[ALPHA])["documents"][0]["digest"], _sha(actual[INPUT]))
                self.assertEqual(strict_json(actual[EVIDENCE])["reference"]["files"][0]["digest"], _sha(actual[INPUT]))

    def test_refuses_raw_edits_that_change_valid_json_keys_or_structure(self):
        data = self.original[INPUT]
        key = data.index(b'"unmapped_large_id"') + 1
        value = data.index(b'"9007199254743999"') + 1
        runs = data.index(b'"runs": ["') + len(b'"runs": ["')
        second = runs + len(OLD["repository_id"]) + len(b'", "')
        cases = (
            # Renames a key; the key is no protected field, and the JSON stays valid.
            ("key-edit", (), (key, key + len("unmapped"), b"renamed"), "is not inside one JSON string value"),
            # Closes the string and adds a member and an array; numbers and validity are unchanged.
            ("member-injection", (), (value, value + len("9007199254743999"),
                                      b'neutral-id", "injected": "neutral", "list": ["x"], "tail": "neutral'),
             "change the keys of the object"),
            # Closes one array element and adds another.
            ("array-element-injection", ("/runs/1",),
             (second, second + len(OLD["run_id"]), NEW["run_id"].encode() + b'", "neutral-extra'),
             "change the length of the array"),
            # One span across two array elements puts them in the other order.
            ("array-reorder", ("/runs/0", "/runs/1"),
             (runs, second + len(OLD["run_id"]), NEW["run_id"].encode() + b'","' + NEW["repository_id"].encode()),
             "is not inside one JSON string value"),
        )
        for tag, pointers, (start, end, replacement), cause in cases:
            with self.subTest(tag=tag):
                mapping = self.without_input_pointers(*pointers)
                mapping["transforms"].append(self.raw_entry(INPUT, start, end, replacement))
                result = self.refusal(mapping, tag)
                self.assertIn(cause.encode(), result.stderr)

    def test_bound_digests_use_independent_sources_and_keep_wrong_relationships(self):
        paths = self.success()
        actual = _tree(paths["out"])
        for entry in self.mapping["transforms"]:
            if entry["kind"] != "digest":
                continue
            recipe = entry["recipe"]
            source = actual[recipe["member"]]
            if recipe["kind"] == "jcs_sha256":
                value = _at(strict_json(source), recipe["pointer"])
                if recipe["omit"]:
                    value = {key: child for key, child in value.items() if key not in recipe["omit"]}
                source = _canonical(value)
            with self.subTest(member=entry["member"], pointer=entry["pointer"]):
                self.assertEqual(_at(strict_json(actual[entry["member"]]), entry["pointer"]), _sha(source))
        docs = strict_json(actual[BETA])["documents"]
        self.assertEqual(docs[5]["digest"], _sha(actual[BROKEN[0]]))
        self.assertNotEqual(docs[5]["digest"], _sha(actual[BROKEN[1]]))
        self.assertEqual(docs[6]["digest"], "sha256:" + "0" * 64)
        self.assertNotEqual(docs[6]["digest"], _sha(actual[BROKEN[0]]))

    def test_complete_sorted_manifest_digest_and_deterministic_regeneration(self):
        first = self.success(tag="first")
        second = self.success(tag="second")
        for paths in (first, second):
            files = _tree(paths["out"])
            manifest = strict_json(paths["manifest-out"].read_bytes())
            self.assertEqual(manifest, _rows(files))
            self.assertEqual(paths["digest-out"].read_bytes(), (_sha(_canonical(manifest)) + "\n").encode())
        self.assertEqual(_tree(first["out"]), _tree(second["out"]))
        for key in ("manifest-out", "digest-out"):
            self.assertEqual(first[key].read_bytes(), second[key].read_bytes())
        out = self.root / "inside-tree"
        paths = self.success(tag="inside", outputs={"out": out, "manifest-out": out / "manifest.json",
                                                     "digest-out": out / "digest.txt"})
        self.assertEqual(strict_json(paths["manifest-out"].read_bytes()), _rows(self.neutral))

    def test_private_ledger_binds_originals_mapping_transforms_and_outputs(self):
        paths = self.success()
        ledger = strict_json(paths["ledger-out"].read_bytes())
        self.assertEqual(ledger["mapping_revision"], self.mapping["revision"])
        self.assertEqual(ledger["mapping_sha256"], hashlib.sha256(self.mapping_path.read_bytes()).hexdigest())
        self.assertEqual(ledger["inputs"], _rows(self.original))
        self.assertEqual(ledger["outputs"], _rows(self.neutral))
        self.assertEqual(ledger["manifest_digest"], paths["digest-out"].read_text().rstrip("\n"))
        self.assertEqual(len(ledger["transforms"]), len(self.mapping["transforms"]))
        for entry, recorded in zip(self.mapping["transforms"], ledger["transforms"]):
            for key, value in entry.items():
                self.assertEqual(recorded[key], value)
            if entry["kind"] == "digest":
                self.assertEqual(recorded["value"], _at(strict_json(self.neutral[entry["member"]]), entry["pointer"]))

    def test_refuses_existing_outputs_and_input_tree_destinations(self):
        for flag in ("out", "ledger-out", "manifest-out", "digest-out"):
            with self.subTest(flag=flag):
                occupied = self.root / (flag + "-occupied")
                if flag == "out":
                    occupied.mkdir()
                    (occupied / "sentinel").write_bytes(b"must stay")
                else:
                    occupied.write_bytes(b"must stay")
                before = _tree(occupied) if occupied.is_dir() else occupied.read_bytes()
                self.refusal(self.mapping, "occupied-" + flag, {flag: occupied})
                self.assertEqual(_tree(occupied) if occupied.is_dir() else occupied.read_bytes(), before)
        self.refusal(self.mapping, "in-source", {"out": self.source / "new-output"})
        self.refusal(self.mapping, "same-source", {"out": self.source})
        out = self.root / "private-leak-tree"
        self.refusal(self.mapping, "ledger-in-public", {"out": out, "ledger-out": out / "ledger.json"})

    def test_claim_refuses_every_occupied_path_and_leaves_it_intact(self):
        module = _neutralizer_module()
        empty, regular, dangling = self.root / "empty-directory", self.root / "regular-file", self.root / "dangling"
        empty.mkdir()
        regular.write_bytes(b"another writer's bytes\n")
        dangling.symlink_to(self.root / "nowhere")
        for path in (empty, regular, dangling):
            for directory in (True, False):
                with self.subTest(path=path.name, directory=directory):
                    with self.assertRaises(FileExistsError):
                        module.claim(path, directory)
        self.assertEqual(list(empty.iterdir()), [])
        self.assertEqual(regular.read_bytes(), b"another writer's bytes\n")
        self.assertEqual(os.readlink(dangling), str(self.root / "nowhere"))
        self.assertFalse(os.path.lexists(self.root / "nowhere"))
        module.claim(self.root / "new-directory", True)
        self.assertEqual(list((self.root / "new-directory").iterdir()), [])
        module.claim(self.root / "new-file", False)
        self.assertEqual((self.root / "new-file").read_bytes(), b"")

    def test_refuses_a_destination_that_appears_after_validation(self):
        module = _neutralizer_module()
        self.mapping_path.write_bytes(_json_bytes(self.mapping))
        for flag in ("out", "ledger-out", "manifest-out", "digest-out"):
            with self.subTest(flag=flag):
                paths = self.output_paths("race-" + flag)
                competitor = paths[flag]
                target = competitor.resolve()

                # Another writer takes the destination after every check, just before this run claims it.
                def barrier(path, directory, claim=module.claim, competitor=competitor, target=target):
                    if Path(path) == target:
                        if directory:
                            competitor.mkdir()
                        else:
                            competitor.write_bytes(b"another writer's bytes\n")
                    return claim(path, directory)

                stderr = io.StringIO()
                with mock.patch.object(module, "claim", barrier), contextlib.redirect_stderr(stderr):
                    code = module.main(self.cli_args(paths))
                self.assertEqual(code, 1, "a destination that appeared before publication was replaced")
                self.assertIn(f"{target} appeared while the outputs were written", stderr.getvalue())
                if flag == "out":
                    self.assertEqual(list(competitor.iterdir()), [], "the other writer's directory changed")
                else:
                    self.assertEqual(competitor.read_bytes(), b"another writer's bytes\n")
                for other, path in paths.items():
                    if other != flag:
                        self.assertFalse(os.path.lexists(path), f"refusal left this run's {other}")
        self.assertEqual([path.name for path in self.root.iterdir() if path.name.endswith(".partial")], [],
                         "refusal left a staged output")
        self.assertEqual(_tree(self.source), {**self.original, UNBOUND: UNBOUND_BYTES})

    def test_refuses_wrong_old_values_types_and_raw_bytes(self):
        for kind in ("pointer", "raw", "digest"):
            mapping = copy.deepcopy(self.mapping)
            entry = next(entry for entry in mapping["transforms"] if entry["kind"] == kind)
            if kind == "raw":
                entry["old_hex"] = (b"x" * (entry["end"] - entry["start"])).hex()
            else:
                entry["old"] += "wrong"
            with self.subTest(kind=kind):
                self.refusal(mapping, "wrong-old-" + kind)
        mapping = copy.deepcopy(self.mapping)
        entry = next(entry for entry in mapping["transforms"] if entry["kind"] == "pointer" and entry["pointer"] == "/attempt_id")
        entry["old"] = int(entry["old"])
        self.refusal(mapping, "wrong-type")

    def test_refuses_missing_overlapping_and_out_of_range_locations(self):
        mutations = {
            "missing-member": {"member": "bundle/missing.json"},
            "traversal": {"member": "../outside.json"},
            "missing-pointer": {"pointer": "/missing"},
        }
        for tag, change in mutations.items():
            mapping = copy.deepcopy(self.mapping)
            entry = next(entry for entry in mapping["transforms"] if entry["kind"] == "pointer")
            entry.update(change)
            with self.subTest(tag=tag):
                self.refusal(mapping, tag)
        for tag, change in (("negative", {"start": -1}), ("past-eof", {"end": 10**6}), ("empty", {"end": 0})):
            mapping = copy.deepcopy(self.mapping)
            entry = next(entry for entry in mapping["transforms"] if entry["kind"] == "raw")
            entry.update(change)
            with self.subTest(tag=tag):
                self.refusal(mapping, tag)
        mapping = copy.deepcopy(self.mapping)
        entry = copy.deepcopy(next(entry for entry in mapping["transforms"] if entry["kind"] == "raw"))
        mapping["transforms"].append(entry)
        self.refusal(mapping, "overlap")
        mapping = copy.deepcopy(self.mapping)
        entry = copy.deepcopy(next(entry for entry in mapping["transforms"] if entry["kind"] == "raw"))
        entry["start"] += 1
        entry["old_hex"] = self.original[entry["member"]][entry["start"]:entry["end"]].hex()
        entry["value_hex"] = b"overlapping-neutral-label".hex()
        mapping["transforms"].append(entry)
        self.refusal(mapping, "partial-overlap")
        mapping = copy.deepcopy(self.mapping)
        mapping["transforms"].append(copy.deepcopy(next(entry for entry in mapping["transforms"] if entry["kind"] == "pointer")))
        self.refusal(mapping, "duplicate-pointer")

    def test_refuses_collisions_inconsistent_pseudonyms_and_invalid_decimal_ids(self):
        for tag, old, new in (
            ("collision", OLD["actor"], NEW["repo"]),
            ("existing-identity", OLD["run_id"], "9007199254743999"),
            ("leading-zero", OLD["attempt_id"], "061"),
            ("int64-overflow", OLD["run_id"], "9223372036854775808"),
            ("wrong-json-type", OLD["run_id"], 9007199254742013),
        ):
            mapping = copy.deepcopy(self.mapping)
            for entry in mapping["transforms"]:
                if entry["kind"] == "pointer" and entry["old"] == old:
                    entry["value"] = new
                elif entry["kind"] == "raw" and bytes.fromhex(entry["old_hex"]) == old.encode() and isinstance(new, str):
                    entry["value_hex"] = new.encode().hex()
            with self.subTest(tag=tag):
                self.refusal(mapping, tag)
        mapping = copy.deepcopy(self.mapping)
        entry = next(entry for entry in mapping["transforms"] if entry["kind"] == "raw" and entry["old_hex"] == OLD["actor"].encode().hex())
        entry["value_hex"] = b"different-actor".hex()
        self.refusal(mapping, "inconsistent")

    def test_refuses_unknown_uncovered_and_protected_edits(self):
        for tag, change in (("unknown-kind", {"kind": "replace_all"}),
                            ("unknown-key", {"search_everywhere": True}),
                            ("wrong-reason", {"reason": "repair_fixture"})):
            mapping = copy.deepcopy(self.mapping)
            entry = next(entry for entry in mapping["transforms"] if entry["kind"] == "pointer")
            entry.update(change)
            with self.subTest(tag=tag):
                self.refusal(mapping, tag)
        mapping = copy.deepcopy(self.mapping)
        mapping["transforms"].append({"kind": "pointer", "member": CATALOGUE, "pointer": "/cases/0/case_id",
                                      "type": "string", "old": "tiny-alpha", "value": "tiny-other",
                                      "reason": "private_source_path"})
        self.refusal(mapping, "protected-case-id")
        mapping = copy.deepcopy(self.mapping)
        mapping["transforms"] = [entry for entry in mapping["transforms"]
                                 if not (entry["kind"] == "raw" and entry["member"] == BUNDLE + "README.md")]
        self.refusal(mapping, "uncovered-occurrence")

    def test_refuses_invalidity_repairs_and_unjustified_digest_updates(self):
        for tag, member, old, value in (
            ("repair-nonfinite", BROKEN[1], b"NaN", b'"neutral-finite-string"'),
            ("repair-utf8", BROKEN[2], b"\xff\xfe", b"fixed-neutral-text"),
        ):
            mapping = copy.deepcopy(self.mapping)
            start = self.original[member].index(old)
            mapping["transforms"].append({"kind": "raw", "member": member, "start": start, "end": start + len(old),
                                          "old_hex": old.hex(), "value_hex": value.hex(), "type": "string",
                                          "reason": "private_source_path"})
            with self.subTest(tag=tag):
                self.refusal(mapping, tag)
        mapping = copy.deepcopy(self.mapping)
        mapping["transforms"].append({"kind": "digest", "member": BETA, "pointer": "/documents/6/digest",
                                      "old": "sha256:" + "0" * 64, "reason": "bound_digest",
                                      "recipe": {"kind": "file_sha256", "member": BROKEN[0]}})
        self.refusal(mapping, "repair-wrong-digest")
        mapping = copy.deepcopy(self.mapping)
        entry = next(entry for entry in mapping["transforms"] if entry["kind"] == "digest" and entry["member"] == BETA and entry["pointer"] == "/documents/5/digest")
        entry["recipe"]["member"] = BROKEN[1]
        self.refusal(mapping, "retarget-wrong-digest")

    def test_copies_only_bound_siblings_of_the_catalogue_directory(self):
        paths = self.success()
        actual = _tree(paths["out"])
        self.assertIn("definitions/spec.md", actual)
        self.assertNotIn(UNBOUND, actual, "a sibling outside_members does not name was copied")
        ledger = strict_json(paths["ledger-out"].read_bytes())
        self.assertNotIn(UNBOUND, [row["path"] for row in ledger["inputs"]])

    def test_refuses_unbound_or_misplaced_outside_members_and_unknown_envelope_keys(self):
        for tag, members in (("outside-missing", ["definitions/spec.md", "definitions/missing.md"]),
                             ("outside-in-catalogue", ["definitions/spec.md", BUNDLE + "README.md"]),
                             ("outside-unbound-target", [])):
            mapping = copy.deepcopy(self.mapping)
            mapping["outside_members"] = members
            with self.subTest(tag=tag):
                self.refusal(mapping, tag)
        mapping = copy.deepcopy(self.mapping)
        mapping["search_everywhere"] = True
        result = self.refusal(mapping, "unknown-envelope-key")
        self.assertIn(b"unknown keys search_everywhere", result.stderr)
        # preserved_members is no key of the envelope, empty or not: no member is copied unscanned.
        readme = BUNDLE + "README.md"
        for tag, rows in (("preserved-empty", []), ("preserved-bypass", [
                {"member": readme, "sha256": hashlib.sha256(self.original[readme]).hexdigest()}])):
            mapping = copy.deepcopy(self.mapping)
            if rows:
                mapping["transforms"] = [entry for entry in mapping["transforms"] if readme not in (
                    entry["member"], entry.get("recipe", {}).get("member"))]
            mapping["preserved_members"] = rows
            with self.subTest(tag=tag):
                result = self.refusal(mapping, tag)
                self.assertIn(b"unknown keys preserved_members", result.stderr)
        mapping = copy.deepcopy(self.mapping)
        del mapping["outside_members"]
        self.refusal(mapping, "missing-envelope-key")


# Canonical defect inventory: only neutral member names and parser predicates.
# UTF-8/truncation/trailing-data controls above are derived adversarial cases,
# not claims about the original corpus, whose actual malformed shapes are these.
MALFORMED_MEMBERS = {
    "cases/c42-invalid-demand-duplicate-json-members/reading_demand.json": ("duplicate_key", "schema_version"),
    "cases/c42-invalid-demand-nonfinite-json-number/reading_demand.json": ("non_finite_number", "NaN"),
    "cases/c42-wire-duplicate-json-members/input.json": ("duplicate_key", "same"),
    "cases/c42-wire-nonfinite-json-number/input.json": ("non_finite_number", "NaN"),
    "cases/opening-format/03-duplicate-key/opening-proof.json": ("duplicate_key", "schema_revision"),
}


class NeutralCatalogueTests(unittest.TestCase):
    def selected_inputs(self):
        selected = {}
        for name in ("API42_NEUTRAL_CATALOGUE", "API42_NEUTRAL_MANIFEST", "API42_NEUTRAL_DIGEST_FILE"):
            value = os.environ.get(name)
            self.assertTrue(value, f"required neutral input is absent: {name}")
            path = Path(value).resolve()
            self.assertTrue(path.is_file(), f"required neutral input is not a file: {name}")
            selected[name] = path
        catalogue_path = selected["API42_NEUTRAL_CATALOGUE"]
        bundle = catalogue_path.parent
        # The complete archive includes the catalogue directory and bound siblings.
        root = bundle.parent
        manifest_path = selected["API42_NEUTRAL_MANIFEST"]
        digest_path = selected["API42_NEUTRAL_DIGEST_FILE"]
        manifest = strict_json(manifest_path.read_bytes())
        self.assertIsInstance(manifest, list)
        self.assertTrue(manifest, "empty neutral manifest")
        paths = []
        for row in manifest:
            self.assertEqual(set(row), {"path", "sha256"})
            name = row["path"]
            self.assertIsInstance(name, str)
            self.assertTrue(name)
            self.assertFalse(name.startswith("/"))
            self.assertNotIn("\\", name)
            self.assertNotIn("..", name.split("/"))
            self.assertEqual(PurePosixPath(name).as_posix(), name)
            self.assertRegex(row["sha256"], r"^[0-9a-f]{64}$")
            paths.append(name)
        self.assertEqual(paths, sorted(set(paths), key=lambda name: name.encode("utf-8")))
        self.assertEqual(digest_path.read_bytes(), (_sha(_canonical(manifest)) + "\n").encode())
        excluded = {manifest_path, digest_path}
        files = {}
        for path in root.rglob("*"):
            self.assertFalse(path.is_symlink(), "symlink in public input tree")
            if path.is_dir() or path.resolve() in excluded:
                continue
            self.assertTrue(path.is_file(), "non-regular public input")
            files[path.relative_to(root).as_posix()] = path.read_bytes()
        self.assertEqual(manifest, _rows(files), "manifest omits, adds, reorders or corrupts a public member")
        return bundle, root, files, strict_json(catalogue_path.read_bytes())

    def test_G35_invalid_bytes_preserve_rejections(self):
        bundle, root, files, catalogue = self.selected_inputs()
        prefix = bundle.relative_to(root).as_posix() + "/"
        actual = {}
        for name, data in files.items():
            if not name.endswith((".json", ".bin")):
                continue
            try:
                strict_json(data)
            except StrictJSONError as exc:
                self.assertTrue(name.startswith(prefix), "unexpected malformed JSON outside catalogue bundle")
                actual[name[len(prefix):]] = (exc.defect, exc.detail)
        self.assertEqual(actual, MALFORMED_MEMBERS, "malformed input was repaired, replaced, dropped or changed defect")
        referenced = set()
        for case in catalogue["cases"]:
            wrapper = strict_json(files[prefix + case["member"]])
            for document in wrapper["documents"]:
                if document["member"] in MALFORMED_MEMBERS:
                    referenced.add(document["member"])
                    self.assertEqual(document["digest"], _sha(files[prefix + document["member"]]))
        self.assertEqual(referenced, set(MALFORMED_MEMBERS))

    def test_G36_independent_neutral_expected_results(self):
        bundle, root, files, catalogue = self.selected_inputs()
        prefix = bundle.relative_to(root).as_posix() + "/"
        failures, bad_reference_recipes = [], []
        plan_count, descriptor_count, reference_count = 0, 0, 0
        for name, data in files.items():
            if not name.endswith((".json", ".bin")):
                continue
            try:
                document = strict_json(data)
            except StrictJSONError:
                continue
            for pointer, value in _walk(document):
                if not isinstance(value, dict):
                    continue
                if isinstance(value.get("member"), str) and isinstance(value.get("digest"), str):
                    descriptor_count += 1
                    target = prefix + value["member"]
                    if target not in files or value["digest"] != _sha(files[target]):
                        failures.append((name, pointer, "member binding"))
                if set(value) == {"digest", "files"} and isinstance(value["files"], list):
                    reference_count += 1
                    if value["digest"] != _sha(_canonical(value["files"])):
                        bad_reference_recipes.append((name.removeprefix(prefix), pointer))
                plan_keys = {"revision", "discovery", "frontier", "jobs", "supplemental", "recovery"}
                if set(value) == plan_keys and isinstance(value["revision"], str):
                    plan_count += 1
                    source = {key: child for key, child in value.items() if key != "revision"}
                    if value["revision"] != _sha(_canonical(source)):
                        failures.append((name, pointer, "query-plan revision"))
        # Deliberately invalid evidence-version input has one wrong relationship.
        # Computing every relationship, including this false one, prevents repair.
        self.assertEqual(bad_reference_recipes, [
            ("cases/check-format/inputs/evidence-version-number.json", "/catalogue_ref"),
        ])
        governing = strict_json(files[prefix + "governing-sources.json"])
        for row in governing["documents"]:
            self.assertEqual(row["retained_byte_digest"], _sha(files[row["retained_archive_member"]]))
        self.assertGreater(descriptor_count, 0)
        self.assertGreater(reference_count, 0)
        self.assertGreater(plan_count, 0)
        self.assertFalse(failures, failures[:30])
        # The legacy v5 examples are a neutral member like every other: the catalogue's
        # EvidenceRef binds the member's bytes, and its digest binds the files array.
        legacy_ref = catalogue["legacy_examples"]
        self.assertEqual(legacy_ref["files"][0]["digest"], _sha(files[prefix + "legacy-examples-v5.json"]))
        self.assertEqual(legacy_ref["digest"], _sha(_canonical(legacy_ref["files"])))

    def test_G37_public_tree_and_inputs_are_neutral(self):
        bundle, root, files, catalogue = self.selected_inputs()
        prefix = bundle.relative_to(root).as_posix() + "/"
        listed = {prefix + "catalogue.json"}
        for key in ("source_files", "schemas", "cases"):
            names = [row["member"] for row in catalogue[key]]
            self.assertEqual(len(names), len(set(names)), f"repeated {key} member")
            listed.update(prefix + name for name in names)
        self.assertEqual(listed, {name for name in files if name.startswith(prefix)})
        self.assertEqual(len(catalogue["schemas"]), 14)
        public_hosts = {"github.com", "api.github.com", "docs.github.com", "cli.github.com", "json-schema.org"}
        credential = re.compile(rb"(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[A-Z0-9]{16}|xox[baprs]-[A-Za-z0-9-]{12,}|-----BEGIN [A-Z ]*PRIVATE KEY-----)")
        failures = []
        for name, data in files.items():
            if credential.search(data):
                failures.append((name, "credential-shaped bytes"))
            for authority in re.findall(rb"dispatch://([A-Za-z0-9_-]+)", data):
                if not re.fullmatch(rb"ACME-[1-9][0-9]*", authority):
                    failures.append((name, "non-neutral document authority"))
            for url in re.findall(rb"https?://[^\s\"<>`)]+", data):
                try:
                    host = (urlsplit(url.decode("utf-8")).hostname or "").rstrip(".")
                except (UnicodeError, ValueError):
                    failures.append((name, "invalid URL"))
                    continue
                if host not in public_hosts and not host.endswith((".invalid", ".example", ".test")):
                    failures.append((name, "non-public URL host"))
            if name.endswith(".json"):
                try:
                    metadata = strict_json(data)
                except StrictJSONError:
                    continue
                if isinstance(metadata, dict) and (
                    "mapping_revision" in metadata or "mapping_sha256" in metadata
                    or {"input_root", "transforms", "revision"} <= set(metadata)
                ):
                    failures.append((name, "private transform metadata"))
        self.assertFalse(failures, failures[:30])


if __name__ == "__main__":
    unittest.main()
