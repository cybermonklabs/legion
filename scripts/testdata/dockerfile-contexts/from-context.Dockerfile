FROM fetch-mise AS mise
RUN --network=none --mount=type=bind,from=fetch-mise,target=/tmp/mise true
