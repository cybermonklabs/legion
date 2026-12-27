-- Store the validated earlier head independently of the result's free-text observation.
alter table check_results add column carried_from text;
