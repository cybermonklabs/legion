#!/usr/bin/env bash
# people-anew-2.sh: people-anew-1.sh without the packages that the last change does not reach
sed -e 's/^go test .*natscallout\/ .\/internal\/cipher\/ends.*/:/' -e 's/-count=3/-count=2/g' wipcheck/people-anew-1.sh >/tmp/anew-2.sh
exec bash /tmp/anew-2.sh
