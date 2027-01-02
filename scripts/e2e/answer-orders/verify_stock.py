"""Checks the stock Oh My Pi engine pair of INFRA-204 (writer commit 60b21e0b) without running it.

usage: python3 -I verify_stock.py ARCHIVE --installed-dir DIR

ARCHIVE is the sealed archive of the pair; DIR holds the legion and legiond that the run installs.
Exit 0 only when the archive's size, format and SHA-256 and both executables' SHA-256 match.
"""
import argparse
from hashlib import file_digest
from pathlib import Path
import stat

ARCHIVE = '3a357af427a08fe820e3660d4a83749e0853de5bc08c9e08b9ac0306c710051a'
ARCHIVE_BYTES = 132863570
BINARIES = {
    'legion': '0a57b2581a59fc0b262e68b01a31ce4f66bd6b357fbd87510030c14cd6a79d26',
    'legiond': '6fc7bf87b40dd97202cc1c1139b2f9797b0f0d6af41052f78c6dd6bf64f6261f',
}


def sha256(path):
    with path.open('rb') as f:
        return file_digest(f, 'sha256').hexdigest()


def main():
    parser = argparse.ArgumentParser(description='Check the exact stock pair without extracting or running it.')
    parser.add_argument('archive', type=Path)
    parser.add_argument('--installed-dir', type=Path, required=True)
    args = parser.parse_args()
    if not args.archive.is_file():
        raise SystemExit('UNKNOWN: sealed stock artifact is unavailable')
    if args.archive.stat().st_size != ARCHIVE_BYTES:
        raise SystemExit('FAIL: stock artifact size differs from the pinned generation')
    with args.archive.open('rb') as f:
        if f.read(3) != b'\x1f\x8b\x08':
            raise SystemExit('FAIL: stock artifact is not the pinned gzip format')
    if sha256(args.archive) != ARCHIVE:
        raise SystemExit('FAIL: stock artifact SHA-256 differs from the pinned generation')
    print(f'{ARCHIVE} archive')
    for name, digest in BINARIES.items():
        path = args.installed_dir / name
        try:
            mode = path.lstat().st_mode
        except FileNotFoundError:
            raise SystemExit(f'UNKNOWN: the staged stock executable is missing: {name}') from None
        if not stat.S_ISREG(mode) or mode & 0o111 == 0 or sha256(path) != digest:
            raise SystemExit(f'FAIL: installed stock binary has a different type, mode or digest: {name}')
        print(f'{digest} staged file {name}')


if __name__ == '__main__':
    main()
