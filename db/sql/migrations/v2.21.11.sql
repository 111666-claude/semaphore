-- Per-run "silent alerts" option. The flag is stored on the task row (the run
-- itself) and on project__task_params, the shared start-options row of schedules
-- and template integrations whose CreateTask copies it onto the run. It only
-- suppresses notification dispatch: status, logs and audit records are untouched.
alter table `task` add column `silent` bool not null default false;
alter table `project__task_params` add column `silent` bool not null default false;
