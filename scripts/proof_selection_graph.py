import json
import re
from typing import NamedTuple
from xml.etree import ElementTree

LIVE_CALL = re.compile(r'''(?m)^\s*live_daemon_proof\s+(?:'[^']*'|"[^"]*")\s+\S+\s+(Test\w+)\b''')
MATRIX_ROW = re.compile(r"(?m)^\s*'([^|']+)\|([^|']+)\|[^|']+\|[^|']+\|(Test\w+)(?:\|[^']+)?'$")
LOCATION = re.compile(r"\$\((?:r?locationpath|rootpath) ([^\s)]+)\)")
GO_TEST = re.compile(r"(?m)^func (Test\w+)\(t \*testing\.T\)")
OWNER_PARTS = re.compile(r'(?m)^var ownerStepsClientParts = \[\]string\{([^}]+)\}')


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
        elif script.endswith("/composed-workflows.sh"):
            matches = [("TestComposedWorkflowsLive", "readers")]
            assert "TestComposedWorkflowsLive" in LIVE_CALL.findall(source), target
            if "--cases" in args and "upgrade" in args[args.index("--cases") + 1].split(","):
                matches += [(name, "upgrade") for name in re.findall(r"TestTaskWorkflowImportContinues\w+Live", source)]
        elif package:
            matches = [(name, args[0] if args else "") for name in LIVE_CALL.findall(source)]
            assert matches, f"{target}: {script} invokes no live daemon test"
        else:
            matches = [("", " ".join(args))]
        for name, case in matches:
            found.add(Selection(target, script, package, name, case))
    return found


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
    return json.dumps({
        "merge": merge,
        "predecessor": predecessor,
        "entrypoints": entries,
        "selections": [[*s, definitions[s.package].get(s.test) if s.package else None]
                       for s in sorted(selections)],
    }, indent=2) + "\n"
