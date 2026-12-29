"""A loading check of which bun_test targets of a package run its test files."""

def _own_path(label):
    repository, separator, rest = str(label).partition("//")
    if not separator:
        return repository[1:] if repository.startswith(":") else repository
    if repository.lstrip("@"):
        return None
    package, colon, name = rest.partition(":")
    if not colon:
        name = package.rpartition("/")[2]
    return name if package == native.package_name() else None

def each_in_one_bun_test(files):
    """Fails the package's loading unless each file is a test file of exactly one bun_test.

    Call it after the package's last bun_test. A bun_test without services is a rule tagged
    bun-case-cap whose data holds the target's srcs and whose args end with `--` and its Bun
    command. A rule holds a file only where its data names that file of this package and its Bun
    command names the file's path.

    Args:
      files: the package-relative paths of the test files to check.
    """
    holders = {path: [] for path in files}
    for name, rule in native.existing_rules().items():
        if "bun-case-cap" not in rule.get("tags", []):
            continue
        args = list(rule.get("args", []))
        command = args[args.index("--") + 1:] if "--" in args else []
        for label in rule.get("data", []):
            path = _own_path(label)
            if path in holders and path in command and name not in holders[path]:
                holders[path].append(name)
    for path in files:
        if len(holders[path]) != 1:
            fail("%s is a test file of %d bun_test targets (%s), not of exactly one" % (
                path,
                len(holders[path]),
                ", ".join(holders[path]) or "none",
            ))
