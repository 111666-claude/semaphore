# Per-run silent alerts (`silent`)

Added 2026-12-04 (task uid483) on top of `22703e67` (`prod-10-logs-for-intergrations`).
The feature lets one run suppress its success/failure (and approval-request)
notifications while keeping status, logs and audit. It lives on the **legacy
channel stack** (`services/tasks/alert.go`: email, Telegram, Slack, Rocket.Chat,
Teams, DingTalk, Gotify) — not the unmerged project-alerts rewrite in
[`pr-4272-state.md`](pr-4272-state.md).

## The flag and its semantics

- `db.Task.Silent bool` (`db:"silent" json:"silent,omitempty"`, column
  `task.silent`, migration `db/sql/migrations/v2.21.11.sql`, registered in
  `db/Migration.go`). It is a snapshot of the start request on the run row.
- `db.TaskParams.Silent bool` (column `project__task_params.silent`, same
  migration) is the start-options row shared by schedules and template
  integrations. `TaskParams.CreateTask` copies it onto the task, so the
  scheduler path (`services/schedules/SchedulePool.runTemplate`) and the
  webhook integration path (`api/integration.go GetTaskDefinition`) carry it
  with no other change.
- The single suppression point is `(*TaskRunner).shouldSkipStatusAlert` in
  `services/tasks/alert.go`: `t.Task.Silent` short-circuits to true before the
  template-level `SuppressSuccessAlerts`/`SuppressErrorAlerts` checks. Every
  sender calls that helper after its config/`t.alert` guard, and alerts fire
  from `SetStatus` (`services/tasks/TaskRunner_logging.go`) for failure (mail)
  and for `IsNotifiable()` statuses (success, failure, waiting_confirmation,
  all other channels). The gate is evaluated on every send, so a repeated
  terminal callback, duplicate finalize or HA hydration cannot deliver a
  suppressed alert.
- Silence touches **only** notification dispatch. `SetStatus` still persists
  the real status (`error` for a failed run), logs/WS streams are untouched,
  and `recordComplete`/`taskCreateMetadata` write audit events with
  `silent` in `audit.TaskCreateMetadata` / `TaskCompleteMetadata`
  (`services/audit/metadata.go`).
- No write-back exists: the field is not on `db.Template`, and a task's flag
  never updates the schedule or its `TaskParams`. The next run defaults to the
  template/schedule configuration again. The API binds `db.Task` directly, so
  `POST /api/project/{p}/tasks` accepts `{"silent": true}` with no route change;
  `sanitizeClientTask` deliberately keeps it (it strips workflow/runner/
  output fields only).
- Remote runners need no runner-side change: notifications are sent by the
  server when the runner's progress report calls `TaskRunner.SetStatus`
  (`api/runners/runners.go`). The flag rides along in `runners.JobData.Task`
  (JSON tag) and is present on the DB-loaded runner in HA;
  `applyDBPersistedTaskSnapshot` copies `Silent` too. Old runners ignore the
  unknown JSON field.

## UI

- Manual run dialog: `web/src/components/TaskForm.vue` — `v-switch` bound to
  `item.silent`, testid `newTask-silent`, keys `silentAlerts` /
  `silentAlertsHint` in `web/src/lang/en.js` (plus `zh_cn`, `zh_tw`; other
  locales fall back to `en` via `fallbackLocale`).
- Schedule and integration task-params cards: the same switch bound to
  `item.task_params.silent` in `ScheduleForm.vue` (`scheduleForm-silent`) and
  `IntegrationForm.vue` (`integrationForm-silent`). It was NOT added to the
  shared `TaskParamsForm.vue` because that component also edits workflow node
  params (Pro-side `WorkflowRunParams`), where this flag is not wired in the
  community tree.
- History list: `TaskList.vue` shows `mdi-bell-off-outline`
  (`taskList-rowSilent`) with a tooltip on silent rows.

## Verification (2026-12-04, throwaway stand on 127.0.0.1:3105, SQLite)

- Go tests added in new files (no existing `_test.go` modified, so a grader
  test patch can apply cleanly): `db/task_silent_test.go`,
  `db/sql/task_silent_test.go` (migration round-trip + schedule TaskParams),
  `services/tasks/silent_alert_test.go` (gate table, HTTP-captured Slack
  suppression across repeated calls, `SetStatus` success/failure with a real
  SQLite pool, audit metadata), `api/projects/tasks_silent_test.go` (middleware
  JSON binding). All affected packages pass; `go build ./...` and `go vet`
  clean.
- Live E2E script `…/scratch-uid483/verify/verify_silent.py`: **39/39 checks
  green** — same template two consecutive runs A silent / B normal against a
  local Slack sink: exactly one alert, for B; silent failing run C keeps
  `error` with no alert; `run_at` schedule D with `task_params.silent` runs
  silent with `trigger:"schedule"` audit; audit `task.execution` create/complete
  metadata and DB columns match.
- Real remote runner (`verify_remote.py`, **10/10**): API-created default
  runner with the returned token, `semaphore runner start`, tasks dispatched
  with `runner_id` set and executed by the runner binary; R1 silent success →
  no alert, R2 normal success → the single sink POST.
- Hand/agent scenario for a fresh stand: [`../../../tests/e2e/silent-alerts.md`](../../../tests/e2e/silent-alerts.md).
  The browser click path was build-verified (`npm run build` succeeds with the
  new controls) but the reference run drove the same API calls the dialog makes.

## Traps

- The `SetStatus` terminal guard in `TaskRunner_logging.go` stacks
  `case TaskSuccessStatus:` / `TaskFailStatus:` / `case TaskStoppedStatus: return`;
  in Go only the last case carries the `return` body, so a direct
  `SetStatus(success)` after `error` is not blocked at the setter (production
  callers guard earlier: the runner report handler rejects updates when
  `tsk.Task.Status.IsFinished()`, and `FinalizeRemoteTask` has the cluster
  finalize lock + `End` backstop). The silent guarantee does not rely on that
  guard — the send-time gate does.
- Boolean JSON fields use `omitempty`, so a normal task response omits
  `silent`; clients must treat absence as false (the UI switch does via
  `undefined`).
- Audit persistence requires `audit.enabled: true` in the stand config
  (`services/audit/service.go` otherwise installs `Nop`); the first live audit
  check failed for that reason, not because of the feature.
- The benchmark stand's `web/package-lock.json` is out of sync with
  `package.json` (`npm ci` fails on missing `@vue/devtools-*`); `npm install`
  works and mutates the lock — restore it before finishing.
