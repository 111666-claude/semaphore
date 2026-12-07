-- Optional file-event triggers (schedule.type = 'file') watch a directory
-- inside the server-configured schedule.file_trigger.allowed_roots.
-- watch_path is the directory the inotify watch (or equivalent) is attached
-- to; it is NOT NULL DEFAULT '' like cron_format so legacy rows scan into the
-- Go string field. file_events is a comma-separated subset of
-- create,write,rename,remove and stays NULL for time-based schedules; the
-- FileEventList scanner treats NULL as an empty list.
alter table `project__schedule` add column `watch_path` varchar(1024) not null default '';
alter table `project__schedule` add column `file_events` varchar(255) null;
