# File-event schedules

A schedule can be triggered by filesystem events instead of time: `project__schedule.type = 'file'`
(migration `2.21.11` adds nullable... actually `watch_path varchar(1024) not null default ''` and
`file_events varchar(255) null`). The schedule carries `watch_path` (one directory) and
`file_events`, a CSV list of `create,write,rename,remove` mapped through `db.FileEventList`
(Scanner/Valuer; JSON clients see a string array).

## Configuration and the path boundary

- `schedule.file_trigger.allowed_roots` (`util.FileTriggerConfig`, env
  `SEMAPHORE_SCHEDULE_FILE_TRIGGER_ALLOWED_ROOTS`, JSON array) is the administrator allowlist.
  Empty/nil roots disable the feature: the API rejects `type=file` and the pool starts no watcher.
- `schedule.file_trigger.coalesce_delay` (Go duration string, default `500ms`; env
  `SEMAPHORE_SCHEDULE_FILE_TRIGGER_COALESCE_DELAY`) is the quiet window.
- `schedules.ValidateWatchPath` (`services/schedules/file_trigger.go`) enforces the boundary:
  absolute path, lexical containment under a cleaned allowed root, then `EvalSymlinks` on both
  sides so a symlink escaping a root is rejected. The API (`validateFileSchedulePayload` in
  `api/projects/schedules.go`) normalizes and validates before persist; the manager re-validates
  at reconcile (backup-restored rows and config changes are covered) and each event is checked
  against the watch dir again. `GET /api/info` returns `schedule_file_roots` for the form hints.

## Runtime

- `SchedulePool` owns a `fileTriggerManager` (pointer, shared across the value copies of
  `SchedulePool` that live in request contexts). `Refresh` reloads schedules and calls
  `reconcile(p, schedules)`: a diff of active file schedules vs live `fileTriggerWatch` entries
  (start new, stop changed/gone). Unchanged watches are not restarted, so the 60s HA sync
  `Refresh` does not reset coalescing. `Destroy` stops all watches.
- The default watcher is `fsnotify` v1.10 (`newFSNotifyWatcher`); the `fileWatcher` interface
  lets tests drive the real factory or a fake. fsnotify ops map to the vocabulary; `CHMOD`
  folds into `write`.
- Each watch runs one goroutine: matching events merge into one `FileTriggerSource`
  (first path/kind as the primary source, distinct kinds/paths, coalesced count) and a timer
  resets on every event; after `coalesce_delay` quiet it fires once.
- Fire goes through `ScheduleRunner.RunFileEvent`, which re-reads the schedule from the DB and
  checks `type=file`, `active`, and the HA dedup lock (`TryLockExecution(scheduleID)`, same seam
  as cron). `startTemplate` loads the template (deleted template → error, no task), builds the
  task from `TaskParams`, stamps `schedule_id`, and — for file sources — records the source in
  `task.message` (when the schedule set no message) and merges reserved extra vars into
  `task.Environment` JSON: `semaphore_trigger=file`, `semaphore_file_path`,
  `semaphore_file_event`, `semaphore_file_trigger{...}`. The task is attributed with the new
  audit trigger `audit.TriggerFileEvent = "file_event"`; `taskCreateMetadata` fills
  `schedule_id` for it too. Cron/run_at keep `audit.TriggerSchedule` and the old `Run` path.
- The task starter is the `taskStarter` interface field on the pool, defaulting to
  `*tasks.TaskPool`; package tests inject a recording starter (some persist via the real store).

## Edges and verification

- File triggers are template-only (API + `Schedule.Validate` reject `workflow_id` /
  `repository_id`); they are not commit checkers.
- Every node in an HA cluster reconciles its own watches on the configured path; for a shared
  filesystem the dedup lock is the cross-node single-fire guarantee, as for cron. The community
  build's HA stub returns nil dedup; the real Redis deduplicator lives in the gitignored
  `pro_impl` and is unchanged (same `ScheduleDeduplicator` interface).
- UI: `Schedule.vue` has a **File event** New-menu item and a row cell (path + events);
  `ScheduleForm.vue` has the file panel (path field with client boundary rules, four event
  checkboxes, roots hint / no-roots warning, coalescing note) and hides the next-run table.
  Keys live in `web/src/lang/en.js` and `zh_cn.js`; the help doc
  `web/src/help/dialogs/schedule.md` anchors `scheduleForm-fileTrigger`,
  `scheduleForm-watchPath`, `scheduleForm-fileEvents` (the help-coverage vitest requires every
  literal form testid to have an anchor section).
- Verification (2026-12-07, baseline b36363f3): `services/schedules/file_trigger_test.go`
  covers burst coalescing + source + in-process pool restart + boundaries + event filter +
  disable/delete guards + reconcile diff (also `-race`); `db/sql/migration_2_21_11_test.go`
  round-trips the migration; `api/projects/schedule_file_test.go` covers the HTTP rules;
  `web/tests/unit/schedule-file-form.spec.js` covers the form. `artifacts/verify-file-trigger.sh`
  runs the Go checks; `artifacts/smoke-file-trigger.sh` builds the binary and runs the scenario
  over HTTP with a real process restart and SQLite task counts (1 task per burst, 2 total).
- Pre-existing baseline failures unrelated to this feature: `api.TestTotpLifecycle_IsRecorded`
  fails on the pristine stash (environment/TOTP); `TestGlobalRoutes_TableCoversTheRouter` hangs
  under `GOWORK=off` (skip it). The committed `web/package-lock.json` is out of sync with
  `web/package.json` for npm 9 (`npm ci` fails on missing hookable/perfect-debounce);
  `npm install` works and the full vitest suite (89 files, 2665 tests) passes with it.
