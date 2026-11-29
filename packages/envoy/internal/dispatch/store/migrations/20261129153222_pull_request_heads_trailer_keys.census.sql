-- 20261129153222 adds two nullable columns with no default to pull_request_heads and writes no
-- row: every stored row reads null there, which a change of an issue's links judges as a row with
-- no inputs. Nothing is refused or rewritten.
select 0;
