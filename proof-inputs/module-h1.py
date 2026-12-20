#!/usr/bin/env python3
"""Verify a module copy with Go's dirhash.HashDir/Hash1 algorithm.

Usage: module-h1.py <directory> <module>@<version> <expected h1>
The summary is sorted by UTF-8 filename bytes, including the module@version prefix.
Each row is '<file sha256 hex>  <prefixed filename>\n'; h1 is the summary's SHA256,
base64 encoded. This matches golang.org/x/mod/sumdb/dirhash, not a zip-file hash.
Exit 2 on a mismatch or unreadable source; print both hashes and their equality.
"""

import base64
import hashlib
import os
import sys


def module_hash(directory, prefix):
    root = os.fsencode(directory)
    if not os.path.isdir(root):
        raise ValueError(f"not a directory: {directory}")
    files = []

    def walk_error(error):
        raise error

    for parent, directories, names in os.walk(root, onerror=walk_error):
        # filepath.Walk does not descend into symlinks, including directory symlinks.
        for name in directories[:]:
            if os.path.islink(os.path.join(parent, name)):
                directories.remove(name)
                names.append(name)
        for name in names:
            relative = os.path.relpath(os.path.join(parent, name), root)
            filename = os.fsencode(prefix).rstrip(b"/") + b"/" + relative
            if b"\n" in filename:
                raise ValueError("dirhash: filenames with newlines are not supported")
            files.append((filename, os.path.join(parent, name)))

    summary = hashlib.sha256()
    for filename, path in sorted(files):
        content = hashlib.sha256()
        with open(path, "rb") as source:
            while chunk := source.read(1024 * 1024):
                content.update(chunk)
        summary.update(content.hexdigest().encode("ascii") + b"  " + filename + b"\n")
    return "h1:" + base64.b64encode(summary.digest()).decode("ascii")


def main():
    if len(sys.argv) != 4:
        print(__doc__, file=sys.stderr)
        return 2
    try:
        actual = module_hash(sys.argv[1], sys.argv[2])
    except (OSError, ValueError) as error:
        print(f"module-h1: exit 2: {error}", file=sys.stderr)
        return 2
    expected = sys.argv[3]
    equal = actual == expected
    print(f"module-h1: copied: {actual}")
    print(f"module-h1: expected: {expected}")
    print(f"module-h1: equal: {str(equal).lower()}")
    return 0 if equal else 2


if __name__ == "__main__":
    sys.exit(main())
