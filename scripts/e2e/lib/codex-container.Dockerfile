FROM docker.io/library/ubuntu@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55

USER root
ARG PROOF_UID
ARG PROOF_GID
RUN set -eu; \
    packages=""; \
    for entry in tmux:tmux python3:python3 jq:jq psql:postgresql-client setsid:util-linux socat:socat bash:bash ps:procps curl:curl update-ca-certificates:ca-certificates git:git tar:tar diff:diffutils sha256sum:coreutils getent:libc-bin useradd:passwd; do \
      executable=${entry%%:*}; package=${entry#*:}; \
      if ! command -v "$executable" >/dev/null 2>&1; then packages="$packages $package"; fi; \
    done; \
    if [ -n "$packages" ]; then \
      apt-get update; \
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends $packages; \
      rm -rf /var/lib/apt/lists/*; \
    fi; \
    test -n "$PROOF_UID"; test -n "$PROOF_GID"; \
    test "$PROOF_UID" -gt 0; test "$PROOF_GID" -gt 0; \
    if ! getent group "$PROOF_GID" >/dev/null; then groupadd --gid "$PROOF_GID" legion-proof; fi; \
    if ! getent passwd "$PROOF_UID" >/dev/null; then \
      useradd --no-create-home --home-dir /home/legion --shell /bin/bash --uid "$PROOF_UID" --gid "$PROOF_GID" legion-proof; \
    fi

ENV PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
ENTRYPOINT []
CMD ["/bin/sleep", "infinity"]
