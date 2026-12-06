# Task run timeout and restart recovery

Status: **draft — not yet run against a live stand.** The behaviour is verified
automatically by the Go tests in `services/tasks/`
(`run_timeout_test.go`, `run_timeout_kill_unix_test.go`,
`local_recovery_test.go`, `stop_cancel_test.go`,
`instance_identity_test.go`), including a real child-process kill/reap and a
simulated restart over a migrated SQLite store. Execute this case on a stand
built from the branch before marking it run.

How to run the suite: cases 1–3 share one stand and run in order; case 4 needs a
remote runner and is independent. Letters **A**, **B** are task IDs recorded
during the run (read them from the task log URL `?t=<id>` or the API
`/api/project/<project ID>/tasks`). Wait for a named state; never sleep to
assert.

## Fixture

Environment: Linux stand built from the PR branch, English UI, CE (no Pro
features needed), local Bash executor only for cases 1–3. Sign in as the project
owner. Use a private project `Recovery Lab` with one local repository containing
the script below, and a Bash template **Long Sleep** that runs `long.sh` with the
local inventory.

1. In the repository create `long.sh`:

   ```bash
   #!/bin/bash
   echo "$$" > "$TASK_PID_FILE"
   trap 'exit 0' TERM
   exec sleep 300
   ```

   Make it executable. The template's environment variables must include
   `TASK_PID_FILE=/tmp/sem-recovery-<task letter>.pid` — record the concrete path
   per task and use a different file for each task. (The `$$` after `exec sleep`
   is the sleep PID and the process-group leader.)

2. Configure the server with a short maximum run time for the timeout case and
   restart it once so the config is loaded:

   ```env
   SEMAPHORE_MAX_TASK_DURATION_SEC=10
   ```

   Leave `SEMAPHORE_MAX_PARALLEL_TASKS` at its default (`9999`) for cases 1–2;
   set it to `1` before case 3 and restart the server.

3. For the notification check (case 3), either configure a Slack webhook for the
   project pointing at a capture endpoint you control, or rely on the Audit and
   task event records described below. No external service is required for the
   state/slot checks.

Default wait rule: every state wait times out at 60 s; on timeout record the task
status, the last 20 log lines and the server log lines tagged
`context=local_recovery` / `context=task_timeout`, then fail the case.

## 1. Max-duration timeout cancels and reaps the child

1. Run **Long Sleep**. Record the task ID as **A**.
2. Wait until the task status is `running` and `/tmp/sem-recovery-A.pid` exists.
   Read the PID `P_A`.
3. Wait for the task to reach `error` (expected about 10 s after start). The task
   log contains `Task exceeded the maximum execution time of 10s. Cancelling the run.`
4. On the stand host, `kill -0 "$P_A"` must fail with `ESRCH` within 10 s: the
   process group received SIGTERM (and SIGKILL after the grace period) and the
   server reaped it. No `sleep 300` from task A remains.
5. Open **Admin → Audit** and filter `task.execution/complete` for target A. There
   is exactly one row; its metadata is `result: "error"`, `end_reason: "timeout"`,
   actor `task_runner`. The task's event log shows a terminal `ERROR` event.
6. The queue accepts another run: start **Long Sleep** again, record **A2**, wait
   for `running`, then stop it with the UI **Stop** (graceful). It reaches
   `stopped` within the stop grace window and its PID file process is gone.

## 2. Stop propagates cancellation to a starting task

1. With `SEMAPHORE_MAX_TASK_DURATION_SEC` still `10`, start **Long Sleep** and
   immediately click **Stop** (within the first second, while the status is
   `starting`). Record the task as **B**.
2. B reaches `stopped`; the fake/real cancellation path closes the executor stop
   channel and signals the process group. If `/tmp/sem-recovery-B.pid` was
   written, its PID is gone within 10 s; otherwise no child was started.
3. Audit shows exactly one `task.control/stop` row (the user actor) and one
   `task.execution/complete` row with `result: "stopped"` for B.

## 3. Restart recovery reclaims only this instance's lost local run and frees the slot

Set `SEMAPHORE_MAX_PARALLEL_TASKS=1` and restart the server so the limit is
effective.

1. Start **Long Sleep**, record the task ID as **C**. Wait for `running` and the
   PID file `/tmp/sem-recovery-C.pid`.
2. Simulate a hard server crash without a graceful pool shutdown:

   ```bash
   sudo systemctl kill -s KILL semaphore   # or kill -9 <semaphore server PID>
   ```

   The Bash child is in its own session/process group and may survive the server
   death; note its PID `P_C`.
3. Start the server again (same database and data directory — the stable instance
   id in the `option` table `semaphore.server_instance_id` is reused).
4. Without starting any new task, wait for C to become `error` (the startup
   recovery sweep runs before the pool claims work; allow 30 s on a slow host).
   The task message shown on the task page / in the row is
   `Server restarted while this local task was running; its process was lost. …`.
   The server log has `Recovered local tasks orphaned by a server restart` with
   `recovered_fail=1`.
5. Audit for C has exactly one `task.execution/complete` with
   `result: "error"` and `end_reason: "instance_restarted"`, actor `server`.
   A configured Slack webhook received exactly one failure notification for C.
6. Clean up the orphaned child from the crash simulation:
   `kill -KILL -"$P_C"` (negative PID = the process group) if `kill -0 "$P_C"`
   succeeds. Remove the PID file.
7. Slot check: with `MaxParallelTasks=1`, start **Long Sleep** again as **D**.
   It reaches `running` (the recovered C no longer occupies the global slot).
   Stop D gracefully and confirm it reaches `stopped` and its child is reaped.
8. Restart the server a second time. C stays `error`; the audit still has exactly
   one completion row for C and the recovery log reports `recovered_fail=0` on
   the second pass (idempotent settlement).

## 4. A task still executing on a remote runner is not reclaimed

Environment: a registered remote runner (polling or webhook) online with free
capacity, running on a different host. The server uses the `runners` section /
remote-runner mode so the template dispatches to it (the template or inventory
runner tag matches the runner).

1. On the runner host prepare the same `long.sh` (its own `/tmp` path) and start a
   task **R** from the UI. Wait until R is `running` and the task row carries
   `runner_id` (visible via the API task JSON or the runner column on the task
   page).
2. Restart **only the Semaphore server** (`systemctl restart semaphore`); leave
   the runner process and its job pool untouched.
3. After the server is back, wait 30 s and assert R is still `running` and its
   runner is still online. The startup local recovery does not touch R (the sweep
   excludes every row with `runner_id` set); no `instance_restarted` audit row
   exists for R.
4. Stop R from the UI; the runner cancels the job and R reaches `stopped` (or, if
   the runner is intentionally killed instead, the existing runner reconciler
   fails it after `runners.task_fail_timeout_sec` with `end_reason:
   runner_lost` — that path is owned by `runner_reconciler.go`, not this
   recovery).
