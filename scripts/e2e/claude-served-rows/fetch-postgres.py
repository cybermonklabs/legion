#!/usr/bin/env python3
"""Fetches PostgreSQL 16's server and pgbouncer, as the PGDG packages of this Debian or Ubuntu
release, into a directory, with no root: each .deb is unpacked with dpkg-deb -x. A dependency the
system has not installed is fetched too, from the PGDG archive or from the release's own, one level
deep. Prints each package and version it unpacked, one per line.

usage: fetch-postgres.py <dir>
"""
import gzip
import lzma
import pathlib
import subprocess
import sys
import urllib.error
import urllib.request

PGDG = "https://apt.postgresql.org/pub/repos/apt"
ARCHIVES = {
    "debian": ("https://deb.debian.org/debian", ["main"]),
    "ubuntu": ("http://archive.ubuntu.com/ubuntu", ["main", "universe"]),
}
WANTED = ["postgresql-16", "pgbouncer"]


def release() -> tuple[str, str]:
    fields = dict(
        line.split("=", 1) for line in pathlib.Path("/etc/os-release").read_text().splitlines() if "=" in line
    )
    distro, codename = fields.get("ID", "").strip('"'), fields.get("VERSION_CODENAME", "").strip('"')
    if distro not in ARCHIVES or not codename:
        raise SystemExit(f"fetch-postgres: /etc/os-release names {distro!r} {codename!r}, not a Debian or Ubuntu release")
    return distro, codename


def index(url: str) -> dict[str, dict[str, str]]:
    """The Packages index at url: each package's newest stanza, by name."""
    try:
        with urllib.request.urlopen(url, timeout=60) as answer:
            data = answer.read()
    except urllib.error.HTTPError as error:
        raise SystemExit(f"fetch-postgres: {url}: {error}")
    text = (gzip.decompress(data) if url.endswith(".gz") else lzma.decompress(data)).decode()
    packages: dict[str, dict[str, str]] = {}
    for stanza in text.split("\n\n"):
        fields: dict[str, str] = {}
        key = ""
        for line in stanza.splitlines():
            if line.startswith(" ") and key:
                fields[key] += "\n" + line
            elif ":" in line:
                key, value = line.split(":", 1)
                fields[key] = value.strip()
        name = fields.get("Package")
        if name and (name not in packages or newer(fields["Version"], packages[name]["Version"])):
            packages[name] = fields
    return packages


def newer(a: str, b: str) -> bool:
    return subprocess.run(["dpkg", "--compare-versions", a, "gt", b]).returncode == 0


def installed(name: str) -> bool:
    answer = subprocess.run(
        ["dpkg-query", "-W", "-f=${db:Status-Status}", name], capture_output=True, text=True
    )
    return answer.returncode == 0 and answer.stdout == "installed"


def unpack(base: str, fields: dict[str, str], out: pathlib.Path) -> None:
    deb = out / "debs" / pathlib.Path(fields["Filename"]).name
    deb.parent.mkdir(parents=True, exist_ok=True)
    urllib.request.urlretrieve(f"{base}/{fields['Filename']}", deb)
    subprocess.run(["dpkg-deb", "-x", str(deb), str(out / "root")], check=True)
    print(fields["Package"], fields["Version"], flush=True)


def main() -> None:
    if len(sys.argv) != 2:
        raise SystemExit("usage: fetch-postgres.py <dir>")
    out = pathlib.Path(sys.argv[1])
    distro, codename = release()
    pgdg = index(f"{PGDG}/dists/{codename}-pgdg/main/binary-amd64/Packages.gz")
    archive, components = ARCHIVES[distro]
    own: dict[str, dict[str, str]] = {}
    for component in components:
        own.update(index(f"{archive}/dists/{codename}/{component}/binary-amd64/Packages.xz"))
    done: set[str] = set()
    for name in WANTED:
        fields = pgdg[name]
        unpack(PGDG, fields, out)
        done.add(name)
        for alternatives in fields.get("Depends", "").split(","):
            dependency = alternatives.split("|")[0].split("(")[0].split(":")[0].strip()
            if not dependency or dependency in done or installed(dependency):
                continue
            done.add(dependency)
            if dependency in pgdg:
                unpack(PGDG, pgdg[dependency], out)
            elif dependency in own:
                unpack(archive, own[dependency], out)


main()
