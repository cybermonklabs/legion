CREATE FUNCTION fixture() RETURNS void LANGUAGE plpgsql AS $$ BEGIN INSERT INTO things VALUES (1); EXCEPTION WHEN unique_violation THEN UPDATE other SET id = 2; END $$;
