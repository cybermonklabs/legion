cd packages/envoy || exit 3
echo "STEP1 head tree: $(git rev-parse HEAD)"
git grep -n 'Pattern:     "/api/v1/landing"' HEAD -- internal/dispatch/api/
status=0
for mode in issue:live inbox:live issue:no-credential inbox:no-credential both:as-the-read-with-no-form; do
	part=${mode%%:*} standin=${mode#*:}
	[ "$part" = both ] && part="" standin=""
	echo "STEP1 STAND-IN part=${part:-none} standin=${standin:-none} (mode $mode)"
	STEP1_LANDING_PART=$part STEP1_LANDING_STANDIN=$standin go test -count=1 -v -timeout 30m -run '^TestTheLandingIssuePartsAnswerAsTheReadWithNoForm$' ./internal/dispatch/api/
	echo "STEP1 STAND-IN $mode go test status $?"
done
exit 0
