import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from xml.etree import ElementTree as ET


class DriverReportTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.work = Path(work.name)
        self.output = self.work / "test.xml"
        self.reports = self.work / "cases"
        self.reports.mkdir()
        self.ledger = self.reports / "cases.txt"

    def record(self, name, outcome=None, subcase=None, time="0.1"):
        with self.ledger.open("a", encoding="utf-8") as stream:
            stream.write(name + "\n")
        root = ET.Element("testsuites")
        suite = ET.SubElement(root, "testsuite", name=f"daemon.{name}", tests="2" if subcase else "1", time=time)
        case = ET.SubElement(suite, "testcase", name=name, classname="daemon", time="0.1")
        if outcome:
            ET.SubElement(case, outcome, message="fixture outcome")
        if subcase:
            ET.SubElement(suite, "testcase", name=f"{name}/{subcase}", classname="daemon", time="0.05")
        ET.ElementTree(root).write(self.reports / f"{name}.xml")

    def publish(self, status=0):
        helper = Path(__file__).with_name("driver-junit.py")
        return subprocess.run(
            [sys.executable, "-B", str(helper), str(self.reports), str(self.output), str(status)],
            capture_output=True,
            check=False,
        )

    def test_publishes_each_run_as_its_own_suite_in_run_order(self):
        self.record("TestZebra", time="41.5")
        self.record("TestAnt", time="12.25")
        result = self.publish()
        self.assertEqual(result.returncode, 0, result.stderr)
        root = ET.parse(self.output).getroot()
        self.assertEqual(root.tag, "testsuites")
        suites = [
            (suite.get("name"), suite.get("time"), [case.get("name") for case in suite.iter("testcase")])
            for suite in root.findall("testsuite")
        ]
        self.assertEqual(suites, [("daemon.TestZebra", "41.5", ["TestZebra"]), ("daemon.TestAnt", "12.25", ["TestAnt"])])

    def test_keeps_native_subcase_names(self):
        self.record("TestParent", subcase="child")
        result = self.publish()
        self.assertEqual(result.returncode, 0, result.stderr)
        cases = list(ET.parse(self.output).iter("testcase"))
        self.assertEqual([case.get("name") for case in cases], ["TestParent", "TestParent/child"])

    def test_does_not_publish_an_apparently_successful_partial_report(self):
        self.record("TestZebra")
        self.record("TestAnt")
        (self.reports / "TestZebra.xml").unlink()
        result = self.publish()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"TestZebra", result.stderr)
        self.assertFalse(self.output.exists())

    def test_refuses_an_empty_case_list(self):
        self.ledger.touch()
        result = self.publish()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn(b"expected at least one case", result.stderr)
        self.assertFalse(self.output.exists())

    def test_refuses_a_fragment_with_the_wrong_case(self):
        self.record("TestZebra")
        self.record("TestAnt")
        (self.reports / "TestZebra.xml").write_bytes((self.reports / "TestAnt.xml").read_bytes())
        result = self.publish()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"TestZebra", result.stderr)
        self.assertFalse(self.output.exists())

    def test_refuses_a_report_that_cases_txt_does_not_name(self):
        self.record("TestZebra")
        (self.reports / "unnamed-run.xml").write_bytes((self.reports / "TestZebra.xml").read_bytes())
        result = self.publish()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn(b"unnamed-run.xml", result.stderr)
        self.assertFalse(self.output.exists())

    def test_refuses_a_report_that_could_hide_a_case_time(self):
        def nest(root):
            suite = root.find("testsuite")
            case = suite.find("testcase")
            suite.remove(case)
            ET.SubElement(suite, "cases").append(case)

        def split(root):
            ET.SubElement(root, "testsuite", name="daemon.TestZebra", time="0.1")

        def understate(root):
            root.find("testsuite").set("time", "0.05")

        for shape in (nest, split, understate):
            with self.subTest(shape.__name__):
                self.ledger.unlink(missing_ok=True)
                self.record("TestZebra")
                tree = ET.parse(self.reports / "TestZebra.xml")
                shape(tree.getroot())
                tree.write(self.reports / "TestZebra.xml")
                result = self.publish()
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn(b"TestZebra", result.stderr)
                self.assertFalse(self.output.exists())

    def test_preserves_a_failed_process_and_native_failure_and_skip(self):
        child = subprocess.run([sys.executable, "-c", "raise SystemExit(37)"], check=False)
        self.assertEqual(child.returncode, 37)
        self.record("TestEarlier", "skipped")
        self.record("TestFailed", "failure")
        result = self.publish(child.returncode)
        self.assertEqual(result.returncode, child.returncode, result.stderr)
        cases = list(ET.parse(self.output).iter("testcase"))
        self.assertEqual([case.get("name") for case in cases], ["TestEarlier", "TestFailed"])
        self.assertIsNotNone(cases[0].find("skipped"))
        self.assertIsNotNone(cases[1].find("failure"))

    def test_keeps_a_failed_run_failed_when_every_report_passed(self):
        self.record("TestEarlier")
        self.record("TestLater")
        result = self.publish(37)
        self.assertEqual(result.returncode, 37, result.stderr)
        cases = list(ET.parse(self.output).iter("testcase"))
        self.assertEqual([case.get("name") for case in cases], ["TestEarlier", "TestLater"])
        self.assertFalse([outcome for case in cases for outcome in case if outcome.tag in ("failure", "error")])

    def test_keeps_the_original_failure_when_the_last_child_left_no_xml(self):
        self.record("TestEarlier")
        with self.ledger.open("a", encoding="utf-8") as stream:
            stream.write("TestInterrupted\n")
        result = self.publish(37)
        self.assertEqual(result.returncode, 37, result.stderr)
        self.assertIn(b"TestInterrupted", result.stderr)
        self.assertEqual([case.get("name") for case in ET.parse(self.output).iter("testcase")], ["TestEarlier"])

    def test_keeps_valid_reports_when_a_failed_child_left_unreadable_xml(self):
        self.record("TestEarlier")
        self.record("TestUnreadable")
        (self.reports / "TestUnreadable.xml").write_bytes(
            b'<?xml version="1.0" encoding="unknown-encoding"?><testsuites/>'
        )
        result = self.publish(37)
        self.assertEqual(result.returncode, 37, result.stderr)
        self.assertIn(b"TestUnreadable", result.stderr)
        self.assertEqual([case.get("name") for case in ET.parse(self.output).iter("testcase")], ["TestEarlier"])
