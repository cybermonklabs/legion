FROM ghcr.io/example/debian@sha256:d324ad962926243ef89f9946976fde952549c48beae689c05977ad081f71cd1a AS runtime-base
RUN --network=none true
COPY --from=ghcr.io/example/debian@sha256:d324ad962926243ef89f9946976fde952549c48beae689c05977ad081f71cd1a /etc/os-release /etc/os-release.base
RUN --network=none --mount=type=bind,from=ghcr.io/example/debian@sha256:d324ad962926243ef89f9946976fde952549c48beae689c05977ad081f71cd1a,target=/tmp/base true
