#!/usr/bin/env python3
"""Neutralize the private API42 conformance catalogue into a public tree.

    api42-neutralize.py --catalogue CATALOGUE --mapping MAPPING --out TREE
        --ledger-out LEDGER --manifest-out MANIFEST --digest-out DIGEST

The program reads the private canonical catalogue and an explicit mapping,
then writes a neutral derivative tree, its public manifest and digest, and a
private ledger. It never searches and replaces: it changes only the bytes the
mapping names and checks everything else. When a check fails it exits 1 with
one line on stderr and writes nothing. It runs offline on the Python standard
library alone.

Mapping (strict JSON; the envelope is closed: each key is required and no
other key is allowed):

    {"schema_version": 1,
     "revision": "<string>",
     "input_root": "<relative POSIX path>",
     "outside_members": ["<member>", ...],
     "transforms": [<transform>, ...]}

input_root names the catalogue's directory or one of its ancestors, relative
to the catalogue's directory. A member is a relative POSIX path under
input_root, with no empty, "." or ".." segment and no backslash. The output
tree mirrors input_root and holds exactly every file under the catalogue's
directory plus each outside_members file. An outside member must lie outside
the catalogue's directory; any other file outside it is neither read nor
copied. The input tree holds no symlink, and nothing changes it.

Each transform has a closed key set. reason is one of private_authority,
private_document, private_repository, private_actor, private_deployment,
private_machine and private_source_path. type is string, or decimal_id: a
canonical positive int64 decimal string, without a leading zero.

    {"kind": "pointer", "member", "pointer", "type", "old", "value", "reason"}
        Replaces the JSON string token at an RFC 6901 pointer of a strict JSON
        member. old and value are strings, and old equals the decoded token.
        value is spliced over the token's exact bytes, encoded as a JSON
        string; every other byte (whitespace, escapes, number spellings) stays.

    {"kind": "raw", "member", "start", "end", "old_hex", "value_hex", "type",
     "reason"}
        Splices value_hex over the half-open span [start, end) of the ORIGINAL
        bytes. The span is non-empty, and its bytes equal old_hex. Raw string
        values may contain arbitrary bytes, including invalid UTF-8.
        decimal_id values must still be canonical positive int64 strings.
        A raw edit must keep the member's strict-parse result: valid, or the
        same defect class and detail. In a valid JSON member the span lies
        inside one string value, between its quotes, and the edited member
        keeps every object's keys in order, every array's length, every
        value's kind and every value no transform edits. In a malformed JSON
        member no number value changes.

    {"kind": "digest", "member", "pointer", "old", "reason": "bound_digest",
     "recipe"}
        Replaces a "sha256:<hex>" string token with the recipe's value over the
        TRANSFORMED source. The recipe over the ORIGINAL input must give old,
        so a deliberately wrong digest is neither repaired nor retargeted.
        {"kind": "file_sha256", "member"} hashes that member's output bytes.
        {"kind": "jcs_sha256", "member", "pointer", "omit": [<key>, ...]}
        hashes the RFC 8785 form of the value at pointer without the omitted
        keys; a float or an integer beyond 2**53-1 is refused, not formatted.
        Digests run in dependency order, never mapping order; a cycle refuses.

Global checks, all before anything is written:
- Spans of transforms (raw spans and pointer or digest token spans) of one
  member never overlap.
- No pointer or digest crosses a protected field: case_id, components,
  operation, reasons, code, outcome, item_states or observations. The one
  exception is the string item_id of a reasons entry, under a private reason.
  A raw span inside a valid JSON member is checked at its string value's pointer.
- For each type, pointer and raw transforms form one injective function from
  old to value, comparing a pointer string's UTF-8 bytes with raw bytes.
- decimal_id values keep the order of their olds, keep whether each is above
  2**53-1, and equal no string or integer of any original JSON document.
- No output file holds the bytes of any declared old value. A digest old is
  refused in every output file but Markdown prose, which may quote an
  original digest without binding it.

Outputs are staged in temporary siblings only after every check passes. Each
destination is then claimed by an exclusive create (mkdir, or open with
O_CREAT|O_EXCL), which fails when anything exists there, and each staged
output is renamed over its own claim. A destination another writer creates
after the checks is refused and left as it is, and the refused run removes
its staged outputs, claims and published outputs. No output path may exist
beforehand; --out may not be the input root or inside it; --ledger-out,
--manifest-out and --digest-out may not be inside the input root; --ledger-out
and --mapping may not be inside --out. The manifest is the array of
{"path", "sha256"} rows (bare hex) of the tree's files, sorted by UTF-8 path
bytes, leaving out the manifest and digest when they sit inside --out. The
digest file is "sha256:" and the hash of the
manifest's RFC 8785 bytes, then a newline. The ledger, written mode 0600,
holds mapping_revision, mapping_sha256 (bare hex of the mapping's bytes),
inputs and outputs (rows like the manifest's; inputs are the files read),
transforms (each mapping entry, plus value for a digest) and manifest_digest.
"""

import argparse
import contextlib
from decimal import Decimal
import hashlib
import heapq
import json
import os
from pathlib import Path
import re
import shutil
import stat
import sys
import tempfile


