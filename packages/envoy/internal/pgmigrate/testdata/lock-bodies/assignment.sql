CREATE FUNCTION fixture() RETURNS void LANGUAGE plpgsql AS $$ DECLARE n integer; BEGIN n := (SELECT id FROM things); END $$;
