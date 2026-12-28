#!/usr/bin/env python3
import argparse
from collections import Counter
from contextlib import ExitStack
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import sys
import tarfile
import xml.etree.ElementTree as ET


MANIFEST_SHA256 = "f80eceb8cd64fd9eff9f85fbe52d88433a749f9cf78059131a0548c2a1a63ea8"
PROFILES = ("chromium", "iphone")
WITNESS = "quote-composition-witness.e2e.ts"
STOCK = "ask-card-quote.e2e.ts"
PROJECT_TAG = re.compile(r"\[([^\]]+)\] (.+)")
FAULT_TAGS = {"failure", "error", "skipped"}

MAIN_ADDITIONS = (
    "document Quote reply opens the composer from Spec @phone",
    "W18 acceptance: send a pending quote after an edit inside the selection @phone",
    "W18 acceptance: send a pending quote after an edit outside the selection @phone",
    "W18 acceptance: inline picture and spaces keep their live anchor @phone",
    "W18 acceptance: adjacent inline pictures and spaces keep their live anchor @phone",
    "W18 acceptance: clearing a read-only selection retires Quote reply @phone",
)
CHROMIUM_ADDITIONS = (
    "a comment drawn under its block in a document quotes into its thread's reply box",
    "the shortcut help lists q on the ask card and on the page",
)
STOCK_TITLE = "a live project quote keeps selected words across paragraphs and links to the first block @phone"
REVIEW = {
    "quote-bar-chrome-follow-up.e2e.ts": (
        "W18 follow-up: editable toolbar closes while editing @phone",
        "W18 follow-up: editable toolbar closes after Quote reply @phone",
        "W18 follow-up: text inside the anchored thread uses its thread toolbar @phone",
    ),
    "quote-source-shapes.e2e.ts": (
        "W18 source control: heading and paragraph @phone",
        "W18 source control: end at the start of the next paragraph @phone",
        "W18 source control: inline leaf across paragraphs @phone",
        "W18 source control: list items @phone",
        "W18 source control: selected formatting replaced without changing the words @phone",
        "W18 source control: typing q replaces a selection in a focused editor @phone",
        "W18 source control: selected front matter sends an unanchored quote @phone",
    ),
    "quote-saved-source-witness.e2e.ts": (
        "W18 saved quote returns to the second matching block and normal references read its saved text @phone",
    ),
}


def title_parts(name):
    match = PROJECT_TAG.fullmatch(name)
    if match is None or match[1] not in PROFILES:
        raise ValueError(f"expected a JUnit case name with a supported project tag, got {name!r}")
    return match[1], match[2]


def expected_identities(manifest):
    contents = manifest.read_bytes()
    digest = hashlib.sha256(contents).hexdigest()
    if digest != MANIFEST_SHA256:
        raise ValueError(f"{manifest} SHA-256 is {digest}, expected {MANIFEST_SHA256}")
    original = {profile: [] for profile in PROFILES}
    for name in json.loads(contents)["cases"]:
        profile, title = title_parts(name)
        original[profile].append(title)
    if {key: len(names) for key, names in original.items()} != {"chromium": 40, "iphone": 19}:
        raise ValueError("pinned manifest does not enumerate the original 40 Chromium and 19 iPhone rows")

    expected = {
        profile: [(WITNESS, title, profile) for title in original[profile] + list(MAIN_ADDITIONS)]
        for profile in PROFILES
    }
    expected["chromium"].extend((WITNESS, title, "chromium") for title in CHROMIUM_ADDITIONS)
    expected["stock"] = [(STOCK, STOCK_TITLE, profile) for profile in PROFILES]
    expected["review"] = [
        (filename, title, profile)
        for filename, titles in REVIEW.items()
        for title in titles
        for profile in PROFILES
    ]
    return expected


def read_cases(content):
    cases = []
    for row in ET.fromstring(content).iter("testcase"):
        filename = row.get("classname")
        name = row.get("name")
        if not filename or name is None:
            raise ValueError(f"JUnit case is missing classname or name: {row.attrib!r}")
        profile, title = title_parts(name)
        faults = [
            (element.tag, element.get("message") or (element.text or "").strip().split("\n")[0])
            for element in row
            if element.tag in FAULT_TAGS
        ]
        cases.append(((filename, title, profile), faults))
    return cases


def differences(observed, expected):
    actual = Counter(identity for identity, _ in observed)
    wanted = Counter(expected)
    return wanted - actual, actual - wanted


def fixture_xml(identities):
    suite = ET.Element("testsuite")
    for filename, title, profile in identities:
        ET.SubElement(suite, "testcase", {"classname": filename, "name": f"[{profile}] {title}"})
    return ET.tostring(suite)


