-- replaces: 20261109221325_asks_asked_of.up.sql sha256:c26d748a984cdfb776d679d451969809e841f0371814d7f7803d8db93d433116
-- replaces: 20261109221325_asks_asked_of.up.sql sha256:d6cc8ea8942027134acff10dd7be14ad15d6ac9a29aa16d49dec4c042fe25f64
-- replaces: 20261109221325_asks_asked_of.up.sql sha256:7771329c723d99cc16cecf18c34147a82404bcc56a00f1f9e14cb397260733d1
alter table asks
  add column asked_of text,
  add column asked_of_by text,
  add column asked_of_at timestamptz;
