tar --no-overwrite-dir -xzf "$RT_INPUTS/stage.tar.gz" -C /work/src || exit 70
DUR_BASE=1m DUR_1X=2m DUR_10X=2m DUR_OFF=1m bash /work/src/acc10001-run.sh
