-- Drops the list of the lost places and what the job is asked for. What the job gave back stays, and can no longer be taken
-- back: run the step "take back" first where you want that.
drop table public.lost_places;
drop table public.lost_places_control;
