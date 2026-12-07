CREATE FUNCTION fixture(n integer) RETURNS void LANGUAGE plpgsql AS $$ BEGIN IF n > 0 THEN PERFORM fixture(n-1); END IF; END $$;
