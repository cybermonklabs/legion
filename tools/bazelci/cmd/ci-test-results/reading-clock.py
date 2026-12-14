"""Runs a pinned CI reading unchanged as __main__, with datetime.now frozen at CI_READING_NOW when it is set.

A replayed reading must ask GitHub the questions it asked when it was recorded, and the readings put the time they
ran into their search ranges; with no CI_READING_NOW the reading runs on the real clock.
"""
import datetime as _datetime
import os
import runpy
import sys

script, arguments = sys.argv[1], sys.argv[2:]
frozen = os.environ.get("CI_READING_NOW")
if frozen:
    _at = _datetime.datetime.fromisoformat(frozen.replace("Z", "+00:00")).timestamp()

    class datetime(_datetime.datetime):
        @classmethod
        def now(cls, tz=None):
            return cls.fromtimestamp(_at, tz)

    _datetime.datetime = datetime
sys.argv = [script] + arguments
runpy.run_path(script, run_name="__main__")
