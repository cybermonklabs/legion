cd "$LEGION_WORKSPACE"; r=$TMPDIR/test10507-small-rows/result
grep -l '@RB' $r/*.final && { echo "a draft still has an open place"; exit 2; }
exec dispatch result --issue INFRA-10507 --check 'dispatch://INFRA-10507/artifact/verification-md#b-c-values-kept' --verdict pass --commit d25a01fdebef530c27c7fb7cc3e1ff30ba396e5d --surface-file $r/surface.final --run-file $r/run.final --observed-file $r/observed.final --negative-control-file $r/control.final "$@"
