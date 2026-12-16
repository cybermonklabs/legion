FROM ghcr.io/example/debian@sha256:ca72c7d7fdc5e67fc284f38b603e9153161c057f0a9152fbf70555e92d913cc1 AS runtime-base
RUN --network=none true