PROG = "api42-neutralize"
ENVELOPE_KEYS = frozenset({"schema_version", "revision", "input_root", "outside_members", "transforms"})
TRANSFORM_KEYS = {
    "pointer": frozenset({"kind", "member", "pointer", "type", "old", "value", "reason"}),
    "raw": frozenset({"kind", "member", "start", "end", "old_hex", "value_hex", "type", "reason"}),
    "digest": frozenset({"kind", "member", "pointer", "old", "reason", "recipe"}),
}
RECIPE_KEYS = {
    "file_sha256": frozenset({"kind", "member"}),
    "jcs_sha256": frozenset({"kind", "member", "pointer", "omit"}),
}
TYPES = frozenset({"string", "decimal_id"})
PRIVATE_REASONS = frozenset({
    "private_authority", "private_document", "private_repository", "private_actor",
    "private_deployment", "private_machine", "private_source_path",
})
DIGEST_REASON = "bound_digest"
PROTECTED_KEYS = frozenset({
    "case_id", "components", "operation", "reasons", "code", "outcome", "item_states", "observations",
})
JSON_SUFFIXES = (".json", ".bin")
MAX_SAFE_INTEGER = 2**53 - 1
MAX_INT64 = 2**63 - 1
MAX_DEPTH = 200

HEX = re.compile(r"(?:[0-9a-fA-F]{2})*")
DIGEST_VALUE = re.compile(r"sha256:[0-9a-f]{64}")
DECIMAL_ID = re.compile(rb"[1-9][0-9]{0,18}")
ARRAY_INDEX = re.compile(r"0|[1-9][0-9]*")
POINTER_ESCAPE = re.compile(r"~(?![01])")

_WS = re.compile(rb"[ \t\n\r]*")
_STRING = re.compile(rb'"(?:[^"\\\x00-\x1f]|\\["\\/bfnrt]|\\u[0-9a-fA-F]{4})*"')
_NUMBER = re.compile(rb"-?(?:0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?")
_QUOTE_OR_BACKSLASH = re.compile(rb'["\\]')
_LEXEME = re.compile(rb'"|-?[0-9]')


class Refusal(Exception):
    """A constraint the inputs, the mapping or the destinations break."""


def refuse(message):
    raise Refusal(message)


# Strict JSON parse results: the same defect classes and details as the tests'
# checker, so a raw edit that changes a malformed member's defect is caught.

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
    except StrictJSONError:
        raise
    except json.JSONDecodeError as exc:
        raise StrictJSONError("syntax", exc.msg) from exc
    except (ValueError, RecursionError) as exc:
        raise StrictJSONError("syntax", str(exc)) from exc


def parse_result(data):
    """Return (value, None) for strict JSON, else (None, (defect, detail))."""
    try:
        return strict_json(data), None
    except StrictJSONError as exc:
        return None, (exc.defect, exc.detail)


# A strict tokenizer that keeps each value's byte span, so a pointer edit can
# splice one token without reserializing the document.

class Node:
    __slots__ = ("kind", "start", "end", "value", "items")

    def __init__(self, kind, start, end, value=None, items=None):
        self.kind = kind
        self.start = start
        self.end = end
        self.value = value
        self.items = items


class _SpanParser:
    def __init__(self, data):
        self.data = data

    def parse(self):
        node, pos = self.value(_WS.match(self.data, 0).end(), 0)
        pos = _WS.match(self.data, pos).end()
        if pos != len(self.data):
            raise ValueError(f"extra data at byte {pos}")
        return node

    def value(self, pos, depth):
        data = self.data
        if depth > MAX_DEPTH:
            raise ValueError(f"nesting deeper than {MAX_DEPTH}")
        lead = data[pos:pos + 1]
        if lead == b"{":
            return self.object(pos, depth)
        if lead == b"[":
            return self.array(pos, depth)
        if lead == b'"':
            return self.string(pos)
        for literal, value in ((b"true", True), (b"false", False), (b"null", None)):
            if data.startswith(literal, pos):
                end = pos + len(literal)
                return Node("literal", pos, end, value), end
        match = _NUMBER.match(data, pos)
        if match is None:
            raise ValueError(f"unexpected byte at {pos}")
        token = match.group()
        value = float(token) if match.group(1) or match.group(2) else int(token)
        return Node("number", pos, match.end(), value), match.end()

    def string(self, pos):
        match = _STRING.match(self.data, pos)
        if match is None:
            raise ValueError(f"invalid string at byte {pos}")
        token = match.group()
        text = json.loads(token.decode("utf-8")) if b"\\" in token else token[1:-1].decode("utf-8")
        return Node("string", pos, match.end(), text), match.end()

    def object(self, start, depth):
        data = self.data
        children, items = {}, []
        pos = _WS.match(data, start + 1).end()
        if data[pos:pos + 1] == b"}":
            return Node("object", start, pos + 1, children, items), pos + 1
        while True:
            if data[pos:pos + 1] != b'"':
                raise ValueError(f"expected a key at byte {pos}")
            key, pos = self.string(pos)
            pos = _WS.match(data, pos).end()
            if data[pos:pos + 1] != b":":
                raise ValueError(f"expected ':' at byte {pos}")
            child, pos = self.value(_WS.match(data, pos + 1).end(), depth + 1)
            if key.value in children:
                raise ValueError(f"duplicate key at byte {key.start}")
            children[key.value] = child
            items.append((key, child))
            pos = _WS.match(data, pos).end()
            separator = data[pos:pos + 1]
            if separator == b"}":
                return Node("object", start, pos + 1, children, items), pos + 1
            if separator != b",":
                raise ValueError(f"expected ',' or '}}' at byte {pos}")
            pos = _WS.match(data, pos + 1).end()

    def array(self, start, depth):
        data = self.data
        children = []
        pos = _WS.match(data, start + 1).end()
        if data[pos:pos + 1] == b"]":
            return Node("array", start, pos + 1, children), pos + 1
        while True:
            child, pos = self.value(pos, depth + 1)
            children.append(child)
            pos = _WS.match(data, pos).end()
            separator = data[pos:pos + 1]
            if separator == b"]":
                return Node("array", start, pos + 1, children), pos + 1
            if separator != b",":
                raise ValueError(f"expected ',' or ']' at byte {pos}")
            pos = _WS.match(data, pos + 1).end()


