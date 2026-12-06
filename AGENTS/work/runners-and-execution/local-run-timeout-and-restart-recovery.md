# Local run timeout and restart recovery

How the server bounds the lifetime of a task executed by its own in-process
`LocalExecutor`, and what happens to local task rows left non-terminal by a
server restart/crash. This is the node-local counterpart of
[`runner-liveness-and-lost-tasks.md`](runner-liveness-and-lost-tasks.md), which
covers tasks dispatched to **remote runners**.

Status (2026-12-07): implemented on the `uid4` feedback checkout at
`2f75e2e6` (branch work uncommitted in the session). All new Go tests pass,
including `-race` over `services/tasks`; the full root backend suite is green
except `api.TestTotpLifecycle_IsRecorded`, which fails on the pristine baseline
too (the test store does not apply the `SEMAPHORE_TOTP_ISSUER` default).

## The problem this closes

A standalone Semaphore runs local tasks in the server process via
`TaskPool` → `TaskRunner.run` → `LocalExecutor` (subprocess in its own session
/ process group). If the server is restarted or killed while a task is
`starting`/`running`/`stopping`, the in-memory pool state vanishes but the
`task` row stays non-terminal in the DB. The row then shows "running" forever
in the UI/API and, in HA/Redis restores, can occupy reconciler/claim attention;
there was no startup sweep for **local** rows (the runner reconciler only
branches on `RunnerID` and its `RunnerID == nil` branch only requeues
`starting`/`waiting` stubs that lack a dispatch goroutine).

## Decisions and why

- **One knob, enforced on the local path: `MaxTaskDurationSec`
  (`SEMAPHORE_MAX_TASK_DURATION_SEC`, default `0` = unlimited).** It already
  existed for the remote dispatch deadline (`RemoteJob.scheduleTimeout`) and
  survey-secret TTL but was NOT applied to local runs. `util.ConfigType.TaskMaxDuration()`
  is the single accessor; `RemoteJob` now uses it too. Opt-in default keeps
  long legitimate deployments safe. The field gained a real doc comment, so
  `tools/docsref` emits the full description instead of the
  `descriptions.json` fallback.
- **The deadline is a cancellation source, not a second settlement path.**
  `TaskRunner.armMaxDurationTimeout` (`run_timeout.go`) arms a `time.AfterFunc`
  around `run()`; the callback (`onMaxDurationTimeout`) does a `timeoutFired`
  CAS, stores `audit.EndReasonTimeout`, logs, and calls the same `Job.Kill()`
  as a user stop. For `LocalExecutor` that closes `stopCh` →
  `waitCommand` sends SIGTERM to the dedicated process group, waits the
  15 s grace, SIGKILLs the group and `cmd.Wait()` reaps before `Run` returns.
  The run goroutine then owns the terminal transition: `timeoutFired` →
  `error` + `end_reason=timeout`; otherwise the existing killed → `stopped`
  path. The timer is disarmed immediately after `Job.Run` returns and by a
  defer for early exits, so a finish-at-the-deadline race cannot misclassify.
  This makes "timeout callback settles once" structural: the callback never
  calls `finishRun`.
- **Exactly-once settlement at three levels.** (1) `TaskRunner.completed`
  atomic CAS in `finishRun` suppresses duplicate End/event/audit/queue/workflow
  side effects per runner. (2) Recovery takes `TaskStateStore.TryFinalize`
  (Redis SETNX in HA, `sync.Map` in memory) and re-reads the row under the
  lock; the pure `DecideLocalRecovery` is re-applied to the fresh row.
  (3) The sweep is idempotent on re-run because settled rows are terminal and
  the decision keeps terminal rows. Queue claims (`ClaimAndDequeue`) and
  `LocalExecutor`'s single-use `Run` guard cover duplicate starts.
- **Startup sweep with an ownership stamp (`task.execution_instance`,
  migration `v2.21.11`, `NOT NULL DEFAULT ''`).** Every synchronous
  (`!Job.Async()`) run stamps `Task.ExecutionInstance = PoolInstanceID()` in
  `TaskRunner.run`; `UpdateTask` now persists `message` and
  `execution_instance` (the `message` column had never been written by
  `UpdateTask` — the old runner-liveness doc noted that wart; recovery and
  reconciler reasons now durably land on the row).
  - Non-HA: `PoolInstanceID` is a random id persisted in the `option` table
    under `semaphore.server_instance_id`; a restart of the same installation
    resolves the same id. Unstamped rows (pre-upgrade) are reclaimed because
    outside HA there is exactly one local instance.
  - HA: the identity is `ha-node:<util.HANodeID()>` (the configured
    `SEMAPHORE_HA_NODE_ID`, or the per-process random id from
    `InitHANodeID`). Nodes sharing a DB therefore never share a stamp; a node
    only reclaims rows it stamped. A restarted node with a *random* (not
    configured) id does not match its old stamps — those rows are left to the
    existing claim/HA orphan-cleaner machinery rather than risking another
    live node's tasks.
