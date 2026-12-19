#!/bin/bash
sh -c "stamp=\$(date +%s); bash tools/x.sh \"\$stamp\""
cat >"$RUNNER_TEMP/p.sh" <<EOF
when=\$(date)
bash tools/y.sh "\$when"
EOF
bash "$RUNNER_TEMP/p.sh"
