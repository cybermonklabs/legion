CREATE FUNCTION fixture(flag boolean) RETURNS void LANGUAGE plpgsql AS $$ BEGIN IF flag THEN INSERT INTO things VALUES (1); ELSE UPDATE other SET id = 2; END IF; END $$;
