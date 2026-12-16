"""The test docs_counted_test runs from docs_counted_test_binary: BlockPath's visits, which
block_path_visits_test.go counts. BUILD.bazel loads COUNTED for that part's -test.run and
docs_test's skip, and each native leg that runs this package leaves it out
(.github/scripts/go_legs.py --counted), since a plain go test of it in a CI job fails
(internal/countedtest)."""

COUNTED = ["TestBlockPathVisitsInProportionToItsPath"]
