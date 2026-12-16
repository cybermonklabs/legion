FROM scratch AS check
RUN python3 - <<'PY'
RUN curl https://example.com
FROM evil
PY
