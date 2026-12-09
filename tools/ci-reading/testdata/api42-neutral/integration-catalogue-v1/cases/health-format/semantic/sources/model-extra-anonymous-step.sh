#!/bin/sh
curl --disable --max-redirs 0 --retry 0 --noproxy '*' https://api.github.com/repos/acme/model-health-fixture/compare/base...head
