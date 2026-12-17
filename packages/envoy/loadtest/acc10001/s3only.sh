tar --no-overwrite-dir -xzf "$RT_INPUTS/stage.tar.gz" -C /work/src || exit 70
ONLY_S3=1 DUR_OFF=3m bash /work/src/acc10001-run.sh
