-- replaces: 20261101030538_embedder_active.up.sql sha256:4219a4e8b132d2f94610d51ad205a2868885d86deb1a02e8d4b1fbe2ca2d4949
-- replaces: 20261101030538_embedder_active.up.sql sha256:187881a860bf474372aa4fa19f031b249309729f9932f8faefbb173dd3c805a2
-- replaces: 20261101030538_embedder_active.up.sql sha256:d0df7dab3764e1543f3097ea17ac19107fefb7c2d293355fbbc2f3118d9f8df1
create table embedder_active (
  one boolean primary key default true check (one),
  identity text not null,
  since timestamptz not null default now()
);
