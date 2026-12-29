FROM docker.io/library/ubuntu@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55
USER root
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates libstdc++6 procps \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 1001 pi-proof && useradd --uid 1001 --gid 1001 --home-dir /home/legion --shell /bin/bash pi-proof \
    && mkdir -p /run/pi /home/legion /evidence /opt/proof /opt/omp /opt/pi-envoy \
    && chown -R 1001:1001 /run/pi /home/legion /evidence
COPY bun /usr/local/bin/bun
COPY omp/ /opt/omp/
COPY plugin/ /opt/pi-envoy/
COPY controller/ /opt/proof/
ENV PATH="/usr/local/bin:/usr/bin:/bin" HOME="/home/legion" LANG="C.UTF-8" BUN_RUNTIME_TRANSPILER_CACHE_PATH="0"
USER 1001:1001
WORKDIR /run/pi
ENTRYPOINT []
CMD ["/bin/sleep", "infinity"]
