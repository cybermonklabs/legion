-- The pieces of each file text longer than 64 KiB, by which the search finds such a file also by what
-- stands behind its first 64 KiB. file_text keeps the one copy of the text: a piece
-- names its characters there. It keeps each word once, as the 64-bit hash of its lexeme, since a GIN
-- index of the words themselves takes more room than the text. hashtextextended gives the same number in
-- every release of PostgreSQL that can read the same data directory, because hash partitions rely on it.
--
-- The index holds the words of the first 64 KiB of a file and those of the rest, not those of each
-- piece, so a word that stands in every piece costs a search two rows a file. Its keys are 48 bits of the
-- hash behind the number of a segment, which 1,000 files written one after the other share
-- (file_text_pieces_files). Bare hashes would spread each write over the whole index, and after each
-- checkpoint the write-ahead log takes a page whole at its first change. fastupdate is off, because every
-- scan reads the whole list of entries that wait.
--
-- The foreign keys and the trigger take a lock on file_text that an upload waits for.
set local lock_timeout = '3s';

create table public.file_text_pieces (
    artifact_id uuid not null references public.file_text (artifact_id) on delete cascade,
    -- artifact_versions.number is an integer, and the other three stay within one text, which is 1 MiB at most.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    -- squawk-ignore prefer-bigint-over-int
    piece integer not null,
    -- squawk-ignore prefer-bigint-over-int
    first_character integer not null,
    -- squawk-ignore prefer-bigint-over-int
    characters integer not null,
    in_first_part boolean not null,
    words bigint[] not null,
    part_words bigint[],
    primary key (artifact_id, piece)
) with (toast_tuple_target = 128);

-- Every read of a row but the index build and the checks leaves the words out, so they stand beside the
-- row, and a hash does not compress.
alter table public.file_text_pieces alter column words set storage external, alter column part_words set storage external;

create index file_text_pieces_part_words on public.file_text_pieces using gin (part_words)
    with (fastupdate = off) where part_words is not null;

create sequence public.file_text_pieces_files;

create table public.file_text_pieces_owed (
    artifact_id uuid primary key references public.file_text (artifact_id) on delete cascade,
    owed_at timestamptz not null,
    stored_before boolean not null default false,
    claimed_at timestamptz,
    -- squawk-ignore prefer-bigint-over-int
    failures integer not null default 0
);

create index file_text_pieces_owed_newest on public.file_text_pieces_owed (stored_before, owed_at desc, artifact_id);

create table public.file_text_pieces_fill (
    singleton boolean primary key default true check (singleton),
    paused boolean not null default false,
    duty double precision not null default 0.25 check (duty >= 0.001 and duty <= 1),
    wal_bytes_per_second bigint not null default 2097152 check (wal_bytes_per_second > 0),
    replica_behind_bytes bigint not null default 5368709120 check (replica_behind_bytes > 0),
    waits_for text,
    next_at timestamptz not null default '-infinity',
    stored_files_owed boolean not null default false
);

insert into public.file_text_pieces_fill default values;

create function public.file_text_pieces_owe() returns trigger
    language plpgsql security definer
    set search_path to 'pg_catalog', 'public', 'pg_temp'
    as $$
begin
  if new.state = 'text' and octet_length(new.text) > 65536
     or exists (select from file_text_pieces p where p.artifact_id = new.artifact_id) then
    insert into file_text_pieces_owed as o (artifact_id, owed_at) values (new.artifact_id, clock_timestamp())
    on conflict (artifact_id) do update
       set owed_at = excluded.owed_at, stored_before = false, claimed_at = null, failures = 0;
    perform pg_notify('dispatch_file_pieces_owed', '');
  end if;
  return null;
end
$$;

revoke all on function public.file_text_pieces_owe() from public;

create trigger file_text_pieces_owe after insert or update of number, state, text on public.file_text
    for each row when (new.state <> 'pending') execute function public.file_text_pieces_owe();

grant select (artifact_id, number, piece, first_character, characters, in_first_part, words, part_words) on public.file_text_pieces to dispatch_reader;
grant select (artifact_id, owed_at, stored_before, claimed_at, failures) on public.file_text_pieces_owed to dispatch_reader;
grant select (singleton, paused, duty, wal_bytes_per_second, replica_behind_bytes, waits_for, next_at, stored_files_owed) on public.file_text_pieces_fill to dispatch_reader;
