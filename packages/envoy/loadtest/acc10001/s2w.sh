tar --no-overwrite-dir -xzf "$RT_INPUTS/stage.tar.gz" -C /work/src || exit 70
DUR_BASE=5m DUR_1X=30m DUR_10X=30m DUR_OFF=3m bash /work/src/acc10001-run.sh