def pointer_tokens(label, pointer):
    if pointer == "":
        return []
    if not pointer.startswith("/") or POINTER_ESCAPE.search(pointer):
        refuse(f"{label}: {pointer!r} is not an RFC 6901 JSON pointer")
    return [token.replace("~1", "/").replace("~0", "~") for token in pointer[1:].split("/")]


def _child(container, token):
    if isinstance(container, dict):
        return container.get(token)
    if isinstance(container, list) and ARRAY_INDEX.fullmatch(token) and int(token) < len(container):
        return container[int(token)]
    return None


def resolve_node(label, node, tokens, pointer):
    for token in tokens:
        child = _child(node.value, token) if node.kind in ("object", "array") else None
        if child is None:
            refuse(f"{label}: pointer {pointer} does not exist in the member")
        node = child
    return node


_MISSING = object()


def resolve_value(label, value, tokens, pointer):
    for token in tokens:
        if isinstance(value, dict):
            value = value.get(token, _MISSING)
        elif isinstance(value, list) and ARRAY_INDEX.fullmatch(token) and int(token) < len(value):
            value = value[int(token)]
        else:
            value = _MISSING
        if value is _MISSING:
            refuse(f"{label}: pointer {pointer} does not exist in the recipe member")
    return value


def check_protected(label, tokens, reason):
    for position, token in enumerate(tokens):
        if token not in PROTECTED_KEYS:
            continue
        if (token == "reasons" and position == len(tokens) - 3
                and ARRAY_INDEX.fullmatch(tokens[position + 1]) and tokens[-1] == "item_id"
                and reason in PRIVATE_REASONS):
            continue
        refuse(f"{label}: edits protected field {token!r}")


# RFC 8785 for the string, boolean, null and safe-integer domain. Python's
# float formatting is not ECMAScript's, so a float is refused, not guessed.

def canonical(label, value):
    if value is None:
        return b"null"
    if value is True:
        return b"true"
    if value is False:
        return b"false"
    if type(value) is int:
        if abs(value) > MAX_SAFE_INTEGER:
            refuse(f"{label}: canonical JSON source holds an integer beyond 2**53-1")
        return str(value).encode("ascii")
    if type(value) is str:
        try:
            return json.dumps(value, ensure_ascii=False).encode("utf-8")
        except UnicodeEncodeError:
            refuse(f"{label}: canonical JSON source holds a lone surrogate")
    if type(value) is list:
        return b"[" + b",".join(canonical(label, item) for item in value) + b"]"
    if type(value) is dict:
        try:
            keys = sorted(value, key=lambda key: key.encode("utf-16-be"))
        except UnicodeEncodeError:
            refuse(f"{label}: canonical JSON source holds a lone surrogate")
        return b"{" + b",".join(
            canonical(label, key) + b":" + canonical(label, value[key]) for key in keys
        ) + b"}"
    refuse(f"{label}: canonical JSON source holds a non-integer number; "
           "ECMAScript number formatting is not implemented")


def sha256_hex(data):
    return hashlib.sha256(data).hexdigest()


def json_string(text):
    return json.dumps(text, ensure_ascii=False).encode("utf-8")


def rows(files):
    return [{"path": name, "sha256": sha256_hex(files[name])}
            for name in sorted(files, key=lambda name: name.encode("utf-8"))]


# The mapping.

def require_keys(value, keys, label):
    if not isinstance(value, dict):
        refuse(f"{label} is not a JSON object")
    missing, unknown = sorted(keys - value.keys()), sorted(value.keys() - keys)
    if missing:
        refuse(f"{label} lacks {', '.join(missing)}")
    if unknown:
        refuse(f"{label} has unknown keys {', '.join(unknown)}")


def check_member(name, label):
    if not isinstance(name, str) or not name:
        refuse(f"{label} is not a non-empty string")
    if name.startswith("/") or "\\" in name or "\x00" in name or any(
            part in ("", ".", "..") for part in name.split("/")):
        refuse(f"{label} {name!r} is not a relative POSIX path without '.', '..' or empty segments")


def check_typed(label, type_, text, what):
    if type_ == "decimal_id" and not (DECIMAL_ID.fullmatch(text) and int(text) <= MAX_INT64):
        refuse(f"{label}: {what} is not a canonical positive int64 decimal string")


def load_mapping(data):
    try:
        mapping = strict_json(data)
    except StrictJSONError as exc:
        refuse(f"mapping is not strict JSON ({exc.defect})")
    require_keys(mapping, ENVELOPE_KEYS, "mapping envelope")
    try:
        json.dumps(mapping, ensure_ascii=False).encode("utf-8")
    except UnicodeEncodeError:
        refuse("mapping holds a lone surrogate escape")
    if type(mapping["schema_version"]) is not int or mapping["schema_version"] != 1:
        refuse("mapping schema_version is not 1")
    if not isinstance(mapping["revision"], str):
        refuse("mapping revision is not a string")
    root = mapping["input_root"]
    if (not isinstance(root, str) or not root or root.startswith("/")
            or "\\" in root or "\x00" in root):
        refuse("mapping input_root is not a relative POSIX path")
    for key in ("outside_members", "transforms"):
        if not isinstance(mapping[key], list):
            refuse(f"mapping {key} is not a list")
    for name in mapping["outside_members"]:
        check_member(name, "outside_members entry")
    if len(set(mapping["outside_members"])) != len(mapping["outside_members"]):
        refuse("outside_members repeats a member")
    for index, entry in enumerate(mapping["transforms"]):
        check_transform(index, entry)
    return mapping


