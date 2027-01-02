import os
import unittest
from pathlib import Path
from xml.etree import ElementTree


class ProofSelectionResult(unittest.TextTestResult):
    def startTest(self, test):
        super().startTest(test)
        self.cases[test] = ElementTree.SubElement(self.suite, "testcase", name=test.id())

    def addFailure(self, test, err):
        super().addFailure(test, err)
        failure = ElementTree.SubElement(self.cases[test], "failure", type="AssertionError")
        failure.text = self.failures[-1][1]

    def addError(self, test, err):
        super().addError(test, err)
        error = ElementTree.SubElement(self.cases[test], "error")
        error.text = self.errors[-1][1]

    def addSkip(self, test, reason):
        super().addSkip(test, reason)
        ElementTree.SubElement(self.cases[test], "skipped", message=reason)

    def startTestRun(self):
        self.suite = ElementTree.Element("testsuite")
        self.cases = {}

    def stopTestRun(self):
        if output := os.environ.get("XML_OUTPUT_FILE"):
            for key, count in [("tests", self.testsRun), ("failures", len(self.failures)),
                               ("errors", len(self.errors)), ("skipped", len(self.skipped))]:
                self.suite.set(key, str(count))
            ElementTree.ElementTree(self.suite).write(Path(output), encoding="unicode")
