import hashlib
import json
import re
from typing import NamedTuple
from xml.etree import ElementTree

LIVE_CALL = re.compile(r'''(?m)^\s*live_daemon_proof\s+(?:'[^']*'|"[^"]*")\s+\S+\s+(Test\w+)\b''')
MATRIX_ROW = re.compile(r"(?m)^\s*'([^|']+)\|([^|']+)\|[^|']+\|[^|']+\|(Test\w+)(?:\|[^']+)?'$")
LOCATION = re.compile(r"\$\((?:r?locationpath|rootpath) ([^\s)]+)\)")
GO_TEST = re.compile(r"(?m)^func (Test\w+)\(t \*testing\.T\)")
OWNER_PARTS = re.compile(r'(?m)^var ownerStepsClientParts = \[\]string\{([^}]+)\}')
PROTECTED_MERGE = "49494c15a5b11c36e64c412eea1cc69702fb71e5"
PROTECTED_PARENT = "5bb99f0e17f1d5ca97141a264f845504e4ecf29d"
PREDECESSOR_DIGEST = "4df87b56044ef0ff920d596234ac34b4c66fdee87b914b9eb11651bb1b4d872e"


class Selection(NamedTuple):
    target: str
    script: str
    package: str
    test: str
    case: str

    def describe(self):
        name = f"{self.test or self.script}{'/' + self.case if self.case else ''}"
        return f"{name} ({self.target})"


def label(value):
    return "//scripts" + value if value.startswith(":") else value.removeprefix("@")


def location(value):
    match = LOCATION.fullmatch(value)
    return label(match[1]) if match else ""


def expand_entrypoints(rules):
    entries = {}
    for target, rule in sorted(rules.items()):
        kind = rule["kind"]
        if kind == "test_suite":
            entries[target] = ("", tuple(map(label, rule["tests"])), "")
            continue
        if not kind.endswith("_test"):
            continue
        args = list(rule.get("args", ()))
        if kind == "timed_service_test":
            assert args[0].isdigit() and location(args[1]) == label(rule["service"]), target
            service = rules[label(rule["service"])]
            assert args[2:] == service["args"], f"{target}: service arguments differ from the public test"
            args = args[2:]
            env = service.get("env", {})
            runner = rules[label(service["test"])]
        elif kind == "sh_test":
            env = rule.get("env", {})
            runner = rule
            if args and args[0].isdigit():
                args = args[2:]
        else:
            raise AssertionError(f"{target}: unknown proof test rule {kind}")
        srcs = tuple(map(label, runner.get("srcs", ())))
        wrapped = location(env.get("LEGION_WRAPPED_TEST", ""))
        if "--" in args and args[args.index("--") + 1:][:1] == ["bash"]:
            script, *args = args[args.index("--") + 2:]
        elif wrapped.startswith("//scripts:e2e/"):
            script = wrapped.replace("//scripts:", "scripts/")
        elif args and args[0].startswith("scripts/e2e/"):
            script, *args = args
        else:
            raise AssertionError(f"{target}: no entry script in {srcs} {args}")
        driver = location(env.get("LEGION_E2E_DRIVER", ""))
        package = driver[2:].partition(":")[0] if driver else ""
        entries[target] = (script, tuple(args), package)
    return entries


def script_selections(entrypoints, sources):
    found = set()
    for target, (script, args, package) in entrypoints.items():
        if not script:
            for member in args:
                assert member in entrypoints, f"{target}: suite member {member} is not a test"
                found.add(Selection(target, "", "", "", member))
            continue
        source = sources[script]
        if script.endswith("/parent-waits.sh"):
            matches = [(test, case) for part, case, test in MATRIX_ROW.findall(source) if (part,) == args]
            assert matches, f"{target}: parent waits has no case for {args}"
            template = re.search(r"""-test\.run '\^(Test\w+)\$'""", source)
            assert template, f"{target}: parent waits has no selected Go template"
            matches.append((template[1], args[0]))
        elif script.endswith("/composed-workflows.sh"):
            default = re.search(r"(?m)^cases=([-\w,]+)$", source)
            assert default, f"{target}: composed workflow has no default cases"
            cases = (args[args.index("--cases") + 1] if "--cases" in args else default[1]).split(",")
            assert "TestComposedWorkflowsLive" in LIVE_CALL.findall(source), target
            matches = [("TestComposedWorkflowsLive", case) for case in cases]
            if "upgrade" in cases:
                matches += [(name, "upgrade") for name in re.findall(r"TestTaskWorkflowImportContinues\w+Live", source)]
        elif package:
            matches = [(name, args[0] if args else "") for name in LIVE_CALL.findall(source)]
            assert matches, f"{target}: {script} invokes no live daemon test"
        else:
            matches = [("", " ".join(args))]
        for name, case in matches:
            found.add(Selection(target, script, package, name, case))
    return found


