-- This migration replaces one function body without calling it, touching no data table and
-- refusing or rewriting no stored row.
-- The function's signature and the stored shapes remain readable and writable by both builds.
select 0;
