FROM scratch AS keys
COPY --from=fetch-pgdg-key ACCC4CF8.asc /etc/apt/keyrings/pgdg.asc
RUN --network=none true
