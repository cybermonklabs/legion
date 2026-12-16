FROM scratch AS check
RUN --network=none --mount=type=bind,from=fetch-x,target=/tmp/x true
