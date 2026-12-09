r"""Tests of outage-credit-evidence.py, the validator of the outage-credit change's two deployment
checks, over the redacted real captures of testdata/outage-credit (manifest.json names each one's
source and command).

Run from this directory with `python3 -B -m unittest -v outage_credit_evidence_test`. The real
positives and negatives are the fixture files as they are. Every corrupted input is derived here, at
run time, from one of them by changing the fields its comment names, and is written to a temporary
directory; none is a real observed failure. The tests call `evaluate` with a `contains` built from
ANCESTRY, so they need no git history; one test holds the git-backed `contains` to a repository it
makes, and one runs the command line.
"""

import sys

sys.dont_write_bytecode = True

import copy  # noqa: E402
import hashlib  # noqa: E402
import importlib.util  # noqa: E402
import json  # noqa: E402
import os  # noqa: E402
import pathlib  # noqa: E402
import re  # noqa: E402
import subprocess  # noqa: E402
import tempfile  # noqa: E402
import unittest  # noqa: E402
from unittest import mock  # noqa: E402

HERE = pathlib.Path(__file__).absolute().parent
SCRIPT = HERE / "outage-credit-evidence.py"
FIXTURES = HERE / "testdata" / "outage-credit"

_spec = importlib.util.spec_from_file_location("outage_credit_evidence", SCRIPT)
ev = importlib.util.module_from_spec(_spec)
sys.modules[_spec.name] = ev
_spec.loader.exec_module(ev)

# The renewals merge and the writer merge do not exist yet. Two real commits of main stand in for
# them, and no test takes either for the real merge. RENEWALS built af42decce64e: the serving build
# fcd2cac3e4aa (commit 60bb598a) and the applied pin's <old> fb24ba04d659 (commit fd8c8bfd) contain
# it, and cbb33a198db7 (commit 5f38fc74) does not, so these tests take that one for a pre-reader build.
# WRITER built the serving build fcd2cac3e4aa, which only the newest pin move 6ec761ca
# (fb24ba04d659 -> fcd2cac3e4aa) brings in.
RENEWALS = "0fb9ad305da072b310c2d6045783fb47d449bc6e"
WRITER = "60bb598af71ecac915c7eefcfc01cb997814a031"
# The interval of monitoring-gauge.json's capture (manifest.json, "interval").
FROM, TO = "2026-12-09T12:11:19Z", "2026-12-09T13:11:19Z"

# Digests of serving.json's derivations, and the commit each was built from.
SERVING_DIGEST = "sha256:fcd2cac3e4aa7f6e8c5accd95fa51082c61cef2f37f8293d17d05ba3d9237fda"  # 60bb598a
ROLLBACK_DIGEST = "sha256:fb24ba04d659acfbd23aca2ab568459847cd4b98a8270923630adbf0c990ed06"  # fd8c8bfd
PRE_READER_DIGEST = "sha256:cbb33a198db7221c13600087df6ba25f19dc18469f209b53e3e3abe0a0b47e2c"  # 5f38fc74
RENEWALS_DIGEST = "sha256:af42decce64e2ef6e2b7b8166071acaeea206a21161a827ba521993e10f4627e"  # 0fb9ad30
ROLLBACK_COMMIT = "fd8c8bfd437d84ffbee3ac6e44570b016a70283a"
PRE_READER_COMMIT = "5f38fc74b966fd82f7a4f125c4661574a24e112e"
NEWEST_PIN = "6ec761ca9c87a033dedbc4f412053bc4c62f2e6f"
MANUAL_PIN = "b918d9db698043155f8e8d191442abd8cd810775"  # a real manual pin commit: no pin line
IMAGE = "ghcr.io/cybermonklabs/legion/envoy@"
P1, P3 = "envoy-broker-rs105-p1", "envoy-broker-rs105-p3"

