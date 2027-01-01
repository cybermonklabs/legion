#!/usr/bin/env bash
# people-sess3-unused.sh: each line of the whole repository that names the code which part 3 takes out
set -uo pipefail; N='SessionExpiryBudget|ErrExpiryUnset|ErrLongAuthWait|ErrNoIssueTime|ErrNoRequestExpiry|budgetBound|serverQuantum|termNames|ServerClock|requiredBudget|requiredSetting|liveAnswer|clockAt|settingnames|NativeSessionExpiry|NATIVE_SESSION_EXPIRY'
echo UNUSED_BEGIN; git grep -n -I -w -E "$N" -- . ':!wipcheck' | grep -vE '^packages/envoy/internal/cipher/(natscallout/expiry(_test)?\.go|settingnames/)' | cut -c1-260
echo FILES; git grep -n -I -E 'natscallout/expiry(_test)?\.go|"expiry(_test)?\.go"|cipher/settingnames' -- . ':!wipcheck' | cut -c1-260; echo UNUSED_END
