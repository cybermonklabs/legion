# stockgit

`github.com/cybermonklabs/legion/packages/stockgit` is a public Go module of one package, which reads a repository from a stock git server: the git cache of INFRA-4651, which serves git over HTTPS and admits a reader whose GitHub token may read the repository.
It imports the standard library alone, so a module that requires it requires nothing else with it.

Two programs read the git cache through it, so both tell the cache from the repository cache by one rule and send it the same credential the same way:

- Legion's `workspace-init provision --virtual` (`packages/daemon/internal/workspace`, `cmd/legion`), and the issue pod's manifest, which keys the `vws` sidecar's token and `workspace-init`'s environment on the same rule (`internal/runtime/sandbox`).
- lattice's `vwsd`, whose store and `checkout` command require the module by version.

## What it holds

- `IsGitServer`: whether a store's address is a git server's, a `git+https://` URL, the one form the cluster's admission of a virtual pod takes for one; every other address, the repository cache's `https://HOST:PORT` among them, is none.
- `RepositoryURL`: the address git fetches from, with no `git+` before it.
- `Remote.Env`: a git environment that sends the token as HTTP Basic auth of `x-access-token`, follows no redirect, and trusts the cache's CA, each for the remote's URL alone, as `GIT_CONFIG_KEY_<n>`/`GIT_CONFIG_VALUE_<n>` pairs after the caller's own, so the token is in no argv and no configuration file, and a redirect cannot carry it to another host.
- `Remote.FetchArgs` and `Remote.Fetch`: a `git fetch` from that URL.

Its tests run a real `git http-backend` behind the cache's admission rule, with a control for each claim: a Bearer token is refused, a credential and CA scoped to every URL reach another repository, the token is found in argv or a file where a control puts it, and a redirect git is let follow carries the token to the host it names.
