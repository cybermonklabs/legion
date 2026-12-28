"""A loading check of which bun_test targets of a package run its test files."""

def each_in_one_bun_test(files):
    """Fails the package's loading unless each file is a test file of exactly one bun_test.

    Call it after the package's last bun_test. A bun_test's runner rule takes the target's srcs into
    its data, and the package's data globs leave out test files, so a test file in a runner rule's
    data is a test file that target runs.

    Args:
      files: the package-relative paths of the test files to check.
    """
    holders = {path: [] for path in files}
    for name, rule in native.existing_rules().items():
        if "bun-case-cap" not in rule.get("tags", []):
            continue
        for label in rule.get("data", []):
            path = str(label).rpartition(":")[2]
            if path in holders and name not in holders[path]:
                holders[path].append(name)
    for path in files:
        if len(holders[path]) != 1:
            fail("%s is a test file of %d bun_test targets (%s), not of exactly one" % (
                path,
                len(holders[path]),
                ", ".join(holders[path]) or "none",
            ))
