FROM scratch AS check
RUN --network=none python3 - <<'PY'
print("no line closes this heredoc")
