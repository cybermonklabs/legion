# The worker image's shapes, in small: two bases named by digest, a context read through a bind
# mount, one read through COPY --chmod, and a COPY from an earlier stage, which needs no --chmod.
FROM ghcr.io/example/alpine@sha256:8efd6beb64a5da2a94c7df664356aa74aa24a8fe84a78326ac64cc9fb6fd8e17 AS tools
RUN --network=none \
    --mount=type=bind,from=fetch-mise,source=mise,target=/tmp/mise \
    install -m 0755 /tmp/mise/mise /usr/local/bin/mise

FROM ghcr.io/example/debian@sha256:d324ad962926243ef89f9946976fde952549c48beae689c05977ad081f71cd1a AS runtime-base
COPY --from=fetch-pgdg-key --chmod=0644 ACCC4CF8.asc /etc/apt/keyrings/pgdg.asc
RUN --network=none \
    # Docker drops a comment line inside a continued instruction, so the mount below is an option.
    --mount=type=bind,from=debs-runtime,target=/tmp/debs \
    apt-get install --yes --no-download /tmp/debs/*.deb

FROM runtime-base AS runtime
COPY --from=tools /usr/local/bin/mise /usr/local/bin/mise
RUN --network=none mise --version
