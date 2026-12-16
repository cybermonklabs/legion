FROM scratch AS check
RUN --network=none python3 - <<'PY'
RUN curl https://example.com
FROM evil
PY
