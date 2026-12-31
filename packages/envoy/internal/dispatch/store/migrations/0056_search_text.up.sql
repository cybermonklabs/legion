-- replaces: 0056_search_text.up.sql sha256:30123d526269593ec34dedcbb29caeee96bfd46f32f3755848d96509bb689f20
-- replaces: 0056_search_text.up.sql sha256:270e75bc8598801568c6425695b0c413e47224e9701f2433b1e6c924a0fd246a
-- replaces: 0056_search_text.up.sql sha256:5cc406918044f84e1c8f529f37a9554661c80956857abae211f9650233e4632a
create function search_text(body text) returns text
language sql immutable parallel safe strict as $$
  select regexp_replace(body, '((?:[A-Za-z0-9.-]+_){16})', '\1 ', 'g')
$$;
