"""The test distinct_counted_test runs from distinct_counted_test_binary: the count of the steps
of adding values. BUILD.bazel loads COUNTED for that part's -test.run and distinct_test's skip, and
a native leg that ran this package would leave it out (.github/scripts/go_legs.py --counted), since
a plain go test of it in a CI job fails (internal/countedtest)."""

COUNTED = ["TestAddingCostsAConstantNumberOfStepsAValue"]
