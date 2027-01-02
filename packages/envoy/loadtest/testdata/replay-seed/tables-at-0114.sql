CREATE TABLE public.events (
    id bigint NOT NULL,
    issue_key text,
    seq integer NOT NULL,
    type text NOT NULL,
    actor jsonb NOT NULL,
    payload jsonb NOT NULL,
    notify boolean NOT NULL,
    published_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    artifact_id uuid,
    attempt_count integer DEFAULT 0 NOT NULL,
    next_attempt_at timestamp with time zone,
    published_destinations text[] DEFAULT '{}'::text[] NOT NULL,
    project_key text,
    CONSTRAINT events_one_owner CHECK ((num_nonnulls(issue_key, artifact_id, project_key) <= 1))
);

CREATE SEQUENCE public.events_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE public.events_id_seq OWNED BY public.events.id;

CREATE TABLE public.issues (
    key text NOT NULL,
    project_key text NOT NULL,
    number integer NOT NULL,
    title text NOT NULL,
    status text DEFAULT 'triage'::text NOT NULL,
    labels text[] DEFAULT '{}'::text[] NOT NULL,
    parent_key text,
    route text,
    created_by jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    closed_at timestamp with time zone,
    last_seq integer DEFAULT 0 NOT NULL,
    search tsvector,
    rank text NOT NULL COLLATE pg_catalog."C",
    priority smallint,
    assignee text,
    claimed_by jsonb,
    claimed_at timestamp with time zone,
    tasks_done integer,
    tasks_total integer,
    tasks_version integer,
    title_lexemes text[] DEFAULT '{}'::text[] NOT NULL,
    repo text,
    CONSTRAINT issues_claim_complete CHECK (((claimed_by IS NULL) = (claimed_at IS NULL))),
    CONSTRAINT issues_priority_check CHECK (((priority >= 0) AND (priority <= 3))),
    CONSTRAINT issues_task_progress_complete CHECK ((((tasks_done IS NULL) = (tasks_total IS NULL)) AND ((tasks_done IS NULL) = (tasks_version IS NULL)) AND ((tasks_done IS NULL) OR ((tasks_done >= 0) AND (tasks_done <= tasks_total)))))
);

CREATE TABLE public.people (
    email text NOT NULL,
    signed_in_at timestamp with time zone DEFAULT now() NOT NULL,
    refresh_token text,
    confirmed_at timestamp with time zone,
    sub text,
    CONSTRAINT people_check CHECK (((refresh_token IS NULL) = (confirmed_at IS NULL))),
    CONSTRAINT people_email_check CHECK (((email <> ''::text) AND (email = lower(email))))
);

CREATE TABLE public.projects (
    key text NOT NULL,
    name text NOT NULL,
    next_number integer DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_seq integer DEFAULT 0 NOT NULL,
    CONSTRAINT projects_key_check CHECK ((key ~ '^[A-Z][A-Z0-9]{1,9}$'::text))
);

CREATE TABLE public.schema_migrations (
    version integer NOT NULL,
    applied_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.events ALTER COLUMN id SET DEFAULT nextval('public.events_id_seq'::regclass);

ALTER TABLE ONLY public.events
    ADD CONSTRAINT events_artifact_id_seq_key UNIQUE (artifact_id, seq);

ALTER TABLE ONLY public.events
    ADD CONSTRAINT events_issue_key_seq_key UNIQUE (issue_key, seq);

ALTER TABLE ONLY public.events
    ADD CONSTRAINT events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.events
    ADD CONSTRAINT events_project_key_seq_key UNIQUE (project_key, seq);

ALTER TABLE ONLY public.issues
    ADD CONSTRAINT issues_pkey PRIMARY KEY (key);

ALTER TABLE ONLY public.issues
    ADD CONSTRAINT issues_project_key_number_key UNIQUE (project_key, number);

ALTER TABLE ONLY public.people
    ADD CONSTRAINT people_pkey PRIMARY KEY (email);

ALTER TABLE ONLY public.projects
    ADD CONSTRAINT projects_pkey PRIMARY KEY (key);

ALTER TABLE ONLY public.schema_migrations
    ADD CONSTRAINT schema_migrations_pkey PRIMARY KEY (version);

CREATE INDEX events_ask_answered_by_user ON public.events USING btree (((actor ->> 'id'::text)), created_at DESC, id DESC) WHERE ((type = 'ask.answered'::text) AND ((actor ->> 'kind'::text) = 'user'::text));

CREATE INDEX events_ask_payload_id ON public.events USING btree (((payload ->> 'id'::text))) WHERE (type = ANY (ARRAY['ask.opened'::text, 'ask.answered'::text, 'ask.resolved'::text, 'ask.edited'::text]));

CREATE INDEX events_session_actor_created_at_idx ON public.events USING btree (((actor ->> 'id'::text)), created_at DESC) WHERE ((actor ->> 'kind'::text) = 'session'::text);

CREATE INDEX events_unpublished ON public.events USING btree (id) WHERE (published_at IS NULL);

CREATE INDEX events_unpublished_ready ON public.events USING btree (next_attempt_at, id) WHERE (published_at IS NULL);

CREATE INDEX issues_assignee ON public.issues USING btree (assignee) WHERE (closed_at IS NULL);

CREATE INDEX issues_parent_key ON public.issues USING btree (parent_key) WHERE (parent_key IS NOT NULL);

CREATE INDEX issues_project_rank ON public.issues USING btree (project_key, rank);

CREATE INDEX issues_repo ON public.issues USING btree (repo) WHERE (repo IS NOT NULL);

CREATE INDEX issues_search ON public.issues USING gin (search);

ALTER TABLE ONLY public.events
    ADD CONSTRAINT events_issue_key_fkey FOREIGN KEY (issue_key) REFERENCES public.issues(key);

ALTER TABLE ONLY public.events
    ADD CONSTRAINT events_project_key_fkey FOREIGN KEY (project_key) REFERENCES public.projects(key);

ALTER TABLE ONLY public.issues
    ADD CONSTRAINT issues_parent_key_fkey FOREIGN KEY (parent_key) REFERENCES public.issues(key);

ALTER TABLE ONLY public.issues
    ADD CONSTRAINT issues_project_key_fkey FOREIGN KEY (project_key) REFERENCES public.projects(key);

INSERT INTO public.schema_migrations (version) SELECT generate_series(1, 114);
