"""The test specform_counted_test runs from specform_counted_test_binary: the work table, which
counts each judgment. BUILD.bazel loads COUNTED for that part's -test.run and specform_test's skip,
and each native leg that runs this package leaves it out (.github/scripts/go_legs.py --counted),
since a plain go test of it in a CI job fails (internal/countedtest)."""

COUNTED = ["TestTheWorkOfAJudgmentGrowsInProportionToItsText"]
