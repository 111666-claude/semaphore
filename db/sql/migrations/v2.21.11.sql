-- execution_instance stamps the server instance (or HA node) that runs a task
-- with the local in-process executor. The startup lost-run recovery sweep uses
-- it to reclaim only old local runs of this instance after a restart; tasks on
-- remote runners have runner_id set and are handled by the runner reconciler.
-- Empty string means "unstamped" (rows created before this column existed).
alter table `task` add column `execution_instance` varchar(64) not null default '';
