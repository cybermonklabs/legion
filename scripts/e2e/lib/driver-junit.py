import sys
import tempfile
from pathlib import Path
from xml.etree import ElementTree as ET


def publish(directory, output, status):
    ledger = directory / "cases.txt"
    if not ledger.exists() and status:
        return status
    try:
        names = ledger.read_text(encoding="utf-8").splitlines()
        if not names or len(names) != len(set(names)):
            raise ValueError("expected at least one case and no duplicate case names")
    except (OSError, ValueError) as error:
        print(f"driver report: {error}", file=sys.stderr)
        return status or 1

    result = ET.Element("testsuites")
    incomplete = False
    for name in names:
        try:
            root = ET.parse(directory / f"{name}.xml").getroot()
            suites = root.findall("testsuite")
            cases = [case.get("name", "") for suite in suites for case in suite.iter("testcase")]
            if (
                root.tag != "testsuites"
                or name not in cases
                or len(cases) != len(set(cases))
                or any(case != name and not case.startswith(name + "/") for case in cases)
            ):
                raise ValueError("expected the named case and only its subtests")
            result.extend(suites)
        except (OSError, ValueError, LookupError, ET.ParseError) as error:
            print(f"driver report for {name}: {error}", file=sys.stderr)
            incomplete = True
    listed = {f"{name}.xml" for name in names}
    for stray in sorted(path.name for path in directory.glob("*.xml") if path.name not in listed):
        print(f"driver report: {stray} is the report of a run that cases.txt does not name", file=sys.stderr)
        incomplete = True
    if incomplete and not status:
        return 1
    if len(result):
        try:
            with tempfile.TemporaryDirectory(dir=output.parent) as work:
                temporary = Path(work) / "test.xml"
                ET.ElementTree(result).write(temporary, encoding="utf-8", xml_declaration=True)
                temporary.replace(output)
        except OSError as error:
            print(f"driver report: {error}", file=sys.stderr)
            return status or 1
    return status


if __name__ == "__main__":
    reports, report, case_status = sys.argv[1:]
    sys.exit(publish(Path(reports), Path(report), int(case_status)))
