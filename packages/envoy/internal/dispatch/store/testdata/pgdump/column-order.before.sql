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

SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: t; Type: TABLE; Schema: public; Owner: legion_test
--

CREATE TABLE public.t (
    id integer NOT NULL,
    z_text text DEFAULT 'zulu'::text NOT NULL,
    a_text text DEFAULT 'alpha'::text NOT NULL
);


ALTER TABLE public.t OWNER TO legion_test;

--
-- Name: t t_pkey; Type: CONSTRAINT; Schema: public; Owner: legion_test
--

ALTER TABLE ONLY public.t
    ADD CONSTRAINT t_pkey PRIMARY KEY (id);


--
-- PostgreSQL database dump complete
--

\unrestrict dispatchtest