def check_transform(index, entry):
    label = f"transform #{index}"
    if not isinstance(entry, dict):
        refuse(f"{label} is not a JSON object")
    kind = entry.get("kind")
    if not isinstance(kind, str) or kind not in TRANSFORM_KEYS:
        refuse(f"{label} has unknown kind {kind!r}")
    require_keys(entry, TRANSFORM_KEYS[kind], label)
    check_member(entry["member"], f"{label} member")
    label = f"transform #{index} ({kind} {entry['member']})"
    if kind == "digest":
        if entry["reason"] != DIGEST_REASON:
            refuse(f"{label}: reason is not {DIGEST_REASON}")
        if not isinstance(entry["pointer"], str):
            refuse(f"{label}: pointer is not a string")
        if not isinstance(entry["old"], str) or not DIGEST_VALUE.fullmatch(entry["old"]):
            refuse(f"{label}: old is not a sha256:<64 lowercase hex> string")
        recipe = entry["recipe"]
        recipe_kind = recipe.get("kind") if isinstance(recipe, dict) else None
        if not isinstance(recipe_kind, str) or recipe_kind not in RECIPE_KEYS:
            refuse(f"{label}: recipe has unknown kind {recipe_kind!r}")
        require_keys(recipe, RECIPE_KEYS[recipe_kind], f"{label} recipe")
        check_member(recipe["member"], f"{label} recipe member")
        if recipe_kind == "jcs_sha256":
            if not isinstance(recipe["pointer"], str):
                refuse(f"{label}: recipe pointer is not a string")
            omit = recipe["omit"]
            if not isinstance(omit, list) or not all(isinstance(key, str) for key in omit) or len(set(omit)) != len(omit):
                refuse(f"{label}: recipe omit is not a list of distinct strings")
        return
    if not isinstance(entry["type"], str) or entry["type"] not in TYPES:
        refuse(f"{label}: unknown type {entry['type']!r}")
    if not isinstance(entry["reason"], str) or entry["reason"] not in PRIVATE_REASONS:
        refuse(f"{label}: unknown reason {entry['reason']!r}")
    if kind == "pointer":
        if not isinstance(entry["pointer"], str):
            refuse(f"{label}: pointer is not a string")
        if not isinstance(entry["old"], str) or not entry["old"]:
            refuse(f"{label}: old is not a non-empty JSON string")
        if not isinstance(entry["value"], str):
            refuse(f"{label}: value is not a JSON string")
        old, value = entry["old"].encode("utf-8"), entry["value"].encode("utf-8")
    else:
        for key in ("start", "end"):
            if type(entry[key]) is not int:
                refuse(f"{label}: {key} is not an integer")
        if not isinstance(entry["old_hex"], str) or not entry["old_hex"] or not HEX.fullmatch(entry["old_hex"]):
            refuse(f"{label}: old_hex is not non-empty hex")
        if not isinstance(entry["value_hex"], str) or not HEX.fullmatch(entry["value_hex"]):
            refuse(f"{label}: value_hex is not hex")
        old, value = bytes.fromhex(entry["old_hex"]), bytes.fromhex(entry["value_hex"])
    check_typed(label, entry["type"], old, "old")
    check_typed(label, entry["type"], value, "value")
    if old == value:
        refuse(f"{label}: value equals old")


# The input tree and the destinations.

def check_regular(path, flag):
    try:
        info = os.lstat(path)
    except FileNotFoundError:
        refuse(f"{flag} does not exist: {path}")
    if stat.S_ISLNK(info.st_mode):
        refuse(f"{flag} is a symlink: {path}")
    if not stat.S_ISREG(info.st_mode):
        refuse(f"{flag} is not a regular file: {path}")


def inside(path, root):
    return path == root or path.is_relative_to(root)


def plan_destinations(args, input_root, mapping_path):
    named = {"--out": args.out, "--ledger-out": args.ledger_out,
             "--manifest-out": args.manifest_out, "--digest-out": args.digest_out}
    resolved = {}
    for flag, raw in named.items():
        if os.path.lexists(raw):
            refuse(f"{flag} already exists: {raw}")
        resolved[flag] = Path(raw).resolve()
    if len(set(resolved.values())) != len(resolved):
        refuse("--out, --ledger-out, --manifest-out and --digest-out must name four different paths")
    out = resolved["--out"]
    if inside(out, input_root):
        refuse(f"--out is the input root or inside it: {out}")
    if not out.parent.is_dir():
        refuse(f"the parent of --out is not a directory: {out.parent}")
    if inside(Path(os.path.realpath(mapping_path)), out):
        refuse("--mapping is inside --out; the mapping is private")
    in_tree = {}
    for flag in ("--ledger-out", "--manifest-out", "--digest-out"):
        path = resolved[flag]
        if inside(path, input_root):
            refuse(f"{flag} is inside the input root, which the program never changes")
        if inside(path, out):
            if flag == "--ledger-out":
                refuse("--ledger-out is inside --out; the ledger is private")
            in_tree[flag] = path.relative_to(out).as_posix()
        elif not path.parent.is_dir():
            refuse(f"the parent of {flag} is not a directory: {path.parent}")
    return resolved, in_tree