- **The remote-runner boundary is unconditional.** `DecideLocalRecovery` keeps
  every row with `runner_id != nil` before any ownership check; those tasks are
  owned by `runner_reconciler.go` / the runner itself and may still be
  executing on another host. The sweep also keeps `waiting` /
  `waiting_confirmation` / `confirmed` / `rejected` (no lost execution
  process). `starting`/`running` of a matching local instance → `error` with
  `end_reason=instance_restarted` (a partially-run job is never silently
  restarted — the codebase's standing rule); `stopping` → `stopped`, honoring
  the pending user stop.
- **Wiring.** `TaskPool.Run` calls `RecoverLostLocalTasks()` after starting
  the queue/log/reconcile loops and before entering the register select, so
  the `EventTypeFinished` events from recovery are consumed by the already
  running `handleQueue` (which releases state) and no new work is claimed
  until the sweep finishes. `cli/cmd/root.go` needs no change (it already
  starts `taskPool.Run`); the runner binary uses the separate
  `services/runners.JobPool` and is unaffected.
- **Stop propagation hardened for the `starting` window.** `stopTaskRunner`
  previously called `Kill` only when `prevStatus == running`; the window
  between `run()` announcing `starting` and `LocalExecutor.Prepare` reporting
  `running` (DB reads, secret/JWT setup, executor startup) could miss the
  cancel. It now kills for `starting` too, with a `job != nil` guard (API
  audit tests register bare `TaskRunner` stubs with nil jobs). `Job.Kill` is
  idempotent on every implementation.

## Verification (already run)

- `services/tasks/run_timeout_test.go` — fake blocking executor: 1 s deadline
  delivers exactly one Kill, settles `error`/`timeout`, status listener sees
  the failure, one audit completion; duplicate callback/finishRun suppressed;
  fast success is not killed.
- `services/tasks/run_timeout_kill_unix_test.go` (linux) — real `ShellApp` +
  `sleep 30` in a process group through `TaskRunner.run` with a 1 s limit:
  run returns in ~1 s, status/DB/audit are timeout, and `kill(pid,0)` returns
  `ESRCH` (group signalled and reaped).
- `services/tasks/local_recovery_test.go` — 18-case `DecideLocalRecovery`
  table; `TestRecoverLostLocalTasks_SimulatedRestart` builds pool A with a
  fake executor reaching `running` + the instance stamp, seeds a remote-runner
  row, an other-instance row, a `stopping` row and a terminal row, then builds
  pool B over the same SQLite store (same persisted instance id) and runs the
  sweep: exactly the two owned rows settle with one audit each
  (`instance_restarted`, actor `server`), the remote/other/terminal rows are
  untouched, the task log and a captured Slack webhook receive the failure
  notification once, a second sweep records nothing, and with
  `MaxParallelTasks=1` a new queued task is claimed by the running
  `handleQueue` and reaches success, releasing the slot.
- `services/tasks/instance_identity_test.go` — HA node-id separation and
  standalone option-id stability.
- `services/tasks/stop_cancel_test.go` — starting/running stop propagates
  Kill; nil-job stub does not panic.
- `go test ./services/tasks -race` (full package) clean; `go test ./...`
  passes except the pre-existing TOTP issuer test noted above; `db/...`,
  `api/projects`, `api/runners`, `cli/...`, `services/...` all green.
- Manual stand case drafted at `tests/e2e/task-run-timeout-and-recovery.md`
  (not yet executed on a stand).

## Open / caveats

- The startup sweep settles DB/queue/audit/notification state; it does **not**
  kill an orphaned local child process left alive by a hard `kill -9` of the
  server (the child is in its own session and the dead process's PID is not
  persisted). The stop/timeout paths — the normal cancellation routes — do
  signal and reap the group. The e2e case includes explicit group cleanup. A
  future hardening could persist the child PID and sweep it on recovery, with
  PID-reuse guards.
- In HA with a random (unconfigured) `SEMAPHORE_HA_NODE_ID`, a restarted node
  cannot match its previous stamps; those rows are intentionally left to the
  Pro HA orphan cleaner / claim expiry (see the ⚠️ note in
  `runner-liveness-and-lost-tasks.md` about the unported orphan cleaner).
  Setting a stable per-node `SEMAPHORE_HA_NODE_ID` makes this sweep exact across
  restarts in HA too.
- `docs/docs/reference/configuration.md` is generated and the `docs/` clone
  is absent from this worktree; run `task docs:gen` in a checkout with the
  docs clone and commit the regenerated row (the source comment is already in
  place and `tools/docsref` stdout verified).
- Migration `v2.21.11` reuses the version number a sibling feedback branch
  (`origin/483-B-…`) assigned to an unrelated feature; that branch is not merged
  into this baseline and each evaluation checkout has only its own migrations.
