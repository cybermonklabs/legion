--
-- PostgreSQL database dump
--

\restrict dispatchtest

-- Dumped from database version 18.7 (Debian 18.7-1.pgdg13+5)
-- Dumped by pg_dump version 18.7 (Debian 18.7-1.pgdg13+5)

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: s.é; Type: SCHEMA; Schema: -; Owner: legion_test
--

CREATE SCHEMA "s.é";


ALTER SCHEMA "s.é" OWNER TO legion_test;

--
-- Name: atomic_sum(integer, integer); Type: FUNCTION; Schema: public; Owner: legion_test
--

CREATE FUNCTION public.atomic_sum(a integer, b integer) RETURNS integer
    LANGUAGE sql
    BEGIN ATOMIC
 SELECT (a + b);
END;


ALTER FUNCTION public.atomic_sum(a integer, b integer) OWNER TO legion_test;

--
-- Name: dump_lookalikes(); Type: FUNCTION; Schema: public; Owner: legion_test
--

CREATE FUNCTION public.dump_lookalikes() RETURNS text
    LANGUAGE sql
    AS $_$
select $payload$CREATE TABLE fake (z integer, a integer);
--
-- Name: fake; Type: TABLE; Schema: public; Owner: legion_test
--
\restrict dispatchtest
\unrestrict dispatchtest
-- PostgreSQL database dump complete
$payload$;
$_$;


ALTER FUNCTION public.dump_lookalikes() OWNER TO legion_test;

SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: unaffected; Type: TABLE; Schema: public; Owner: legion_test
--

CREATE TABLE public.unaffected (
    id integer,
    payload text
);


ALTER TABLE public.unaffected OWNER TO legion_test;

--
-- Name: t.dot; Type: TABLE; Schema: s.é; Owner: legion_test
--

CREATE TABLE "s.é"."t.dot" (
    id integer NOT NULL,
    "a.text" text DEFAULT 'alpha'::text CONSTRAINT "a.required" NOT NULL,
    a_serial integer NOT NULL,
    "z.列" text DEFAULT 'zulu'::text CONSTRAINT "z.required" NOT NULL,
    z_serial integer NOT NULL,
    amount numeric(12,3) DEFAULT round(1.2345, 3),
    tags text[] DEFAULT ARRAY['one,two'::text, 'three'::text],
    generated text GENERATED ALWAYS AS ((("a.text" || ','::text) || "z.列")) STORED,
    CONSTRAINT text_check CHECK (
CASE
    WHEN (id > 0) THEN ("a.text" <> "z.列")
    ELSE (array_length(ARRAY["a.text", "z.列"], 1) = 2)
END)
);
ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN "a.text" SET STATISTICS 17;
ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN "a.text" SET STORAGE EXTERNAL;
ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN "a.text" SET COMPRESSION pglz;
ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN "a.text" SET (n_distinct=0.25);
ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN "z.列" SET STATISTICS 29;
ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN "z.列" SET STORAGE MAIN;
ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN "z.列" SET COMPRESSION lz4;
ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN "z.列" SET (n_distinct=0.5);


ALTER TABLE "s.é"."t.dot" OWNER TO legion_test;

--
-- Name: COLUMN "t.dot"."a.text"; Type: COMMENT; Schema: s.é; Owner: legion_test
--

COMMENT ON COLUMN "s.é"."t.dot"."a.text" IS 'alpha column';


--
-- Name: COLUMN "t.dot"."z.列"; Type: COMMENT; Schema: s.é; Owner: legion_test
--

COMMENT ON COLUMN "s.é"."t.dot"."z.列" IS 'zulu column';


--
-- Name: CONSTRAINT "a.required" ON "t.dot"; Type: COMMENT; Schema: s.é; Owner: legion_test
--

COMMENT ON CONSTRAINT "a.required" ON "s.é"."t.dot" IS 'alpha required';


--
-- Name: CONSTRAINT "z.required" ON "t.dot"; Type: COMMENT; Schema: s.é; Owner: legion_test
--

COMMENT ON CONSTRAINT "z.required" ON "s.é"."t.dot" IS 'zulu required';


--
-- Name: CONSTRAINT text_check ON "t.dot"; Type: COMMENT; Schema: s.é; Owner: legion_test
--

COMMENT ON CONSTRAINT text_check ON "s.é"."t.dot" IS 'table constraint stays put';


--
-- Name: t.dot_a_serial_seq; Type: SEQUENCE; Schema: s.é; Owner: legion_test
--

CREATE SEQUENCE "s.é"."t.dot_a_serial_seq"
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


ALTER SEQUENCE "s.é"."t.dot_a_serial_seq" OWNER TO legion_test;

--
-- Name: t.dot_a_serial_seq; Type: SEQUENCE OWNED BY; Schema: s.é; Owner: legion_test
--

ALTER SEQUENCE "s.é"."t.dot_a_serial_seq" OWNED BY "s.é"."t.dot".a_serial;


--
-- Name: t.dot_z_serial_seq; Type: SEQUENCE; Schema: s.é; Owner: legion_test
--

CREATE SEQUENCE "s.é"."t.dot_z_serial_seq"
    AS integer
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


ALTER SEQUENCE "s.é"."t.dot_z_serial_seq" OWNER TO legion_test;

--
-- Name: t.dot_z_serial_seq; Type: SEQUENCE OWNED BY; Schema: s.é; Owner: legion_test
--

ALTER SEQUENCE "s.é"."t.dot_z_serial_seq" OWNED BY "s.é"."t.dot".z_serial;


--
-- Name: t.dot a_serial; Type: DEFAULT; Schema: s.é; Owner: legion_test
--

ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN a_serial SET DEFAULT nextval('"s.é"."t.dot_a_serial_seq"'::regclass);


--
-- Name: t.dot z_serial; Type: DEFAULT; Schema: s.é; Owner: legion_test
--

ALTER TABLE ONLY "s.é"."t.dot" ALTER COLUMN z_serial SET DEFAULT nextval('"s.é"."t.dot_z_serial_seq"'::regclass);


--
-- Name: t.dot t.dot_pkey; Type: CONSTRAINT; Schema: s.é; Owner: legion_test
--

ALTER TABLE ONLY "s.é"."t.dot"
    ADD CONSTRAINT "t.dot_pkey" PRIMARY KEY (id);


--
-- Name: SCHEMA "s.é"; Type: ACL; Schema: -; Owner: legion_test
--

GRANT USAGE ON SCHEMA "s.é" TO column_order_reader;
GRANT USAGE ON SCHEMA "s.é" TO column_order_delegate;


--
-- Name: COLUMN "t.dot"."a.text"; Type: ACL; Schema: s.é; Owner: legion_test
--

GRANT SELECT("a.text") ON TABLE "s.é"."t.dot" TO column_order_reader WITH GRANT OPTION;
SET SESSION AUTHORIZATION column_order_reader;
GRANT SELECT("a.text") ON TABLE "s.é"."t.dot" TO column_order_delegate;
RESET SESSION AUTHORIZATION;


--
-- Name: COLUMN "t.dot"."z.列"; Type: ACL; Schema: s.é; Owner: legion_test
--

GRANT UPDATE("z.列") ON TABLE "s.é"."t.dot" TO column_order_reader;


--
-- PostgreSQL database dump complete
--

\unrestrict dispatchtest

