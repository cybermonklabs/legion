#!/usr/bin/env python3
import subprocess
import sys


def main(argv: list) -> int:
    name, command = argv[0], argv[1:]
    report = f"reports/{name}.xml"
    return subprocess.Popen([*command, "--reporter=junit", f"--reporter-outfile={report}"]).wait()


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
