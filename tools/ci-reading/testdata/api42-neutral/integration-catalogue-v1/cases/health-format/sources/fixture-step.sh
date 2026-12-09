#!/bin/sh
if ! curl --fail --header "Authorization: Bearer ${GITHUB_TOKEN}" https://api.github.com/repos/acme/fixture; then
    curl --fail https://api.github.com/repos/acme/fixture
fi