# The real exit status of `git merge-base --is-ancestor <ancestor> <commit>` in cybermonklabs/legion,
# recorded on 2026-12-09 (0 is True, 1 is False), for the commit of every legion.serving.derivation.v1
# record in serving.json. A pair it lacks raises, so no test passes on an unrecorded fact.
ANCESTRY = {
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "08971c64c94f37d10c6c4053c0f9ea267b6a97be"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "0fb9ad305da072b310c2d6045783fb47d449bc6e"): True,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "15338e75e3e5dee1651afd5ec71230d1c4cfdf86"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "1b58b7cd9501fd533f4d980c8782fcc9b9dcd4fc"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "24c187a8f3eab582f6855fa58e1ee995647621e4"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "24eb56c3c3caf36b94ec5cf2d321041dab79f844"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "27e1d7d46385609815ad105be1fdf5466c481393"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "2dcdc1fc374ac81ef626755519de2fc1f4b8cfa2"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "35db2afbad6874beda6963201773952b829a2388"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "36267ca7f326fe9dc622d65c27a76e24c028df27"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "3d9a3043ccdfc53e18045d2f9125700543eec8de"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "47be549dbca29c29a7ba9eb332f66d2cc13ab8e7"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "5106334ce2ec4e9d770f17423d9f5e7df163e91b"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "5f38fc74b966fd82f7a4f125c4661574a24e112e"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "600918f74c58ded2a1a087812bc1ab1ac8c289af"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "60bb598af71ecac915c7eefcfc01cb997814a031"): True,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "70638e9970c3a7ec87cdc699c65612caf5e235a4"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "79c6d8f537af8555d573b16036fe401ca54e60f5"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "7db24532eaa3c8c4a61b0e116f3ee6e60ffbc83f"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "81484dd2e0cbba957818c0276a6c3daf40c2f7ed"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "90ad50882409448363e47ad2dabbdcff7c44044c"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "ad514705991b18e8d0997ff5c80fca92e62a7c39"): True,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "c299318fe067012204ab692432cdbfc746821320"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "db2f36fd8acbf81b5112d80292758999eb50855d"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "e778a6d640bb7b1ff6e86b11a97b876d9f27e7b1"): False,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "f6e969538d9747d457ad3cf40e39593b7e7e07c6"): True,
    ("0fb9ad305da072b310c2d6045783fb47d449bc6e", "fd8c8bfd437d84ffbee3ac6e44570b016a70283a"): True,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "08971c64c94f37d10c6c4053c0f9ea267b6a97be"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "0fb9ad305da072b310c2d6045783fb47d449bc6e"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "15338e75e3e5dee1651afd5ec71230d1c4cfdf86"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "1b58b7cd9501fd533f4d980c8782fcc9b9dcd4fc"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "24c187a8f3eab582f6855fa58e1ee995647621e4"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "24eb56c3c3caf36b94ec5cf2d321041dab79f844"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "27e1d7d46385609815ad105be1fdf5466c481393"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "2dcdc1fc374ac81ef626755519de2fc1f4b8cfa2"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "35db2afbad6874beda6963201773952b829a2388"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "36267ca7f326fe9dc622d65c27a76e24c028df27"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "3d9a3043ccdfc53e18045d2f9125700543eec8de"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "47be549dbca29c29a7ba9eb332f66d2cc13ab8e7"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "5106334ce2ec4e9d770f17423d9f5e7df163e91b"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "5f38fc74b966fd82f7a4f125c4661574a24e112e"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "600918f74c58ded2a1a087812bc1ab1ac8c289af"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "60bb598af71ecac915c7eefcfc01cb997814a031"): True,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "70638e9970c3a7ec87cdc699c65612caf5e235a4"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "79c6d8f537af8555d573b16036fe401ca54e60f5"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "7db24532eaa3c8c4a61b0e116f3ee6e60ffbc83f"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "81484dd2e0cbba957818c0276a6c3daf40c2f7ed"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "90ad50882409448363e47ad2dabbdcff7c44044c"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "ad514705991b18e8d0997ff5c80fca92e62a7c39"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "c299318fe067012204ab692432cdbfc746821320"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "db2f36fd8acbf81b5112d80292758999eb50855d"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "e778a6d640bb7b1ff6e86b11a97b876d9f27e7b1"): False,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "f6e969538d9747d457ad3cf40e39593b7e7e07c6"): True,
    ("60bb598af71ecac915c7eefcfc01cb997814a031", "fd8c8bfd437d84ffbee3ac6e44570b016a70283a"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "08971c64c94f37d10c6c4053c0f9ea267b6a97be"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "0fb9ad305da072b310c2d6045783fb47d449bc6e"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "15338e75e3e5dee1651afd5ec71230d1c4cfdf86"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "1b58b7cd9501fd533f4d980c8782fcc9b9dcd4fc"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "24c187a8f3eab582f6855fa58e1ee995647621e4"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "24eb56c3c3caf36b94ec5cf2d321041dab79f844"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "27e1d7d46385609815ad105be1fdf5466c481393"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "2dcdc1fc374ac81ef626755519de2fc1f4b8cfa2"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "35db2afbad6874beda6963201773952b829a2388"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "36267ca7f326fe9dc622d65c27a76e24c028df27"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "3d9a3043ccdfc53e18045d2f9125700543eec8de"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "47be549dbca29c29a7ba9eb332f66d2cc13ab8e7"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "5106334ce2ec4e9d770f17423d9f5e7df163e91b"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "5f38fc74b966fd82f7a4f125c4661574a24e112e"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "600918f74c58ded2a1a087812bc1ab1ac8c289af"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "60bb598af71ecac915c7eefcfc01cb997814a031"): True,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "70638e9970c3a7ec87cdc699c65612caf5e235a4"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "79c6d8f537af8555d573b16036fe401ca54e60f5"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "7db24532eaa3c8c4a61b0e116f3ee6e60ffbc83f"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "81484dd2e0cbba957818c0276a6c3daf40c2f7ed"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "90ad50882409448363e47ad2dabbdcff7c44044c"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "ad514705991b18e8d0997ff5c80fca92e62a7c39"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "c299318fe067012204ab692432cdbfc746821320"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "db2f36fd8acbf81b5112d80292758999eb50855d"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "e778a6d640bb7b1ff6e86b11a97b876d9f27e7b1"): False,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "f6e969538d9747d457ad3cf40e39593b7e7e07c6"): True,
    ("fd8c8bfd437d84ffbee3ac6e44570b016a70283a", "fd8c8bfd437d84ffbee3ac6e44570b016a70283a"): True,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "08971c64c94f37d10c6c4053c0f9ea267b6a97be"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "0fb9ad305da072b310c2d6045783fb47d449bc6e"): True,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "15338e75e3e5dee1651afd5ec71230d1c4cfdf86"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "1b58b7cd9501fd533f4d980c8782fcc9b9dcd4fc"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "24c187a8f3eab582f6855fa58e1ee995647621e4"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "24eb56c3c3caf36b94ec5cf2d321041dab79f844"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "27e1d7d46385609815ad105be1fdf5466c481393"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "2dcdc1fc374ac81ef626755519de2fc1f4b8cfa2"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "35db2afbad6874beda6963201773952b829a2388"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "36267ca7f326fe9dc622d65c27a76e24c028df27"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "3d9a3043ccdfc53e18045d2f9125700543eec8de"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "47be549dbca29c29a7ba9eb332f66d2cc13ab8e7"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "5106334ce2ec4e9d770f17423d9f5e7df163e91b"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "5f38fc74b966fd82f7a4f125c4661574a24e112e"): True,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "600918f74c58ded2a1a087812bc1ab1ac8c289af"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "60bb598af71ecac915c7eefcfc01cb997814a031"): True,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "70638e9970c3a7ec87cdc699c65612caf5e235a4"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "79c6d8f537af8555d573b16036fe401ca54e60f5"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "7db24532eaa3c8c4a61b0e116f3ee6e60ffbc83f"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "81484dd2e0cbba957818c0276a6c3daf40c2f7ed"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "90ad50882409448363e47ad2dabbdcff7c44044c"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "ad514705991b18e8d0997ff5c80fca92e62a7c39"): True,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "c299318fe067012204ab692432cdbfc746821320"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "db2f36fd8acbf81b5112d80292758999eb50855d"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "e778a6d640bb7b1ff6e86b11a97b876d9f27e7b1"): False,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "f6e969538d9747d457ad3cf40e39593b7e7e07c6"): True,
    ("5f38fc74b966fd82f7a4f125c4661574a24e112e", "fd8c8bfd437d84ffbee3ac6e44570b016a70283a"): True,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "08971c64c94f37d10c6c4053c0f9ea267b6a97be"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "0fb9ad305da072b310c2d6045783fb47d449bc6e"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "15338e75e3e5dee1651afd5ec71230d1c4cfdf86"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "1b58b7cd9501fd533f4d980c8782fcc9b9dcd4fc"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "24c187a8f3eab582f6855fa58e1ee995647621e4"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "24eb56c3c3caf36b94ec5cf2d321041dab79f844"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "27e1d7d46385609815ad105be1fdf5466c481393"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "2dcdc1fc374ac81ef626755519de2fc1f4b8cfa2"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "35db2afbad6874beda6963201773952b829a2388"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "36267ca7f326fe9dc622d65c27a76e24c028df27"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "3d9a3043ccdfc53e18045d2f9125700543eec8de"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "47be549dbca29c29a7ba9eb332f66d2cc13ab8e7"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "5106334ce2ec4e9d770f17423d9f5e7df163e91b"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "5f38fc74b966fd82f7a4f125c4661574a24e112e"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "600918f74c58ded2a1a087812bc1ab1ac8c289af"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "60bb598af71ecac915c7eefcfc01cb997814a031"): True,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "70638e9970c3a7ec87cdc699c65612caf5e235a4"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "79c6d8f537af8555d573b16036fe401ca54e60f5"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "7db24532eaa3c8c4a61b0e116f3ee6e60ffbc83f"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "81484dd2e0cbba957818c0276a6c3daf40c2f7ed"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "90ad50882409448363e47ad2dabbdcff7c44044c"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "ad514705991b18e8d0997ff5c80fca92e62a7c39"): True,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "c299318fe067012204ab692432cdbfc746821320"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "db2f36fd8acbf81b5112d80292758999eb50855d"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "e778a6d640bb7b1ff6e86b11a97b876d9f27e7b1"): False,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "f6e969538d9747d457ad3cf40e39593b7e7e07c6"): True,
    ("ad514705991b18e8d0997ff5c80fca92e62a7c39", "fd8c8bfd437d84ffbee3ac6e44570b016a70283a"): True,
}


def recorded(ancestor, commit):
    """contains() from ANCESTRY. A pair it does not record is an AssertionError, which the
    evaluation never catches, so a test cannot pass on an answer nobody recorded."""
    if (ancestor, commit) not in ANCESTRY:
        raise AssertionError(f"ANCESTRY records no answer for {ancestor} in {commit}")
    return ANCESTRY[(ancestor, commit)]


REAL = {"serving": "serving.json", "wiring": "wiring.json", "roll": "roll-complete.txt",
        "pulumi_prod": "broker-Pulumi.prod.yaml", "pin_commits": "broker-pin-commits.json",
        "broker_readme": "broker-README-no-outage-floor.md"}
DEPLOYMENT = ("all_digests", "empty_terminating_set", "same_roll", "all_homes", "writer_source",
              "selected_rollback", "pin_commits_match", "floor")
SERIES_PREDICATES = ("interval", "all_processes", "scrape_coverage", "one_recorder", "write_counts",
                     "ordered_gap", "writer_cap")

