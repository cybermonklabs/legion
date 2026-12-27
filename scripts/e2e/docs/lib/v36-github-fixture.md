# lib/v36-github-fixture.go.txt

The GitHub a workflow daemon of [`v36-forward-repair.sh`](../v36-forward-repair.md) reaches, so no request leaves the machine.
[`lib/v36-workflow.sh`](./v36-workflow.md)'s `workflow_build` copies it unchanged into the archived predecessor as `packages/daemon/cmd/v36-github-fixture/main.go` and builds it there; it needs the standard library alone.
The name ends `.go.txt`, so no Go tool reads it in the checkout.

It serves one TLS server, with a certificate it makes for `api.github.com` and `github.com`, and a CONNECT proxy that reaches only those two names; the daemon gets the proxy as `HTTPS_PROXY` and the certificate as `SSL_CERT_FILE` and `GIT_SSL_CAINFO`.
As `github.com` it runs `git http-backend` over the bare repositories under `-git-root`, which the daemon clones.
As `api.github.com` it answers the App, installation, repository and branch reads the predecessor's boot and launch make, and creates an issue branch (`refs/heads/legion/...`) with `git update-ref`.
It lists a commit's tree (`GET /repos/<repo>/git/trees/<sha>`, with `?recursive=1`) with `git ls-tree`, which the predecessor reads before it gives the controller a secret (`POST /legion/v1/controller/secret` answers 503 without it).
A contents read answers GitHub's own `404 {"message":"Not Found"}`, which the predecessor takes as no role file; any other path is 404 with the path named.
It appends each request to `-log` and prints one JSON line with its proxy, its CA file and its address.
