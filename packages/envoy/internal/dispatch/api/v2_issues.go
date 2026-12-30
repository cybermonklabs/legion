package api

const resultHeldSQL = `select exists (select 1 from check_results where id = $1)`
