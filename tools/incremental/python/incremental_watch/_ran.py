"""Which code runs in a stage, as Python itself tells it: each piece once, whoever called it."""

from __future__ import annotations

import sys
import types

_TOOLS = (3, 4)  # those that Python names for nobody


class Ran:
    def __init__(self) -> None:
        self._codes: list[types.CodeType] | None = []
        self._tool: int | None = None

    def begin(self) -> None:
        self._codes = None
        free = (one for one in _TOOLS if sys.monitoring.get_tool(one) is None)
        if (tool := next(free, None)) is None:
            return
        self._tool, codes = tool, list[types.CodeType]()
        self._codes = codes

        def starts(code: types.CodeType, _: int) -> object:
            codes.append(code)
            return sys.monitoring.DISABLE

        sys.monitoring.use_tool_id(tool, __name__)
        sys.monitoring.register_callback(tool, sys.monitoring.events.PY_START, starts)
        sys.monitoring.set_events(tool, sys.monitoring.events.PY_START)
        sys.monitoring.restart_events()

    def end(self) -> None:
        if self._tool is not None:
            sys.monitoring.set_events(self._tool, 0)
            sys.monitoring.register_callback(self._tool, sys.monitoring.events.PY_START, None)
            sys.monitoring.free_tool_id(self._tool)
            self._tool = None

    def take(self) -> list[types.CodeType] | None:
        """What ran since the last `begin`, or None where nobody could hear it."""
        codes, self._codes = self._codes, None
        return codes