# The ten beat series of a process (spec R1): six rows series, by table and operation, and four more.
ROWS = "broker_outage_beat_rows"
START = "broker_outage_beat_start_timestamp_seconds"
END = "broker_outage_beat_end_timestamp_seconds"
LEASE = "broker_outage_beat_lease_seconds"
OBSERVED = "broker_outage_beat_observed"
BEAT_SERIES = [(ROWS, {"table": table, "operation": operation})
               for table in ("broker_outages", "enrollments") for operation in ("insert", "update", "delete")]
BEAT_SERIES += [(START, {}), (END, {}), (LEASE, {}), (OBSERVED, {})]
# The start and end of the gap a scenario records, in seconds since the epoch.
GAP_START, GAP_END = 1796817000.0, 1796817090.0

BROKER_PIN_LINE = re.compile(r"(- broker/Pulumi\.prod\.yaml: example-cipher:envoyImage: )(\S+) -> (\S+)( \(.*\))")
# The variables a pod hands every process that a git child must not inherit
# (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md).
DROPPED_PREFIXES = ("LEGION_", "GIT_", "JJ_", "GH_", "GITHUB_")
DROPPED = ("SSH_AUTH_SOCK", "SSH_ASKPASS", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE", "OMP_SESSION_SQL_DSN")


def isolated_env(home):
    """The environment of a git child: none of the pod's variables, a home of the test's, no system
    or global git configuration, and no directory on PATH whose git is the pod image's wrapper."""
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(DROPPED_PREFIXES) and key not in DROPPED}
    path = [directory for directory in env.get("PATH", "").split(os.pathsep)
            if os.path.realpath(os.path.join(directory, "git")) != "/opt/legion/bin/git"]
    env.update(PATH=os.pathsep.join(path), HOME=str(home), XDG_CONFIG_HOME=str(home / ".config"),
               GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_ALLOW_PROTOCOL="file",
               GIT_AUTHOR_NAME="Outage Test", GIT_AUTHOR_EMAIL="outage-test@example.invalid",
               GIT_COMMITTER_NAME="Outage Test", GIT_COMMITTER_EMAIL="outage-test@example.invalid")
    return env


def results(document):
    return {predicate["name"]: predicate for predicate in document["predicates"]}


def repin(commit, old=None, new=None):
    """Change the <old> or <new> digest of a pin commit's broker/Pulumi.prod.yaml line."""
    def change(match):
        return (match.group(1) + (IMAGE + old if old else match.group(2)) + " -> "
                + (IMAGE + new if new else match.group(3)) + match.group(4))
    message = commit["commit"]["message"]
    changed = BROKER_PIN_LINE.sub(change, message)
    assert changed != message, commit["sha"]
    commit["commit"]["message"] = changed


class Case(unittest.TestCase):
    maxDiff = None

    def setUp(self):
        work = tempfile.TemporaryDirectory(prefix="outage-credit-evidence-")
        self.addCleanup(work.cleanup)
        self.dir = pathlib.Path(work.name)

    def load(self, name):
        return json.loads((FIXTURES / name).read_text())

    def text(self, name):
        return (FIXTURES / name).read_text()

    def write(self, name, content):
        """A derived input, in the test's temporary directory."""
        path = self.dir / name
        path.write_text(content if isinstance(content, str) else json.dumps(content, indent=2))
        return path

    def read(self, **given):
        paths = {name: str(FIXTURES / file) for name, file in REAL.items()}
        paths.update({name: str(path) for name, path in given.items() if path is not None})
        return ev.read_inputs(**paths)

    def readers(self, contains=recorded, **given):
        return ev.evaluate("readers", self.read(**given), contains, renewals=RENEWALS)

    def production(self, contains=recorded, writer=WRITER, from_time=FROM, to_time=TO, **given):
        if "monitoring" not in given:
            given["monitoring"] = self.write("beats.json", self.beat_page())
        return ev.evaluate("production", self.read(**given), contains, renewals=RENEWALS, writer=writer,
                           from_time=from_time, to_time=to_time)

    def assertResult(self, document, name, result, *named):
        predicate = results(document)[name]
        self.assertEqual(predicate["result"], result, f"{name}: {predicate['reason']}")
        for text in named:
            self.assertIn(text, predicate["reason"], name)
        return predicate

    def assertSame(self, document, baseline, names):
        """The predicates that do not read the changed field answer as they did on the real inputs."""
        now, before = results(document), results(baseline)
        for name in names:
            self.assertEqual((name, now[name]["result"]), (name, before[name]["result"]), now[name]["reason"])

    def beat_page(self):
        """One Monitoring page of the ten beat series of each serving pod, each a copy of that pod's
        real series of monitoring-gauge.json (its labels, resource, kinds and point times) with
        metric.type changed to the beat series' name, the table and operation labels added to a rows
        series, and every value set to 0, which a scenario then changes."""
        gauge = self.load("monitoring-gauge.json")
        series = []
        for real in gauge["timeSeries"]:
            for name, labels in BEAT_SERIES:
                beat = copy.deepcopy(real)
                beat["metric"]["type"] = f"prometheus.googleapis.com/{name}/gauge"
                beat["metric"]["labels"].update(labels)
                for point in beat["points"]:
                    point["value"] = {"doubleValue": 0}
                series.append(beat)
        return {"timeSeries": series, "unit": gauge["unit"]}

    @staticmethod
    def series(page, pod, name, **labels):
        found = [series for series in page["timeSeries"]
                 if series["metric"]["type"] == f"prometheus.googleapis.com/{name}/gauge"
                 and series["metric"]["labels"]["pod"] == pod
                 and all(series["metric"]["labels"].get(key) == value for key, value in labels.items())]
        assert len(found) == 1, (pod, name, labels)
        return found[0]

    def points(self, page, pod, name, **labels):
        """The series' points oldest first (the page lists them newest first), the page's own dicts."""
        return list(reversed(self.series(page, pod, name, **labels)["points"]))

    def set_value(self, page, pod, name, index, value, **labels):
        self.points(page, pod, name, **labels)[index]["value"] = {"doubleValue": value}

    def record(self, page, pod, first=20, last=25, start=GAP_START, end=GAP_END, lease=30, writes=None):
        """The pod records one gap at its points first..last (oldest first): observed 1, the gap's
        start, end and lease, and its writes, one outage row inserted unless writes says otherwise."""
        writes = {("broker_outages", "insert"): 1, **(writes or {})}
        for index in range(first, last + 1):
            self.set_value(page, pod, OBSERVED, index, 1)
            self.set_value(page, pod, START, index, start)
            self.set_value(page, pod, END, index, end)
            self.set_value(page, pod, LEASE, index, lease)
            for (table, operation), value in writes.items():
                self.set_value(page, pod, ROWS, index, value, table=table, operation=operation)


