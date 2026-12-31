-- Stops Dispatch writing controller.feed events. The feeds already written stay.
drop trigger if exists events_controller_feed on public.events;
drop function if exists public.events_controller_feed();