def candidate_selections(root):
    entries = expand_entrypoints(json.loads((root / "scripts/proof_selection_graph.json").read_text()))
    sources = {script: (root / script).read_text() for script, _, _ in entries.values() if script}
    return script_selections(entries, sources)


def protected_selections(root):
    source = (root / "scripts/proof-selection-predecessor.json").read_bytes()
    assert hashlib.sha256(source).hexdigest() == PREDECESSOR_DIGEST, "protected Bazel inventory has changed"
    data = json.loads(source)
    assert (data["merge"], data["predecessor"]) == (PROTECTED_MERGE, PROTECTED_PARENT)
    selections = {Selection(*row[:-1]): row[-1] for row in data["selections"]}
    assert len(selections) == len(data["selections"])
    assert set(data["entrypoints"]) == {selection.target for selection in selections}
    return selections


def replacement_selections(root):
    removals = {}
    for line in (root / "scripts/proof-selection-removals.tsv").read_text().splitlines():
        target, script, test, case, purpose, reason, replacement = line.split("\t")
        key = (target, script, test, case)
        assert key not in removals, f"duplicate proof disposition for {key}"
        assert purpose and reason and replacement, f"incomplete proof disposition for {key}"
        removals[key] = [] if replacement == "-" else [tuple(item.split("=", 1)) for item in replacement.split(",")]
    return removals


def required_selections(protected, removals):
    required = set()
    for selection in protected:
        key = (selection.target, selection.script, selection.test, selection.case)
        if key in removals:
            required.update(selection._replace(target=target, case=case) for target, case in removals[key])
        else:
            required.add(selection)
    return required


def go_definitions(root, packages):
    return {package: {name: str(path.relative_to(root))
                      for path in sorted((root / package).glob("*_test.go"))
                      for name in GO_TEST.findall(path.read_text())}
            for package in sorted(packages)}


def read_query(path):
    inventory = {}
    for node in ElementTree.parse(path).getroot().findall("rule"):
        if node.find('./string[@name="generator_function"][@value="live_proofs"]') is None:
            continue
        attrs = {"kind": node.attrib["class"]}
        for key in ("args", "srcs", "tests"):
            attrs[key] = [child.attrib["value"] for child in node.findall(f'./list[@name="{key}"]/*')]
        for key in ("service", "test"):
            entry = node.find(f'./label[@name="{key}"]')
            if entry is not None:
                attrs[key] = entry.attrib["value"]
        attrs["env"] = {pair[0].attrib["value"]: pair[1].attrib["value"]
                        for pair in node.findall('./dict[@name="env"]/pair')}
        inventory[node.attrib["name"]] = attrs
    return inventory


def capture_predecessor(root, query, merge, predecessor):
    entries = expand_entrypoints(read_query(query))
    sources = {script: (root / script).read_text() for script, _, _ in entries.values() if script}
    selections = script_selections(entries, sources)
    definitions = go_definitions(root, {selection.package for selection in selections if selection.package})
    entry_rows = [f"    {json.dumps(label)}: {json.dumps(value)}" for label, value in entries.items()]
    case_rows = ["    " + json.dumps([*s, definitions[s.package].get(s.test) if s.package else None])
                 for s in sorted(selections)]
    return "{\n" + f'  "merge": "{merge}",\n  "predecessor": "{predecessor}",\n' + (
        '  "entrypoints": {\n' + ",\n".join(entry_rows) + '\n  },\n'
        '  "selections": [\n' + ",\n".join(case_rows) + "\n  ]\n}\n"
    )
