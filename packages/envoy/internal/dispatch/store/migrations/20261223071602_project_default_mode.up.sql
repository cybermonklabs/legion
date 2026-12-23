-- An operator sets the mode assigned to newly created issues of a project.
ALTER TABLE projects ADD COLUMN default_mode text NOT NULL DEFAULT 'a1';
