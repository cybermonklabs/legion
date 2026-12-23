ARG BASE_IMAGE
FROM ${BASE_IMAGE}
COPY cipherd dispatch listener listener-fence listener-fence-fixture listenerfence-fixture nats-server /fixture/
ENV PATH="/fixture:${PATH}"