class ReadersTest(Case):

    def test_readers_all_digests(self):
        baseline = self.readers()
        self.assertResult(baseline, "all_digests", "pass", SERVING_DIGEST, WRITER)
        unchanged = ("empty_terminating_set", "same_roll", "pin_commits_match", "floor", "all_homes")

        serving = self.load("serving.json")
        serving["current"][0]["state"] = "UNKNOWN"  # changed: current[0].state, serving before
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "all_digests", "fail", "broker.prod.server", "'UNKNOWN'")
        self.assertSame(document, baseline, unchanged + ("source_ancestry", "selected_rollback"))

        serving = self.load("serving.json")
        serving["current"][0]["complete"] = False  # changed: current[0].complete, true before
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "all_digests", "fail", "broker.prod.server", "not complete")
        self.assertSame(document, baseline, unchanged + ("source_ancestry", "selected_rollback"))

        serving = self.load("serving.json")
        for derivation in serving["derivations"]:
            if derivation.get("image_digest") == SERVING_DIGEST:
                derivation["repo"] = "example-org/example-fork"  # changed: the serving digest's derivation's repo
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "all_digests", "fail", P1, SERVING_DIGEST, "no valid derivation",
                          "example-org/example-fork")
        self.assertSame(document, baseline, unchanged)

        serving = self.load("serving.json")
        serving["quarantined_records"][0]["digest"] = SERVING_DIGEST  # changed: quarantined_records[0].digest
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "all_digests", "fail", SERVING_DIGEST, "quarantined")
        self.assertSame(document, baseline, unchanged)

        serving = self.load("serving.json")
        # Added: a second derivation of the serving digest, a copy of its own with commit changed.
        second = copy.deepcopy(next(derivation for derivation in serving["derivations"]
                                    if derivation.get("image_digest") == SERVING_DIGEST))
        second["commit"] = ROLLBACK_COMMIT
        serving["derivations"].append(second)
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "all_digests", "fail", SERVING_DIGEST, "conflicting derivations", WRITER,
                          ROLLBACK_COMMIT)
        self.assertSame(document, baseline, unchanged)

    def test_readers_empty_terminating_set(self):
        baseline = self.readers()
        self.assertResult(baseline, "empty_terminating_set", "pass")
        unchanged = ("all_digests", "source_ancestry", "pin_commits_match", "selected_rollback", "floor", "all_homes")

        # Two real rolls read while one pod of another ReplicaSet still ran.
        document = self.readers(roll=FIXTURES / "roll-incomplete.txt")
        self.assertResult(document, "empty_terminating_set", "fail", "1 in another",
                          "envoy-broker-rs100-p1 of envoy-broker-rs100")
        self.assertSame(document, baseline, unchanged)
        document = self.readers(roll=FIXTURES / "roll-rev104-incomplete.txt")
        self.assertResult(document, "empty_terminating_set", "fail", "1 in another",
                          "envoy-broker-rs103-p1 of envoy-broker-rs103")
        self.assertSame(document, baseline, unchanged)

        serving = self.load("serving.json")
        serving["current"][0]["serving_membership"][0]["conditions"]["terminating"] = True  # changed: false before
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "empty_terminating_set", "fail", f"pod {P1} is terminating")
        self.assertSame(document, baseline, unchanged + ("same_roll",))

        wiring = self.load("wiring.json")
        wiring["namespaces"][0]["deployments"][0]["candidates"]["pods"][1]["ending"] = True  # changed: false before
        document = self.readers(wiring=self.write("wiring.json", wiring))
        self.assertResult(document, "empty_terminating_set", "fail", f"pod {P3}", "is ending")
        self.assertSame(document, baseline, unchanged + ("same_roll",))

        roll = self.text("roll-complete.txt")
        # Changed: the count of the summary line "pods ending (deletionTimestamp set)", 0 before.
        derived = roll.replace("pods ending (deletionTimestamp set) 0", "pods ending (deletionTimestamp set) 1")
        document = self.readers(roll=self.write("roll.txt", derived))
        self.assertResult(document, "empty_terminating_set", "fail", "pods ending (deletionTimestamp set) 1")
        self.assertSame(document, baseline, unchanged + ("same_roll",))

        # Removed: the summary line "pods ending (deletionTimestamp set) 0". Its absence is no zero.
        derived = "".join(line for line in roll.splitlines(keepends=True)
                          if "pods ending (deletionTimestamp set)" not in line)
        document = self.readers(roll=self.write("roll.txt", derived))
        self.assertResult(document, "empty_terminating_set", "fail", "pods ending (deletionTimestamp set) <n>",
                          "not a zero")
        self.assertSame(document, baseline, unchanged + ("same_roll",))

        # Added: ANSI colour codes after each line's log timestamp and at its end, as a job log can
        # carry them; the readback reads the same.
        derived = "".join(re.sub(r"^(\S+Z )(.*?)(\r?\n)$", "\\1\x1b[36;1m\\2\x1b[0m\\3", line)
                          for line in roll.splitlines(keepends=True))
        self.assertNotEqual(derived, roll)
        document = self.readers(roll=self.write("roll.txt", derived))
        self.assertSame(document, baseline, ev.READERS)

    def test_readers_same_roll(self):
        baseline = self.readers()
        # The wiring census lists envoy-broker-rs105-p3 where the roll lists envoy-broker-rs105-p2:
        # the pod was replaced inside the same ReplicaSet between the reads, which passes.
        self.assertResult(baseline, "same_roll", "pass", "envoy-broker-rs105", "revision 105")
        unchanged = ("all_digests", "empty_terminating_set", "source_ancestry", "pin_commits_match",
                     "selected_rollback", "floor", "all_homes")

        serving = self.load("serving.json")
        # Changed: current[0].instances[1].pod_name, a pod of another ReplicaSet (an intervening apply).
        serving["current"][0]["instances"][1]["pod_name"] = "envoy-broker-rs106-p1"
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "same_roll", "fail", "envoy-broker-rs106-p1", "ReplicaSet envoy-broker-rs106",
                          "envoy-broker-rs105")
        self.assertSame(document, baseline, unchanged)

        wiring = self.load("wiring.json")
        wiring["namespaces"][0]["deployments"][0]["revision"] = "104"  # changed: the deployment's revision, 105 before
        document = self.readers(wiring=self.write("wiring.json", wiring))
        self.assertResult(document, "same_roll", "fail", "example-namespace/envoy-broker", "revision 104",
                          "revision 105")
        self.assertSame(document, baseline, unchanged)

        serving = self.load("serving.json")
        serving["current"][0]["observed_at"] = "2026-12-08T22:00:00Z"  # changed: observed_at, before the roll's read
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "same_roll", "fail", "2026-12-08T22:09:38.401542Z", "2026-12-08T22:00:00Z")
        self.assertSame(document, baseline, unchanged)

    def test_readers_source_ancestry(self):
        baseline = self.readers()
        self.assertResult(baseline, "source_ancestry", "pass", RENEWALS, SERVING_DIGEST, WRITER)

        serving = self.load("serving.json")
        # Changed: current[0].instances[0].image_digest, to cbb33a198db7, the pre-reader build here.
        serving["current"][0]["instances"][0]["image_digest"] = PRE_READER_DIGEST
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "source_ancestry", "fail", PRE_READER_DIGEST, PRE_READER_COMMIT, RENEWALS)
        self.assertSame(document, baseline, ("all_digests", "empty_terminating_set", "same_roll", "floor", "all_homes"))

        def unknown_renewals(ancestor, commit):
            if ancestor == RENEWALS:
                raise ev.AncestryError(RENEWALS)
            return recorded(ancestor, commit)

        # A merge git cannot place is a failure with its reason, never a pass.
        document = self.readers(contains=unknown_renewals)
        self.assertResult(document, "source_ancestry", "fail", f"commit {RENEWALS} is not in the checkout's history")
        self.assertResult(document, "selected_rollback", "fail", f"commit {RENEWALS} is not in the checkout's history")

    def test_readers_pin_commits_match(self):
        baseline = self.readers()
        self.assertResult(baseline, "pin_commits_match", "pass", NEWEST_PIN, SERVING_DIGEST,
                          "example-cipher:envoyImage")
        unchanged = ("all_digests", "empty_terminating_set", "same_roll", "source_ancestry", "floor", "all_homes")

        pins = self.load("broker-pin-commits.json")
        # Moved: the real manual pin commit b918d9db, which carries no pin line, to the front, newest.
        pins = [commit for commit in pins if commit["sha"] == MANUAL_PIN] + [
            commit for commit in pins if commit["sha"] != MANUAL_PIN]
        document = self.readers(pin_commits=self.write("pins.json", pins))
        self.assertResult(document, "pin_commits_match", "fail", MANUAL_PIN, "no pin line", "manual pin")
        self.assertSame(document, baseline, unchanged)

        pulumi = self.text("broker-Pulumi.prod.yaml")
        # Changed: the value of example-cipher:envoyImage, to the build af42decce64e.
        derived = pulumi.replace(IMAGE + SERVING_DIGEST, IMAGE + RENEWALS_DIGEST, 1)
        document = self.readers(pulumi_prod=self.write("Pulumi.prod.yaml", derived))
        self.assertResult(document, "pin_commits_match", "fail", SERVING_DIGEST, RENEWALS_DIGEST, "pin file")
        self.assertSame(document, baseline, unchanged + ("selected_rollback",))

        serving = self.load("serving.json")
        serving["current"][0]["instances"][0]["image_digest"] = ROLLBACK_DIGEST  # changed: instances[0].image_digest
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "pin_commits_match", "fail", f"pod {P1} serves {ROLLBACK_DIGEST}", SERVING_DIGEST)
        self.assertSame(document, baseline, ("empty_terminating_set", "same_roll", "floor", "all_homes"))

        document = self.readers(pin_commits=self.write("pins.json", []))  # changed: the list emptied
        self.assertResult(document, "pin_commits_match", "fail", "lists no commit")
        self.assertSame(document, baseline, unchanged)

        # Changed: the key example-cipher:probeImage renamed example-other:envoyImage, a second key.
        derived = pulumi.replace("example-cipher:probeImage", "example-other:envoyImage")
        document = self.readers(pulumi_prod=self.write("Pulumi.prod.yaml", derived))
        self.assertResult(document, "pin_commits_match", "fail", "2 keys", ":envoyImage")
        self.assertSame(document, baseline, unchanged)

    def test_readers_selected_rollback(self):
        baseline = self.readers()
        self.assertResult(baseline, "selected_rollback", "pass", SERVING_DIGEST, NEWEST_PIN, WRITER, RENEWALS)
        unchanged = ("all_digests", "empty_terminating_set", "same_roll", "source_ancestry", "floor", "all_homes")

        pins = self.load("broker-pin-commits.json")
        # Changed: the newest pin's <new>, to af42decce64e, a build that holds the renewals merge and
        # that no pod serves: an unselected compatible image does not pass.
        repin(pins[0], new=RENEWALS_DIGEST)
        document = self.readers(pin_commits=self.write("pins.json", pins))
        self.assertResult(document, "selected_rollback", "fail", RENEWALS_DIGEST,
                          f"pod {P1} serves {SERVING_DIGEST}, not the selected rollback image")
        self.assertSame(document, baseline, unchanged)

        pins = self.load("broker-pin-commits.json")
        repin(pins[0], new=PRE_READER_DIGEST)  # changed: the newest pin's <new>, to the pre-reader build cbb33a198db7
        document = self.readers(pin_commits=self.write("pins.json", pins))
        self.assertResult(document, "selected_rollback", "fail", PRE_READER_DIGEST, PRE_READER_COMMIT,
                          "pre-reader build")
        self.assertSame(document, baseline, unchanged)

        serving = self.load("serving.json")
        # Removed: the derivation of the serving digest, so the selected image has no provenance.
        serving["derivations"] = [derivation for derivation in serving["derivations"]
                                  if derivation.get("image_digest") != SERVING_DIGEST]
        document = self.readers(serving=self.write("serving.json", serving))
        self.assertResult(document, "selected_rollback", "fail", SERVING_DIGEST, "no valid derivation")
        self.assertSame(document, baseline, ("empty_terminating_set", "same_roll", "pin_commits_match", "floor",
                                             "all_homes"))

        # Cut: the real attestation of fb24ba04d659 to its first half, which is no JSON.
        attestation = self.text("attestation-fb24ba04d659.json")
        cut = self.write("attestation.json", attestation[:len(attestation) // 2])
        document = self.readers(rollback_attestation=cut)
        self.assertResult(document, "selected_rollback", "fail", "the rollback attestation is unreadable", "not JSON")
        self.assertSame(document, baseline, unchanged + ("pin_commits_match",))

    # No README input here holds a floor paragraph: the plan forbids a fabricated positive README,
    # and the real positive is captured once the floor paragraph merges. The floor's pass path
    # therefore has no test in this change.
    def test_readers_floor(self):
        baseline = self.readers()
        floor = self.assertResult(baseline, "floor", "fail", "0fb9ad3", RENEWALS, "How far back a rollback may pin")
        self.assertEqual([name for name, predicate in results(baseline).items() if predicate["result"] != "pass"],
                         ["floor"])
        self.assertResult(self.production(), "floor", "fail", "0fb9ad3", RENEWALS)

        readme = self.text("broker-README-no-outage-floor.md")
        # Added: a heading and a paragraph after the block, as the whole README has: the block ends at
        # the heading, so it holds the same paragraphs.
        whole = readme + "\n## The next section\n\nA paragraph of the next section.\n"
        document = self.readers(broker_readme=self.write("README.md", whole))
        self.assertEqual(results(document)["floor"]["evidence"], floor["evidence"])
        self.assertResult(document, "floor", "fail", "0fb9ad3")

        # Changed: the block's lead "**How far back a rollback may pin.**", so the README holds no block.
        derived = readme.replace("**How far back a rollback may pin.**", "**How far back a pin may go.**", 1)
        document = self.readers(broker_readme=self.write("README.md", derived))
        self.assertResult(document, "floor", "fail", 'no "**How far back a rollback may pin.**" block')
        self.assertSame(document, baseline, [name for name in ev.READERS if name != "floor"])

    def test_readers_all_homes(self):
        baseline = self.readers()
        # The second home of the census, whose cipherd is absent with no deployment, serves nothing
        # and is no missing home.
        self.assertResult(baseline, "all_homes", "pass", "example-namespace/envoy-broker")
        unchanged = [name for name in ev.READERS if name != "all_homes"]

        wiring = self.load("wiring.json")
        # Changed: namespaces[1].deployments, empty before, now a copy of namespaces[0]'s envoy-broker
        # deployment: a database-serving home the catalog does not hold.
        wiring["namespaces"][1]["deployments"] = copy.deepcopy(wiring["namespaces"][0]["deployments"])
        document = self.readers(wiring=self.write("wiring.json", wiring))
        predicate = self.assertResult(document, "all_homes", "pending")
        self.assertEqual(predicate["reason"], "serving home example-namespace-2/envoy-broker is absent from the "
                                              "target catalog; report it to the architect")
        self.assertSame(document, baseline, unchanged)

        wiring = self.load("wiring.json")
        wiring["complete"] = False  # changed: complete, true before
        document = self.readers(wiring=self.write("wiring.json", wiring))
        self.assertResult(document, "all_homes", "fail", "not complete")
        self.assertSame(document, baseline, unchanged)


class ProductionTest(Case):

    def baseline(self):
        """Production over the real inputs and the beat page in which no process recorded a gap."""
        document = self.production()
        for name in DEPLOYMENT + SERIES_PREDICATES:
            self.assertResult(document, name, "fail" if name == "floor" else "pass")
        return document

    def test_production_names_the_deployment_predicates(self):
        document = self.baseline()
        self.assertEqual([predicate["name"] for predicate in document["predicates"]], list(ev.PRODUCTION))
        for name in ("all_digests", "empty_terminating_set", "same_roll", "all_homes"):
            self.assertResult(document, name, "pass")
        self.assertNotIn("source_ancestry", results(document))
        # They hold the writer's roll to the readers rules.
        document = self.production(roll=FIXTURES / "roll-incomplete.txt")
        self.assertResult(document, "empty_terminating_set", "fail", "1 in another")

    def test_production_interval(self):
        baseline = self.baseline()
        self.assertResult(baseline, "interval", "pass", "3600 s", FROM, TO)
        unchanged = DEPLOYMENT + ("all_processes", "one_recorder", "write_counts", "ordered_gap", "writer_cap")

        document = self.production(to_time="2026-12-09T13:11:18Z")  # --to one second early: 3599 s
        self.assertResult(document, "interval", "fail", "3599 s", "not 3600 s")
        self.assertSame(document, baseline, unchanged + ("scrape_coverage",))

        serving = self.load("serving.json")
        # Changed: current[0].episode_first_seen_at, to after --from: the interval starts before the rollout.
        serving["current"][0]["episode_first_seen_at"] = "2026-12-09T12:30:00Z"
        document = self.production(serving=self.write("serving.json", serving))
        self.assertResult(document, "interval", "fail", "before the serving episode's start", "2026-12-09T12:30:00Z")
        self.assertSame(document, baseline, unchanged + ("scrape_coverage",))

        page = self.beat_page()
        # Changed: the endTime of pod p1's oldest observed point, to before --from.
        oldest = self.points(page, P1, OBSERVED)[0]
        oldest["interval"] = {"startTime": "2026-12-09T12:10:00Z", "endTime": "2026-12-09T12:10:00Z"}
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "interval", "fail", f"{OBSERVED} of pod {P1} at 2026-12-09T12:10:00Z")
        self.assertSame(document, baseline, unchanged + ("scrape_coverage",))

    def test_production_all_processes(self):
        baseline = self.baseline()
        self.assertResult(baseline, "all_processes", "pass", P1, P3)

        # The real gauge page alone holds no beat series: the series surface did not deploy.
        document = self.production(monitoring=FIXTURES / "monitoring-gauge.json")
        self.assertResult(document, "all_processes", "fail", f"pod {P1} has none of the ten beat series",
                          f"pod {P3} has none of the ten beat series")
        self.assertSame(document, baseline, DEPLOYMENT + ("interval",))
        self.assertEqual(document["recovery"], "unobserved")

        page = self.beat_page()
        page["timeSeries"].remove(self.series(page, P3, LEASE))  # removed: pod p3's lease series
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "all_processes", "fail", f"pod {P3} lacks {LEASE}")
        self.assertNotIn(P1, results(document)["all_processes"]["reason"])
        self.assertSame(document, baseline, DEPLOYMENT + ("interval",))

    def test_production_monitoring_pages(self):
        baseline = self.baseline()
        page = self.beat_page()
        # Split: the page into two, the first carrying a nextPageToken the second follows.
        half = len(page["timeSeries"]) // 2
        pages = [{"timeSeries": page["timeSeries"][:half], "nextPageToken": "page-2"},
                 {"timeSeries": page["timeSeries"][half:]}]
        document = self.production(monitoring=self.write("beats.json", pages))
        self.assertSame(document, baseline, ev.PRODUCTION)

        pages = pages[:1]  # cut: the page the token names
        document = self.production(monitoring=self.write("beats.json", pages))
        for name in SERIES_PREDICATES:
            self.assertResult(document, name, "fail", "nextPageToken 'page-2'", "the pages are incomplete")
        self.assertSame(document, baseline, DEPLOYMENT)
        self.assertEqual(document["recovery"], "unobserved")

    def test_production_scrape_coverage(self):
        baseline = self.baseline()
        self.assertResult(baseline, "scrape_coverage", "pass")
        unchanged = DEPLOYMENT + ("interval", "all_processes", "one_recorder", "write_counts", "ordered_gap",
                                  "writer_cap")

        page = self.beat_page()
        series = self.series(page, P1, OBSERVED)
        # Removed: five points (oldest first, 40 to 44) of pod p1's observed series, a gap of 180 s.
        newest_first = len(series["points"]) - 1
        del series["points"][newest_first - 44:newest_first - 39]
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "scrape_coverage", "fail", f"pod {P1}", OBSERVED, "180 s",
                          "from 2026-12-09T12:31:13.12Z to 2026-12-09T12:34:13.12Z",
                          "the interval is not complete, so read a later complete interval", "recovery is unobserved")
        self.assertSame(document, baseline, unchanged)
        self.assertEqual(document["recovery"], "unobserved")

        page = self.beat_page()
        del self.series(page, P3, START)["points"][:4]  # removed: the newest four points of pod p3's start series
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "scrape_coverage", "fail", f"pod {P3}", START, TO, "not complete")
        self.assertSame(document, baseline, unchanged)

        page = self.beat_page()
        self.record(page, P1)
        # Removed: pod p1's lease point at the first point of its recorded gap.
        lease = self.series(page, P1, LEASE)
        lease["points"].remove(self.points(page, P1, LEASE)[20])
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "scrape_coverage", "fail", f"pod {P1}", f"{LEASE} has no point at",
                          f"where {OBSERVED} is 1")

    def test_production_one_recorder(self):
        page = self.beat_page()
        self.record(page, P1)
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "one_recorder", "pass", f"pod {P1}")
        self.assertEqual(document["recovery"], "observed")

        self.record(page, P3)  # added: pod p3 records the same gap as pod p1
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "one_recorder", "fail", "gap 1796817000..1796817090", "2 processes", P1, P3)
        for name in ("write_counts", "ordered_gap", "writer_cap", "scrape_coverage", "all_processes"):
            self.assertResult(document, name, "pass")
        self.assertEqual(document["recovery"], "failed")
        self.assertResult(document, "unobserved", "fail", "recovery failed", "one_recorder: gap 1796817000..1796817090")

    def test_production_write_counts(self):
        page = self.beat_page()
        self.record(page, P1)
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "write_counts", "pass", "wrote one outage row and no enrollment")

        page = self.beat_page()
        self.record(page, P1, writes={("broker_outages", "insert"): 2})  # the gap inserted two outage rows
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "write_counts", "fail", f"pod {P1}",
                          f'{ROWS}{{table="broker_outages",operation="insert"}} is 2, not 1')
        self.assertResult(document, "one_recorder", "pass")
        self.assertEqual(document["recovery"], "failed")

        page = self.beat_page()
        # The gap updated one enrollment row: a same-value UPDATE counts, so it is the same input.
        self.record(page, P1, writes={("enrollments", "update"): 1})
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "write_counts", "fail", f'{ROWS}{{table="enrollments",operation="update"}} is 1, '
                                                            "not 0")
        for name in ("one_recorder", "ordered_gap", "writer_cap"):
            self.assertResult(document, name, "pass")

    def test_production_ordered_gap(self):
        page = self.beat_page()
        self.record(page, P1, start=GAP_END, end=GAP_START)  # the gap's end before its start
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "ordered_gap", "fail", f"pod {P1}", "its start 1796817090 is not before its end "
                                                                        "1796817000")
        for name in ("one_recorder", "write_counts", "writer_cap"):
            self.assertResult(document, name, "pass")
        self.assertEqual(document["recovery"], "failed")

        page = self.beat_page()
        self.record(page, P1, start="NaN")  # the gap's start NaN, as the API's JSON writes a double that is none
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "ordered_gap", "fail", "its start nan")

    def test_production_writer_cap(self):
        page = self.beat_page()
        self.record(page, P1)
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "writer_cap", "pass", "keeps one finite lease")

        self.set_value(page, P1, LEASE, 25, 45)  # changed: the lease at the gap's last point, 30 before
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertResult(document, "writer_cap", "fail", f"pod {P1}", "lease differs between points (30, 45)")
        for name in ("one_recorder", "write_counts", "ordered_gap"):
            self.assertResult(document, name, "pass")

        for lease in (0, "Infinity"):
            page = self.beat_page()
            self.record(page, P1, lease=lease)  # the gap's lease 0, then infinite
            document = self.production(monitoring=self.write("beats.json", page))
            self.assertResult(document, "writer_cap", "fail", "not finite and above 0")

    def test_production_unobserved(self):
        baseline = self.baseline()
        # Every process's observed is 0 for the whole, complete interval: no-outage-observed, never
        # observed. The deployment and the series surface pass, but the recovery is unexercised, so this
        # is no evidence of one-row behavior; only floor, which the real README does not record, fails.
        self.assertEqual(baseline["recovery"], "no-outage-observed")
        predicate = self.assertResult(baseline, "unobserved", "pass")
        self.assertEqual(predicate["reason"], f"no-outage-observed: no process recorded a recovery in {FROM}..{TO}; "
                                              "recovery is unexercised and is no evidence of one-row behavior (its "
                                              "proof is the candidate-head CI and real-process evidence)")
        self.assertEqual([name for name, predicate in results(baseline).items() if predicate["result"] != "pass"],
                         ["floor"])

        page = self.beat_page()
        self.record(page, P1)
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertEqual(document["recovery"], "observed")
        self.assertResult(document, "unobserved", "pass", "recovery observed", f"pod {P1}",
                          "gap 1796817000..1796817090")
        self.assertSame(document, baseline, DEPLOYMENT + SERIES_PREDICATES)

        page = self.beat_page()
        series = self.series(page, P1, OBSERVED)
        # Removed: pod p1's observed points 40 to 44 (oldest first): coverage lost a scrape.
        newest_first = len(series["points"]) - 1
        del series["points"][newest_first - 44:newest_first - 39]
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertEqual(document["recovery"], "unobserved")
        self.assertResult(document, "unobserved", "pending", "recovery unobserved", P1)
        self.assertResult(document, "scrape_coverage", "fail", "not complete")

        page = self.beat_page()
        self.record(page, P1, writes={("broker_outages", "insert"): 2})  # the gap inserted two outage rows
        document = self.production(monitoring=self.write("beats.json", page))
        self.assertEqual(document["recovery"], "failed")
        self.assertResult(document, "unobserved", "fail", "recovery failed", "write_counts: ",
                          f"pod {P1}", "gap 1796817000..1796817090")

    def test_production_writer_source(self):
        baseline = self.baseline()
        self.assertResult(baseline, "writer_source", "pass", WRITER, SERVING_DIGEST)

        serving = self.load("serving.json")
        # Changed: current[0].instances[1].image_digest, to fb24ba04d659, whose commit fd8c8bfd the
        # writer stand-in does not contain.
        serving["current"][0]["instances"][1]["image_digest"] = ROLLBACK_DIGEST
        document = self.production(serving=self.write("serving.json", serving))
        self.assertResult(document, "writer_source", "fail", ROLLBACK_DIGEST, ROLLBACK_COMMIT, WRITER)
        self.assertSame(document, baseline, ("all_digests", "empty_terminating_set", "same_roll", "all_homes",
                                             "selected_rollback", "floor") + SERIES_PREDICATES)

        def unknown_writer(ancestor, commit):
            if ancestor == WRITER:
                raise ev.AncestryError(WRITER)
            return recorded(ancestor, commit)

        document = self.production(contains=unknown_writer)
        self.assertResult(document, "writer_source", "fail", f"commit {WRITER} is not in the checkout's history")

    def test_production_selected_rollback(self):
        baseline = self.baseline()
        predicate = self.assertResult(baseline, "selected_rollback", "pass", NEWEST_PIN, ROLLBACK_DIGEST,
                                      ROLLBACK_COMMIT, RENEWALS)
        self.assertEqual((predicate["evidence"]["commit"], predicate["evidence"]["old"], predicate["evidence"]["new"]),
                         (NEWEST_PIN, ROLLBACK_DIGEST, SERVING_DIGEST))
        unchanged = ("all_digests", "empty_terminating_set", "same_roll", "all_homes", "writer_source", "floor")

        pins = self.load("broker-pin-commits.json")
        # Moved: the real manual pin commit b918d9db, which carries no pin line, to the front, newest.
        pins = [commit for commit in pins if commit["sha"] == MANUAL_PIN] + [
            commit for commit in pins if commit["sha"] != MANUAL_PIN]
        document = self.production(pin_commits=self.write("pins.json", pins))
        self.assertResult(document, "selected_rollback", "fail", MANUAL_PIN, "1 of 66", "manual pin")
        self.assertSame(document, baseline, unchanged)

        pins = self.load("broker-pin-commits.json")
        # Cut: the newest commit, and every commit from the manual pin b918d9db on: a list that does
        # not reach the writer's pin move.
        pins = pins[1:[commit["sha"] for commit in pins].index(MANUAL_PIN)]
        document = self.production(pin_commits=self.write("pins.json", pins))
        self.assertResult(document, "selected_rollback", "fail", "of the 8 commits", WRITER, "does not reach")
        self.assertSame(document, baseline, unchanged)

        serving = self.load("serving.json")
        # Removed: the derivation of fb24ba04d659, the writer's pin move's <old>.
        serving["derivations"] = [derivation for derivation in serving["derivations"]
                                  if derivation.get("image_digest") != ROLLBACK_DIGEST]
        document = self.production(serving=self.write("serving.json", serving))
        self.assertResult(document, "selected_rollback", "fail", ROLLBACK_DIGEST, "no valid derivation")
        self.assertSame(document, baseline, unchanged + ("pin_commits_match",))

        pins = self.load("broker-pin-commits.json")
        repin(pins[0], old=PRE_READER_DIGEST)  # changed: the newest pin's <old>, to the pre-reader build cbb33a198db7
        document = self.production(pin_commits=self.write("pins.json", pins))
        self.assertResult(document, "selected_rollback", "fail", PRE_READER_DIGEST, PRE_READER_COMMIT, NEWEST_PIN,
                          "pre-reader build")
        self.assertSame(document, baseline, unchanged + ("pin_commits_match",))

    def test_production_selected_rollback_attestation(self):
        baseline = self.baseline()
        unchanged = ("all_digests", "empty_terminating_set", "same_roll", "all_homes", "writer_source",
                     "pin_commits_match", "floor")
        serving = self.load("serving.json")
        # Removed: the derivation of fb24ba04d659, so only an attestation can give its commit.
        serving["derivations"] = [derivation for derivation in serving["derivations"]
                                  if derivation.get("image_digest") != ROLLBACK_DIGEST]
        without = self.write("serving.json", serving)
        real = FIXTURES / "attestation-fb24ba04d659.json"

        # The real attestation of fb24ba04d659 names its source commit fd8c8bfd of cybermonklabs/legion.
        document = self.production(serving=without, rollback_attestation=real)
        predicate = self.assertResult(document, "selected_rollback", "pass", ROLLBACK_DIGEST, ROLLBACK_COMMIT)
        self.assertEqual(predicate["evidence"]["old_commit"], ROLLBACK_COMMIT)
        self.assertSame(document, baseline, unchanged)

        # Beside serving.json's own derivation of the same commit it changes nothing.
        self.assertSame(self.production(rollback_attestation=real), baseline, ev.PRODUCTION)

        # Cut: the real attestation to its first half, which is no JSON.
        text = real.read_text()
        document = self.production(rollback_attestation=self.write("attestation.json", text[:len(text) // 2]))
        self.assertResult(document, "selected_rollback", "fail", "the rollback attestation is unreadable", "not JSON")
        self.assertSame(document, baseline, unchanged)

        attestation = self.load("attestation-fb24ba04d659.json")
        # Changed: the statement's subject[0].digest.sha256, to af42decce64e's: it names another digest,
        # so it is no derivation of fb24ba04d659.
        attestation[0]["verificationResult"]["statement"]["subject"][0]["digest"]["sha256"] = RENEWALS_DIGEST[7:]
        document = self.production(serving=without, rollback_attestation=self.write("attestation.json", attestation))
        self.assertResult(document, "selected_rollback", "fail", ROLLBACK_DIGEST, "no valid derivation",
                          f"the rollback attestation names {RENEWALS_DIGEST}, not it")
        self.assertSame(document, baseline, unchanged)

        for field, value in (("sourceRepositoryURI", "https://github.com/cybermonklabs/legion-fork"),
                             ("sourceRepositoryDigest", ROLLBACK_COMMIT.upper())):
            attestation = self.load("attestation-fb24ba04d659.json")
            # Changed: the certificate's source repository, then its source commit in upper case.
            attestation[0]["verificationResult"]["signature"]["certificate"][field] = value
            document = self.production(serving=without,
                                       rollback_attestation=self.write("attestation.json", attestation))
            self.assertResult(document, "selected_rollback", "fail", ROLLBACK_DIGEST, "no valid derivation", value)

        attestation = self.load("attestation-fb24ba04d659.json")
        # Changed: the certificate's sourceRepositoryDigest, to 0fb9ad30, while serving.json derives
        # fb24ba04d659 from fd8c8bfd: two derivations of one digest that disagree.
        attestation[0]["verificationResult"]["signature"]["certificate"]["sourceRepositoryDigest"] = RENEWALS
        document = self.production(rollback_attestation=self.write("attestation.json", attestation))
        self.assertResult(document, "selected_rollback", "fail", ROLLBACK_DIGEST, "conflicting derivations",
                          f"{ROLLBACK_COMMIT} (serving.json)", f"{RENEWALS} (the rollback attestation)")
        self.assertSame(document, baseline, unchanged)


class FormsTest(Case):

    def test_serving_markdown_form(self):
        baseline = self.readers()
        envelope = self.text("serving.json")
        # Derived: the real envelope in the form of a serving-revisions-<n> artifact's
        # serving-revisions.md, with text and another fenced block around its one ```json block.
        markdown = ("# Serving revisions\n\nThe capture of this run.\n\n```text\nnot the envelope\n```\n\n"
                    "```json\n" + envelope + ("" if envelope.endswith("\n") else "\n") + "```\n\nThe end.\n")
        path = self.write("serving-revisions.md", markdown)
        document = self.readers(serving=path)
        self.assertEqual(document["predicates"], baseline["predicates"])
        self.assertEqual(document["inputs"]["serving"]["sha256"], hashlib.sha256(path.read_bytes()).hexdigest())

        for derived, why in ((markdown.replace("```json\n", "```jsonc\n"), "holds no ```json block"),
                             (markdown + "```json\n" + envelope + "```\n", "a second ```json block"),
                             (markdown[:markdown.rindex("```\n\nThe end.")], "is not closed")):
            # Changed: the block's opener; then a second block added; then its closing fence cut.
            document = self.readers(serving=self.write("serving-revisions.md", derived))
            self.assertResult(document, "all_digests", "fail", why)
            self.assertSame(document, baseline, ("floor",))


class CommandLineTest(Case):

    def run_script(self, *args):
        home = self.dir / "home"
        home.mkdir(exist_ok=True)
        return subprocess.run([sys.executable, "-B", str(SCRIPT), *args], capture_output=True, text=True,
                              cwd=self.dir, env=isolated_env(home), check=False)

    def real_readers(self, out):
        args = ["--mode", "readers", "--renewals-merge", RENEWALS, "--out", str(out)]
        for name, file in REAL.items():
            args += ["--" + name.replace("_", "-"), str(FIXTURES / file)]
        return args

    def test_command_line(self):
        out = self.dir / "out.json"
        result = self.run_script(*self.real_readers(out))
        self.assertEqual(result.returncode, 1, result.stderr)
        lines = result.stdout.splitlines()
        self.assertEqual([line.split(": ", 1)[0] for line in lines], list(ev.READERS) + ["verdict"])
        self.assertEqual(lines[-1], "verdict: fail")
        document = json.loads(out.read_text())
        self.assertEqual((document["schema"], document["mode"], document["verdict"]),
                         ("legion.outage-credit-evidence.v1", "readers", "fail"))
        self.assertResult(document, "floor", "fail", "0fb9ad3")
        self.assertTrue(lines[ev.READERS.index("floor")].startswith("floor: fail: "))
        self.assertEqual(document["inputs"]["serving"]["sha256"],
                         hashlib.sha256((FIXTURES / "serving.json").read_bytes()).hexdigest())

        production = ["--writer-merge", WRITER, "--monitoring", str(FIXTURES / "monitoring-gauge.json"),
                      "--from", FROM, "--to", TO]
        for number, change in enumerate([
                lambda args: args[:1] + ["staging"] + args[2:],  # an unknown mode
                lambda args: [arg for arg in args if arg != "--pin-commits"],  # a missing flag (its value strays)
                lambda args: [("0fb9ad3" if arg == RENEWALS else arg) for arg in args],  # a SHA cut to 7 hex
                lambda args: [(RENEWALS.upper() if arg == RENEWALS else arg) for arg in args],  # upper case
                lambda args: args + ["--writer-merge", WRITER],  # a production flag in readers mode
                lambda args: ["--mode", "production"] + args[2:] + production[:2] + production[4:],  # no --monitoring
                lambda args: ["--mode", "production"] + args[2:] + production[:-1] + ["13:11:19"],  # a bad --to
                lambda args: [(str(self.dir / "absent.txt") if arg.endswith("roll-complete.txt") else arg)
                              for arg in args],  # an unreadable input path
                lambda args: args + ["--rollback-attestation", str(self.dir / "absent.json")],
        ]):
            out = self.dir / f"usage-{number}.json"
            result = self.run_script(*change(self.real_readers(out)))
            self.assertEqual(result.returncode, 2, (number, result.stdout, result.stderr))
            self.assertFalse(out.exists(), number)

        result = self.run_script("--help")
        self.assertEqual(result.returncode, 0)
        self.assertIn("--renewals-merge", result.stdout)


class GitContainsTest(Case):

    def test_git_contains(self):
        home = self.dir / "home"
        repo = self.dir / "repo"
        home.mkdir()
        repo.mkdir()
        env = isolated_env(home)
        # git looks for no repository above the test's directory, so "plain" is in none.
        env["GIT_CEILING_DIRECTORIES"] = str(self.dir)

        def git(*args):
            return subprocess.run(["git", *args], cwd=repo, env=env, capture_output=True, text=True,
                                  check=True).stdout.strip()

        git("-c", "init.defaultBranch=main", "init", "-q")
        git("commit", "-q", "--allow-empty", "-m", "first")
        first = git("rev-parse", "HEAD")
        git("commit", "-q", "--allow-empty", "-m", "second")
        second = git("rev-parse", "HEAD")
        unknown = "0" * 40
        plain = self.dir / "plain"
        plain.mkdir()
        with mock.patch.dict(os.environ, env, clear=True):
            contains = ev.git_contains(str(repo))
            self.assertIs(contains(first, second), True)
            self.assertIs(contains(second, second), True)
            self.assertIs(contains(second, first), False)
            with self.assertRaises(ev.AncestryError) as raised:
                contains(first, unknown)
            self.assertEqual(raised.exception.commit, unknown)
            self.assertEqual(str(raised.exception), f"commit {unknown} is not in the checkout's history")
            with self.assertRaises(ev.AncestryError):
                ev.git_contains(str(plain))(first, second)  # no repository
            with self.assertRaises(ev.AncestryError):
                ev.git_contains(None)(first, second)  # no checkout holds the script


if __name__ == "__main__":
    unittest.main()