def verify_comparison(expected):
    for category, identities in expected.items():
        if not identities or len(identities) != len(set(identities)):
            raise ValueError(f"empty or duplicate expected identities in {category}")
        if any(differences(read_cases(fixture_xml(identities)), identities)):
            raise ValueError(f"{category}: comparison failed its exact-identity control")
        removed, *remaining = identities
        filename, title, profile = removed
        replacement = ("substituted-identity-control.e2e.ts", title, profile)
        substituted = read_cases(fixture_xml([replacement, *remaining]))
        missing, extra = differences(substituted, identities)
        if (len(substituted) != len(identities)
                or missing != Counter([removed]) or extra != Counter([replacement])):
            raise ValueError(f"{category}: comparison missed a same-count substitution retaining the title and profile")
        missing, extra = differences(read_cases(fixture_xml(remaining)), identities)
        if missing != Counter([removed]) or extra:
            raise ValueError(f"{category}: comparison missed a removed identity")
        print(f"CONTROL {category}: accepted exact population, rejected missing row and file substitution with the same title, profile, and count")


def label(identity):
    filename, title, profile = identity
    return f"[{profile}] {filename} :: {title}"


def audit_xml(content, expected, filename):
    if content is None:
        print(f"UNKNOWN {filename}: required file is missing")
        return 2
    try:
        rows = read_cases(content)
    except (ValueError, ET.ParseError) as error:
        print(f"UNKNOWN {filename}: {error}")
        return 2
    if not rows:
        print(f"UNKNOWN {filename}: zero enumerated cases, expected {len(expected)}")
        return 2
    missing, extra = differences(rows, expected)
    for cases, outcome in [(missing, "MISSING"), (extra, "UNEXPECTED")]:
        for identity, count in sorted(cases.items()):
            print(f"{outcome} {filename}: {label(identity)} (x{count})")
    outcomes = Counter()
    for identity, faults in sorted(rows):
        result = ", ".join(f"{kind}: {message}" for kind, message in faults) if faults else "passed"
        outcomes["failed_or_skipped" if faults else "passed"] += 1
        print(f"CASE {filename}: {label(identity)} | {result}")
    print(f"SUMMARY {filename}: {len(rows)}/{len(expected)} rows, {outcomes['passed']} passed, "
          f"{outcomes['failed_or_skipped']} failed or skipped, {sum(missing.values())} missing, "
          f"{sum(extra.values())} unexpected")
    return int(bool(missing or extra or outcomes["failed_or_skipped"]))


def evidence_reader(path, categories, stack):
    if path.is_dir():
        def read(filename):
            try:
                return (path / filename).read_bytes()
            except FileNotFoundError:
                return None
        return read

    archive = stack.enter_context(tarfile.open(path, "r:*"))
    files = {}
    parents = set()
    for member in archive.getmembers():
        name = PurePosixPath(member.name)
        if name.suffix == ".xml" and name.stem in categories and member.isfile():
            if name.name in files:
                raise ValueError(f"ambiguous archive: duplicate {name.name}")
            files[name.name] = member
            parents.add(name.parent)
    if len(parents) > 1:
        raise ValueError("required XML members are in different archive directories")

    def read(filename):
        member = files.get(filename)
        if member is None:
            return None
        with archive.extractfile(member) as stream:
            return stream.read()

    return read


def main():
    parser = argparse.ArgumentParser(description="Audit exact Playwright identities in the final W18 browser receipts.")
    parser.add_argument("--manifest", required=True, type=Path, help="original pinned manifest.json from the publication inputs")
    parser.add_argument("--extra-case", action="append", nargs=4, default=[],
                        metavar=("XML_STEM", "PROFILE", "CLASSNAME", "TITLE"),
                        help="require one additional exact row, in an existing or separate XML file")
    parser.add_argument("--controls-only", action="store_true", help="exercise the identity comparison without an evidence file")
    parser.add_argument("evidence", nargs="?", type=Path, help="directory containing results or the archived tar file")
    args = parser.parse_args()
    if args.controls_only == (args.evidence is not None):
        parser.error("supply an evidence directory/archive or use --controls-only")
    try:
        expected = expected_identities(args.manifest)
        for category, profile, filename, title in args.extra_case:
            if not re.fullmatch(r"[a-z][a-z0-9_-]*", category) or profile not in PROFILES or not filename or not title:
                raise ValueError(f"invalid extra-case fields: {(category, profile, filename, title)!r}")
            expected.setdefault(category, []).append((filename, title, profile))
        verify_comparison(expected)
        if args.controls_only:
            return 0
        with ExitStack() as stack:
            read = evidence_reader(args.evidence, expected, stack)
            status = 0
            for category, identities in expected.items():
                filename = f"{category}.xml"
                status = max(status, audit_xml(read(filename), identities, filename))
            return status
    except (OSError, ValueError, KeyError, tarfile.TarError) as error:
        print(f"UNKNOWN: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
