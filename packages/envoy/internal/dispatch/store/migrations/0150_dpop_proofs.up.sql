-- replaces: 0150_dpop_proofs.up.sql sha256:5be63df1d0e6facdbb4587da2cbb2079b13ee319e20bce9ab70b6191cf67f6f9
-- replaces: 0150_dpop_proofs.up.sql sha256:4cf7468c4b58e46c9cfd4bb383e1e329f98981f73cf8dccbdc17ffcac3cb0748
-- replaces: 0150_dpop_proofs.up.sql sha256:f5f1ed6df154375702dbf8a1a7cd4464610a3cd4344ed45d8b6e94d0cc3dc115
-- replaces: 0150_dpop_proofs.up.sql sha256:c59e57fd2fdddb0e3e8afab9ac8f6b2ae55de1fce8bc094297f18e381b315839
create table dpop_proofs (
  jti text not null,
  htu text not null,
  expires_at timestamptz not null,
  primary key (jti, htu)
);

create index dpop_proofs_expires_at on dpop_proofs (expires_at);
