# The fixture of scripts/apt-lock-check.test.sh: two bases, a stage that follows a stage, a PGDG
# pair installed in one RUN, and a heredoc whose body, read as instructions, would bind a lock in
# another stage and rename a stage.
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
FROM ghcr.io/cybermonklabs/legion/ci@sha256:1111111111111111111111111111111111111111111111111111111111111111 AS bun

FROM bun AS plugin-deps
RUN --network=none --mount=type=bind,source=scripts/apt-install-locked.sh,target=/tmp/apt-install-locked.sh \
    --mount=type=bind,source=scripts/apt-lock-lib.sh,target=/tmp/apt-lock-lib.sh \
    --mount=type=bind,from=debs-plugin-deps,target=/tmp/debs \
    sh /tmp/apt-install-locked.sh /tmp/debs plugin-deps /tmp/debs

FROM ghcr.io/cybermonklabs/legion/ci@sha256:2222222222222222222222222222222222222222222222222222222222222222 AS runtime-base
ARG PGDG_KEY_SHA256
COPY --from=fetch-pgdg-key --chmod=0644 ACCC4CF8.asc /etc/apt/keyrings/pgdg.asc
RUN --network=none --mount=type=bind,source=scripts/apt-install-locked.sh,target=/tmp/apt-install-locked.sh \
    --mount=type=bind,source=scripts/apt-lock-lib.sh,target=/tmp/apt-lock-lib.sh \
    --mount=type=bind,from=debs-runtime-bootstrap,target=/tmp/debs-bootstrap \
    --mount=type=bind,from=debs-runtime,target=/tmp/debs \
    sh /tmp/apt-install-locked.sh /tmp/debs-bootstrap runtime-bootstrap /tmp/debs-bootstrap \
    && sh /tmp/apt-install-locked.sh /tmp/debs runtime /tmp/debs
RUN --network=none python3 - <<'PY'
RUN --mount=type=bind,from=debs-plugin-deps,target=/tmp/debs true
FROM evil AS plugin-deps
PY
