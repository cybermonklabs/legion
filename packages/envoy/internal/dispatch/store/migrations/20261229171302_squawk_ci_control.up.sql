-- A temporary CI control with one integer-width finding.
create table squawk_ci_control (
  status integer not null check (status between 400 and 499)
);
