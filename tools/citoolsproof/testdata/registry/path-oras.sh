#!/usr/bin/env sh
# A copier that bypasses its verified archive cannot publish a fixture.
printf 'called\n' > "$REG_PATH_ORAS_CALLED"
exit 97
