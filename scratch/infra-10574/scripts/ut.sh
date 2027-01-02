#!/bin/bash
cd "$TMPDIR/wl/packages/dispatch" || exit 9
exec bun test --timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline "$@"
