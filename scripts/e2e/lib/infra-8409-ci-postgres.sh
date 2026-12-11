#!/usr/bin/env bash
# Scratch audit: install the same PostgreSQL tools as daemon-go-race-rest.
set -euo pipefail
dockerfile=packages/daemon/docker/worker.Dockerfile
sha256=$(sed -n 's/^ARG PGDG_KEY_SHA256=//p' "$dockerfile")
[[ $sha256 =~ ^[0-9a-f]{64}$ ]] || { echo "UNKNOWN: no pinned PGDG key" >&2; exit 1; }
textsearch_commit=$(sed -n 's/^ARG PG_TEXTSEARCH_COMMIT=//p' "$dockerfile")
[[ $textsearch_commit =~ ^[0-9a-fA-F]{40}$ ]] || { echo "UNKNOWN: no pinned pg_textsearch commit" >&2; exit 1; }
sudo install -d -m 0755 /etc/apt/keyrings /etc/postgresql-common
sudo curl -fsSL --retry 3 --retry-all-errors -o /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc
echo "$sha256  /etc/apt/keyrings/pgdg.asc" | sha256sum --check --strict
echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt $(lsb_release -cs)-pgdg main" | sudo tee /etc/apt/sources.list.d/pgdg.list
echo 'create_main_cluster = false' | sudo tee -a /etc/postgresql-common/createcluster.conf
sudo apt-get update
sudo apt-get install -y --no-install-recommends postgresql-18 postgresql-18-pgvector libpq-dev build-essential
source_dir=$(mktemp -d "${RUNNER_TEMP:?}/pg-src.XXXXXX")
(
  cd "$source_dir"
  apt-get download "postgresql-server-dev-18=$(dpkg-query -W -f='${Version}' postgresql-18)"
  dpkg-deb --extract postgresql-server-dev-18_*.deb "$source_dir/headers"
  git init
  git fetch --depth 1 https://github.com/timescale/pg_textsearch.git "$textsearch_commit"
  git checkout --detach FETCH_HEAD
  make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no includedir_server="$source_dir/headers/usr/include/postgresql/18/server"
  sudo make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no includedir_server="$source_dir/headers/usr/include/postgresql/18/server" install
)
bash packages/daemon/docker/legion-testpg check