def check_input_name(name):
    try:
        name.encode("utf-8")
    except UnicodeEncodeError:
        refuse(f"input file name is not UTF-8: {name!r}")
    check_member(name, "input file name")


def read_inputs(bundle_prefix, input_root, outside_members):
    outside = set(outside_members)
    for name in outside:
        if not bundle_prefix or name.startswith(bundle_prefix):
            refuse(f"outside member {name} lies inside the catalogue directory")
    files = {}
    pending = [(input_root, "")]
    while pending:
        directory, prefix = pending.pop()
        with os.scandir(directory) as entries:
            for entry in entries:
                name = prefix + entry.name
                if entry.is_symlink():
                    refuse(f"input tree holds a symlink: {name}")
                if entry.is_dir(follow_symlinks=False):
                    pending.append((entry.path, name + "/"))
                elif name.startswith(bundle_prefix) or name in outside:
                    check_input_name(name)
                    if not entry.is_file(follow_symlinks=False):
                        refuse(f"input tree holds a file that is not regular: {name}")
                    files[name] = Path(entry.path).read_bytes()
    for name in outside:
        if name not in files:
            refuse(f"outside member {name} is missing or is not a regular file")
    return files


def check_destinations_against_inputs(in_tree, input_root, mapping_path, files):
    mapping_real = Path(os.path.realpath(mapping_path))
    if inside(mapping_real, input_root) and mapping_real.relative_to(input_root).as_posix() in files:
        refuse("--mapping is one of the files the tree publishes")
    names = list(in_tree.values())
    for flag, name in in_tree.items():
        clash = name in files or any(other.startswith(name + "/") for other in list(files) + names)
        parts = name.split("/")
        clash = clash or any("/".join(parts[:end]) in files for end in range(1, len(parts)))
        if name == "." or clash:
            refuse(f"{flag} collides with a file or directory of the tree: {name}")


def string_token_paths(tree):
    """Index string token spans by their start offsets, including object keys."""
    paths, stack = {}, [(tree, [])]
    while stack:
        node, path = stack.pop()
        if node.kind == "string":
            paths[node.start] = (node.end, path, False)
        elif node.kind == "object":
            for key, child in node.items:
                paths[key.start] = (key.end, path + [key.value], True)
                stack.append((child, path + [key.value]))
        elif node.kind == "array":
            stack.extend((child, path + [str(i)]) for i, child in enumerate(node.value))
    return paths


class Corpus:
    """The input files, with cached strict parses and span trees."""

    def __init__(self, files):
        self.files = files
        self._results = {}
        self._trees = {}
        self._strings = {}

    def result(self, name):
        if name not in self._results:
            self._results[name] = parse_result(self.files[name])
        return self._results[name]

    def defect(self, name):
        return self.result(name)[1]

    def value(self, name, label):
        value, defect = self.result(name)
        if defect is not None:
            refuse(f"{label}: {name} is not strict JSON ({defect[0]})")
        return value

    def is_json(self, name):
        return (name.endswith(JSON_SUFFIXES) or self.files[name].lstrip()[:1] in (b"{", b"[")
                or self.defect(name) is None)

    def tree(self, name, label):
        if name not in self._trees:
            self.value(name, label)
            try:
                self._trees[name] = _SpanParser(self.files[name]).parse()
            except (ValueError, RecursionError) as exc:
                refuse(f"{label}: {name} cannot be tokenized for splicing ({exc})")
        return self._trees[name]

    def string_paths(self, name, label):
        if name not in self._strings:
            self._strings[name] = string_token_paths(self.tree(name, label))
        return self._strings[name]


# The transforms.

class DigestStep:
    __slots__ = ("index", "entry", "label", "member", "tokens", "source", "recipe_tokens", "omit")

    def __init__(self, index, entry, label, tokens, recipe_tokens):
        self.index = index
        self.entry = entry
        self.label = label
        self.member = entry["member"]
        self.tokens = tokens
        self.source = entry["recipe"]["member"]
        self.recipe_tokens = recipe_tokens
        self.omit = frozenset(entry["recipe"].get("omit", ()))

    def covers(self, tokens):
        """Whether the recipe's hashed bytes include the string at tokens."""
        if self.recipe_tokens is None:
            return True
        depth = len(self.recipe_tokens)
        if tokens[:depth] != self.recipe_tokens:
            return False
        return not (len(tokens) > depth and tokens[depth] in self.omit)


def recipe_digest(label, step, data, load):
    recipe = step.entry["recipe"]
    if recipe["kind"] == "file_sha256":
        return "sha256:" + sha256_hex(data)
    value = resolve_value(label, load(), step.recipe_tokens, recipe["pointer"])
    if step.omit:
        if not isinstance(value, dict):
            refuse(f"{label}: recipe omit needs an object at {recipe['pointer']}")
        value = {key: child for key, child in value.items() if key not in step.omit}
    return "sha256:" + sha256_hex(canonical(label, value))


def string_target(label, entry, corpus):
    tokens = pointer_tokens(label, entry["pointer"])
    check_protected(label, tokens, entry["reason"])
    node = resolve_node(label, corpus.tree(entry["member"], label), tokens, entry["pointer"])
    if node.kind != "string":
        refuse(f"{label}: the value at {entry['pointer']} is a JSON {node.kind}, not a string")
    if node.value != entry["old"]:
        refuse(f"{label}: old does not equal the string at {entry['pointer']}")
    return node, tokens


