FROM scratch AS check
# Two heredocs of one continued RUN: each body ends at its own word, and <<- lets the closing word
# be indented with tabs. A COPY opens a heredoc too, and a quoted <<WORD opens none.
RUN --network=none \
    cat <<"ONE" - <<-TWO >/dev/null
RUN curl https://example.com
ONE
	FROM evil
	TWO
COPY <<EOF /etc/motd
RUN curl https://example.com
EOF
RUN --network=none echo 'a <<WORD in quotes opens no heredoc'
RUN --network=none true