def raw_location(label, entry, corpus):
    """A raw edit's span and value, and in a valid JSON member the start of its string value."""
    member = entry["member"]
    data = corpus.files[member]
    start, end = entry["start"], entry["end"]
    if not 0 <= start < end <= len(data):
        refuse(f"{label}: span [{start}, {end}) is empty, negative or past the member's {len(data)} bytes")
    old, new = bytes.fromhex(entry["old_hex"]), bytes.fromhex(entry["value_hex"])
    if data[start:end] != old:
        refuse(f"{label}: the bytes at [{start}, {end}) do not equal old_hex")
    if corpus.defect(member) is not None:
        return start, end, new, None
    # Only the text between a string value's quotes; never a key, a quote or other JSON syntax.
    for opening, (closing, path, is_key) in corpus.string_paths(member, label).items():
        if opening < start and end < closing and not is_key:
            check_protected(label, path, entry["reason"])
            return start, end, new, opening
    refuse(f"{label}: span [{start}, {end}) is not inside one JSON string value of the valid JSON member")


def number_values(data):
    """The numbers of a malformed JSON member, in order, without binary floating-point comparisons.

    Numbers are lexed outside strings, so their order survives the shifted offsets of an edit.
    """
    values, pos = [], 0
    while (match := _LEXEME.search(data, pos)) is not None:
        start = match.start()
        if match.group() == b'"':
            pos = start + 1
            while (quote := _QUOTE_OR_BACKSLASH.search(data, pos)) is not None:
                pos = quote.end()
                if quote.group() == b'"':
                    break
                pos += 1
            else:
                break
            continue
        token = _NUMBER.match(data, start)
        pos = token.end()
        if ((start == 0 or data[start - 1] in b" \t\r\n[{,:")
                and (pos == len(data) or data[pos] in b" \t\r\n]},:")):
            values.append(Decimal(token.group().decode("ascii")))
    return tuple(values)


def check_structure(member, edited, before, after):
    """Refuse unless after keeps before's keys, array lengths, kinds and unedited values.

    before and after are (bytes, span tree) of a valid JSON member. edited holds the start
    offsets, in before, of the string values the transforms replace. A number compares as a
    decimal of its token, never as a binary float.
    """
    (old_data, old_tree), (new_data, new_tree) = before, after
    pending = [(old_tree, new_tree, "")]
    while pending:
        old, new, pointer = pending.pop()
        if old.kind != new.kind:
            refuse(f"transforms change the JSON {old.kind} at {pointer or 'the root'} in {member} into a {new.kind}")
        if old.kind == "object":
            if [key.value for key, _ in old.items] != [key.value for key, _ in new.items]:
                refuse(f"transforms change the keys of the object at {pointer or 'the root'} in {member}")
            pending.extend((old_child, new_child, pointer + "/" + key.value.replace("~", "~0").replace("/", "~1"))
                           for (key, old_child), (_, new_child) in zip(old.items, new.items))
        elif old.kind == "array":
            if len(old.value) != len(new.value):
                refuse(f"transforms change the length of the array at {pointer or 'the root'} in {member}")
            pending.extend((old_child, new_child, f"{pointer}/{index}")
                           for index, (old_child, new_child) in enumerate(zip(old.value, new.value)))
        elif old.start not in edited:
            if old.kind == "number":
                changed = (Decimal(old_data[old.start:old.end].decode("ascii"))
                           != Decimal(new_data[new.start:new.end].decode("ascii")))
            else:
                changed = old.value != new.value
            if changed:
                refuse(f"transforms change the unedited JSON value at {pointer or 'the root'} in {member}")


def render(data, spans, replacements):
    chunks, cursor = [], 0
    for start, end, index in spans:
        replacement = replacements.get(index)
        if replacement is None:
            continue
        chunks.extend((data[cursor:start], replacement))
        cursor = end
    chunks.append(data[cursor:])
    return b"".join(chunks)


def check_overlaps(edits):
    for member, spans in edits.items():
        spans.sort()
        for (_, end, first), (start, _, second) in zip(spans, spans[1:]):
            if start < end:
                refuse(f"transforms #{first} and #{second} overlap in {member}")


def existing_identities(corpus):
    found = set()
    for name in corpus.files:
        value, defect = corpus.result(name)
        if defect is not None:
            continue
        stack = [value]
        while stack:
            value = stack.pop()
            if isinstance(value, dict):
                stack.extend(value.values())
            elif isinstance(value, list):
                stack.extend(value)
            elif isinstance(value, str):
                found.add(value)
            elif isinstance(value, bool) or value is None:
                continue
            elif isinstance(value, int):
                found.add(str(value))
            elif isinstance(value, float) and value.is_integer():
                found.add(str(int(value)))
    return found


def check_pseudonyms(pairs, corpus):
    forward, backward = {}, {}
    for index, type_, old, new in pairs:
        prior = forward.setdefault((type_, old), (new, index))
        if prior[0] != new:
            refuse(f"transform #{index} maps an old value differently from transform #{prior[1]}")
        owner = backward.setdefault((type_, new), (old, index))
        if owner[0] != old:
            refuse(f"transform #{index} gives the value of transform #{owner[1]} to a different old value")
    decimals = sorted((int(old), int(new), index) for (type_, old), (new, index) in forward.items()
                      if type_ == "decimal_id")
    for (_, previous, first), (_, current, second) in zip(decimals, decimals[1:]):
        if current <= previous:
            refuse(f"decimal_id values of transforms #{first} and #{second} do not keep their olds' order")
    for old, new, index in decimals:
        if (old > MAX_SAFE_INTEGER) != (new > MAX_SAFE_INTEGER):
            refuse(f"transform #{index}: decimal_id value changes whether the id is above 2**53-1")
    if decimals:
        existing = existing_identities(corpus)
        for _, new, index in decimals:
            if str(new) in existing:
                refuse(f"transform #{index}: decimal_id value equals an existing value of the original JSON")


def digest_order(steps):
    by_member, by_index = {}, {step.index: step for step in steps}
    for step in steps:
        by_member.setdefault(step.member, []).append(step)
    needs = {step.index: set() for step in steps}
    users = {step.index: [] for step in steps}
    for step in steps:
        for other in by_member.get(step.source, ()):
            if step.covers(other.tokens):
                needs[step.index].add(other.index)
                users[other.index].append(step.index)
    ready = [index for index, deps in needs.items() if not deps]
    heapq.heapify(ready)
    order = []
    while ready:
        index = heapq.heappop(ready)
        order.append(by_index[index])
        for user in users[index]:
            needs[user].discard(index)
            if not needs[user]:
                heapq.heappush(ready, user)
    if len(order) != len(steps):
        stuck = ", ".join(f"#{index}" for index in sorted(index for index, deps in needs.items() if deps))
        refuse(f"digest transforms form a dependency cycle: {stuck}")
    return order


def apply_transforms(entries, corpus):
    edits, replacements = {}, {}
    pairs, steps, scan, digest_scan = [], [], {}, {}
    raw_members, edited_strings = set(), {}
    for index, entry in enumerate(entries):
        kind, member = entry["kind"], entry["member"]
        label = f"transform #{index} ({kind} {member})"
        if member not in corpus.files:
            refuse(f"{label}: member is not in the tree (the catalogue directory or outside_members)")
        if kind == "raw":
            start, end, new, string_start = raw_location(label, entry, corpus)
            replacements[index] = new
            old, value = bytes.fromhex(entry["old_hex"]), new
            raw_members.add(member)
        else:
            node, tokens = string_target(label, entry, corpus)
            start, end, string_start = node.start, node.end, node.start
        edits.setdefault(member, []).append((start, end, index))
        if string_start is not None:
            edited_strings.setdefault(member, set()).add(string_start)
        if kind == "digest":
            recipe = entry["recipe"]
            if recipe["member"] not in corpus.files:
                refuse(f"{label}: recipe member {recipe['member']} is not in the tree")
            recipe_tokens = pointer_tokens(label, recipe["pointer"]) if recipe["kind"] == "jcs_sha256" else None
            step = DigestStep(index, entry, label, tokens, recipe_tokens)
            source = recipe["member"]
            original = recipe_digest(label, step, corpus.files[source], lambda: corpus.value(source, label))
            if original != entry["old"]:
                refuse(f"{label}: the recipe over the original input does not give old; "
                       "a digest is never repaired or retargeted")
            steps.append(step)
            continue
        if kind == "pointer":
            old, value = entry["old"].encode("utf-8"), entry["value"].encode("utf-8")
            replacements[index] = json_string(entry["value"])
        pairs.append((index, entry["type"], old, value))
        scan.setdefault(old, index)

    check_overlaps(edits)
    check_pseudonyms(pairs, corpus)

    rendered = {member: render(corpus.files[member], spans, replacements) for member, spans in edits.items()}
    for member, data in rendered.items():
        before, after = corpus.defect(member), parse_result(data)[1]
        if before != after:
            refuse(f"transforms change the strict JSON result of {member} from "
                   f"{before[0] if before else 'valid'} to {after[0] if after else 'valid'}"
                   + (" (detail)" if before and after and before[0] == after[0] else ""))
        # A pointer or digest edit swaps one string token for another; only raw bytes can
        # close a string and so add, move or rename a field.
        if member not in raw_members:
            continue
        if before is None:
            check_structure(member, edited_strings[member], (corpus.files[member], corpus.tree(member, member)),
                            (data, _SpanParser(data).parse()))
        elif corpus.is_json(member) and number_values(corpus.files[member]) != number_values(data):
            refuse(f"transforms change a JSON number value in {member}")

    values = {}
    for step in digest_order(steps):
        source = step.source
        if source not in rendered:
            rendered[source] = render(corpus.files[source], edits.get(source, ()), replacements)
        data = rendered[source]

        def load(data=data, step=step):
            value, defect = parse_result(data)
            if defect is not None:
                refuse(f"{step.label}: recipe member {step.source} is not strict JSON after its transforms")
            return value

        value = recipe_digest(step.label, step, data, load)
        values[step.index] = value
        replacements[step.index] = json_string(value)
        rendered.pop(step.member, None)
        digest_scan.setdefault(step.entry["old"].encode("utf-8"), step.index)

    outputs = {name: render(data, edits[name], replacements) if name in edits else data
               for name, data in corpus.files.items()}
    olds = sorted(scan.items(), key=lambda item: item[1])
    digest_olds = sorted(digest_scan.items(), key=lambda item: item[1])
    for name in sorted(outputs, key=lambda name: name.encode("utf-8")):
        # A Markdown member is prose: a digest it quotes describes the original bytes and binds
        # nothing, so only the private values themselves are refused there.
        checked = olds if name.endswith(".md") else olds + digest_olds
        for old, index in checked:
            offset = outputs[name].find(old)
            if offset >= 0:
                refuse(f"output {name} still holds the old value of transform #{index} at byte {offset}")

    ledger_transforms = []
    for index, entry in enumerate(entries):
        recorded = dict(entry)
        if index in values:
            recorded["value"] = values[index]
        ledger_transforms.append(recorded)
    return outputs, ledger_transforms


# Publication.

def claim(path, directory):
    """Create an empty directory or file at path; FileExistsError if any path is there.

    mkdir and O_CREAT|O_EXCL never replace anything, a dangling symlink included, so a
    staged output renamed over its own claim replaces no other writer's path. Linux's
    renameat2 RENAME_NOREPLACE would do both at once, but under gVisor it fails with EINVAL.
    """
    if directory:
        os.mkdir(path, 0o700)
    else:
        os.close(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_CLOEXEC, 0o600))


def publish(out, tree, side_files):
    """Stage every output in a temporary sibling, claim each destination, then rename each over its claim."""
    mask = os.umask(0)
    os.umask(mask)
    staged, claimed, published = [], [], []
    try:
        staging = Path(tempfile.mkdtemp(prefix=f".{out.name}.", suffix=".partial", dir=out.parent))
        staged.append((staging, out, True))
        os.chmod(staging, 0o777 & ~mask)
        for name, data in tree.items():
            path = staging.joinpath(*name.split("/"))
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
        for final, data, private in side_files:
            descriptor, temporary = tempfile.mkstemp(prefix=f".{final.name}.", suffix=".partial", dir=final.parent)
            staged.append((Path(temporary), final, False))
            with os.fdopen(descriptor, "wb") as handle:
                handle.write(data)
            if not private:
                os.chmod(temporary, 0o666 & ~mask)
        for temporary, final, directory in staged:
            try:
                claim(final, directory)
            except FileExistsError:
                refuse(f"{final} appeared while the outputs were written")
            claimed.append(final)
        for temporary, final, directory in staged:
            os.rename(temporary, final)
            published.append(final)
    except BaseException:
        for temporary, final, directory in staged:
            if final in published:
                discard(final, directory)
                continue
            discard(temporary, directory)
            if final in claimed:
                # Still this run's empty claim; rmdir refuses to take anything put inside it.
                with contextlib.suppress(OSError):
                    if directory:
                        os.rmdir(final)
                    else:
                        os.unlink(final)
        raise


def discard(path, directory):
    if directory:
        shutil.rmtree(path, ignore_errors=True)
    elif os.path.lexists(path):
        os.unlink(path)


def neutralize(args):
    mapping_path = Path(args.mapping)
    check_regular(mapping_path, "--mapping")
    mapping_bytes = mapping_path.read_bytes()
    mapping = load_mapping(mapping_bytes)

    catalogue_path = Path(args.catalogue)
    check_regular(catalogue_path, "--catalogue")
    catalogue_dir = Path(os.path.abspath(catalogue_path)).parent
    candidate = catalogue_dir
    if candidate.is_symlink():
        refuse("the catalogue directory is a symlink")
    for part in mapping["input_root"].split("/"):
        candidate = candidate / part
        if candidate.is_symlink():
            refuse("input_root passes through a symlink")
    input_root = candidate.resolve(strict=True)
    if not input_root.is_dir():
        refuse("input_root is not a directory")
    if not inside(catalogue_dir, input_root):
        refuse("input_root does not contain the catalogue directory")
    relative = catalogue_dir.relative_to(input_root).as_posix()
    bundle_prefix = "" if relative == "." else relative + "/"

    resolved, in_tree = plan_destinations(args, input_root, mapping_path)
    files = read_inputs(bundle_prefix, input_root, mapping["outside_members"])
    check_destinations_against_inputs(in_tree, input_root, mapping_path, files)

    corpus = Corpus(files)
    outputs, ledger_transforms = apply_transforms(mapping["transforms"], corpus)

    manifest = rows(outputs)
    digest = "sha256:" + sha256_hex(canonical("manifest", manifest))
    manifest_bytes = b"[\n" + b",\n".join(canonical("manifest", row) for row in manifest) + b"\n]\n"
    ledger = {
        "mapping_revision": mapping["revision"],
        "mapping_sha256": sha256_hex(mapping_bytes),
        "inputs": rows(files),
        "outputs": manifest,
        "transforms": ledger_transforms,
        "manifest_digest": digest,
    }
    ledger_bytes = json.dumps(ledger, ensure_ascii=False, indent=2).encode("utf-8") + b"\n"

    tree = dict(outputs)
    side_files = [(resolved["--ledger-out"], ledger_bytes, True)]
    for flag, data in (("--manifest-out", manifest_bytes), ("--digest-out", (digest + "\n").encode("ascii"))):
        if flag in in_tree:
            tree[in_tree[flag]] = data
        else:
            side_files.append((resolved[flag], data, False))
    publish(resolved["--out"], tree, side_files)


class CLIParser(argparse.ArgumentParser):
    def error(self, message):
        refuse(message)


def main(argv=None):
    parser = CLIParser(
        prog=PROG, allow_abbrev=False,
        description="Write the neutral API42 catalogue tree, its manifest and digest, and the private ledger.")
    parser.add_argument("--catalogue", required=True, help="the private catalogue.json")
    parser.add_argument("--mapping", required=True, help="the private mapping")
    parser.add_argument("--out", required=True, help="the neutral tree to create")
    parser.add_argument("--ledger-out", required=True, help="the private ledger to create")
    parser.add_argument("--manifest-out", required=True, help="the public manifest to create")
    parser.add_argument("--digest-out", required=True, help="the public manifest digest file to create")
    try:
        args = parser.parse_args(argv)
        neutralize(args)
    except Refusal as exc:
        reason = str(exc)
    except OSError as exc:
        reason = f"I/O error: {exc}"
    except (ValueError, ArithmeticError, RecursionError, RuntimeError) as exc:
        reason = f"invalid input: {exc}"
    else:
        return 0
    print(f"{PROG}: refused: {' '.join(reason.split())}", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
