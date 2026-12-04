# Silent alerts for one run

The per-run **Silent alerts** option suppresses a run's success/failure (and
approval-request) notifications without changing the run itself: its status,
logs and audit records are kept, and the template or schedule defaults used by
the next run are unchanged. The option is accepted on every task-start path —
the New Task dialog, `POST /api/project/<project ID>/tasks`, scheduled runs
(`task_params.silent` on a schedule) and tasks handed to a remote runner (the
flag is stored on the task row and travels in the job data; notification
dispatch stays server-side).

Run the suite in order. Cases 1–3 share one template and two consecutive runs
(letters **A** silent, **B** normal); case 4 adds a silent failing run; case 5
covers a scheduled silent run; cases 6–7 cover duplicate terminal delivery and
permissions/API rejection. Record IDs during the run and refer to them by the
letters below — never hard-code an ID.

## Fixture

Environment: English UI, community edition (or any build with the legacy alert
channels), SQLite stand built from the PR branch (stand recipe:
[`AGENTS/memory/ui-stands.md`](../../AGENTS/memory/ui-stands.md); the run used
here was a loopback stand on `http://127.0.0.1:3105` with `admin`/`admin123`).
The server config enables one notification sink so delivery is observable
without external services:

```json
{
  "slack_alert": true,
  "slack_url": "http://127.0.0.1:3199/slack",
  "audit": { "enabled": true, "instance_id": "silent-alerts-e2e" }
}
```

Run a local HTTP sink on `127.0.0.1:3199` that appends each POST body to
`catch-log.jsonl` and answers `200` (a 40-line Python `http.server` script is
enough; the verification script
`/home/real666/scratch-uid483/verify/catcher/catcher.py` is the one used for the
reference run). Sign in as the stand admin (project owner).

1. Create a private project named **Silent Alert QA** with **Allow alerts for
   this project** on (`alert: true` in `POST /api/projects`). Record its ID as
   **P**.
2. In a new empty git repository (commit on `main`) add two Bash scripts:

   | File | Body |
   | --- | --- |
   | `ok.sh` | `#!/usr/bin/env bash` / `echo "ok"` / `exit 0` |
   | `fail.sh` | `#!/usr/bin/env bash` / `echo "boom"` / `exit 1` |

   Register the repository in project **P** with a **None** access key, branch
   `main`, and the repository's absolute local path as the URL. Create a static
   local inventory named **local**.
3. Create two Bash templates (app **Bash**, same repository and inventory):
   - **Silent Two Run** → playbook `ok.sh`.
   - **Silent Fail Run** → playbook `fail.sh`.
4. Note the sink log path and empty it before case 1. Default wait rule: poll
   the task status every second; a run must reach `success`/`error` within two
   minutes on an idle local executor. On timeout, record the last status and
   the task log as a failure.

The automated reference check for this fixture is
`/home/real666/scratch-uid483/verify/verify_silent.py` (stdlib only,
`python3 -I`); its last run reported all checks green against the PR-branch
binary with migrations through `v2.21.11`. The browser clicks in cases 1 and 5
were verified by a successful production `npm run build` (the new `data-testid`
controls compile into the bundle) but the reference run drove the same API
calls the dialog makes; treat the UI click steps as the human/agent browser
pass.

## 1. Two consecutive runs of the same template: one silent, one normal

1. Open **Silent Two Run** and choose **Run** (the New Task dialog). In the
   dialog find the switch labelled **Silent alerts**
   (`data-testid="newTask-silent"`); its hint says the option applies to this
   run only and that logs, status and audit are kept. Toggle it **on**, leave
   the message as `A silent run`, and start. The dialog closes and the task
   opens. Record the task ID from the log URL as **A**.
2. Wait for **A** to reach **success** (`GET /api/project/P/tasks/A` →
   `"status":"success"`; the task log contains `ok`). The history row for A
   shows the bell-off marker (`data-testid="taskList-rowSilent"`, tooltip
   **Silent alerts**).
3. Open **Run** for **Silent Two Run** again. Leave **Silent alerts**
   **off** (the fresh dialog defaults to off; the switch is not a template
   setting). Message `B normal run`. Record the new task ID as **B**.
4. Wait for **B** to reach **success**.
5. Inspect the sink log. Expected: exactly one POST, and its body contains
   `execution #<B>` and `SUCCESS`; there is no body containing `execution #<A>`.
   The server task log of A contains no alert attempt line; B's log contains
   the Slack send sequence (`Attempting to send slack alert` /
   `Sent successfully slack alert` when the sink answers 200).
6. `GET /api/project/P/tasks/A` returns `"silent":true`;
   `GET /api/project/P/tasks/B` omits `silent` (the field is `omitempty` on
   `false`) or returns `"silent":false`.

## 2. The silent option does not swallow a failure

1. Start **Silent Fail Run** with **Silent alerts** on, message `C silent
   failure`. Record the task ID as **C**.
2. Wait for **C** to reach **error** (the UI shows the failed status; the log
   shows `boom` and the exit-1 failure). `GET /api/project/P/tasks/C` returns
   `"status":"error"` and `"silent":true`.
3. Wait three seconds for any notification dispatch to settle, then inspect the
   sink log: still exactly the one POST for **B**; no POST references **C**.
   The failure is therefore visible in status, history, logs and audit even
   though no alert was sent.

## 3. The next run's default is unchanged

1. Start **Silent Two Run** a third time from the API with no `silent` field
   (`POST /api/project/P/tasks` body `{"template_id":<T1>,"message":"C2"}`).
   Record **E**. Wait for `success`.
2. The sink receives a second POST referencing **E**. The template record
   (`GET /api/project/P/templates/<T1>`) has no silent field/setting at all —
   the option exists only on task (and schedule/integration task-params) rows.
   This proves a silent run never changes the template's alert defaults.

## 4. A scheduled run carries the same semantics

1. Open **Schedules** for project **P** and create a schedule named
   **Silent run-at**, target template **Silent Two Run**, type **Run at** with a
   time about 40 seconds in the future. In the task-parameters card toggle
   **Silent alerts** on (`data-testid="scheduleForm-silent"`; the same switch
   exists in the Integration dialog as `integrationForm-silent`). Save.
2. `GET /api/project/P/schedules/<S>` returns
   `"task_params":{"silent":true,...}`. The schedule's `task_params` row in the
   database has `silent = 1`.
3. Wait for the schedule to fire (poll
   `GET /api/project/P/tasks?count=50` for a task with `schedule_id = S`; timeout
   three minutes). Record the task ID as **D**. Wait for `success`; the task
   JSON has `"silent":true`.
4. Inspect the sink log: no new POST references **D**; the total stays at the
   two normal runs from cases 1 and 3 (**B** and **E**).
5. Create a second schedule with the same template, cron `* * * * *`, and
   `task_params` without `silent` (or `silent:false`). Within a minute it starts
   a normal task; that task produces a sink POST. Delete/disable both schedules
   afterwards so no further runs fire.

## 5. Remote runner path

With a remote runner registered and connected to the stand (or
`use_remote_runner: true` plus a default runner), repeat case 1 against
**Silent Two Run**: start one silent run **R1** and one normal run **R2**.

- Both tasks are dispatched as jobs (`GET /api/runners` state shows the jobs;
  the runner executes `ok.sh`). The job document handed to the runner contains
  the task with `"silent":true` for R1 (the runner does not send alerts).
- Both reach `success` on the server after the runner's progress report
  (`POST /api/runners/.../tasks` progress is the path that calls
  `TaskRunner.SetStatus`).
- The sink receives exactly one POST, for **R2**; none for **R1**.
- A duplicate terminal progress batch for R1 (same final status replayed by
  the runner) changes nothing: the runner report handler discards updates for
  an already-finished task and the send-time gate
  (`TaskRunner.shouldSkipStatusAlert`, unit-covered by
  `TestSilentRun_SlackAlertNeverSentOnRepeatedTerminalCalls`) suppresses every
  dispatch for a silent task on every call.

## 6. Audit records distinguish the quiet runs

After cases 1–4, call `GET /api/audit/events` as the owner (newest page is
enough for this suite). For each task letter **A–E** find the two events whose
`target.type` is `"task"` and `target.id` is the task ID:

| Task | `event_code` / `action` | Metadata expectations |
| --- | --- | --- |
| A | `task.execution` / `create` | `trigger:"api"`, `template_id:<T1>`, `silent:true` |
| A | `task.execution` / `complete` | `result:"success"`, `silent:true` |
| B | `task.execution` / `create` | `trigger:"api"` and no `silent` key |
| B | `task.execution` / `complete` | `result:"success"` and no `silent` key |
| C | `task.execution` / `create` | `silent:true` |
| C | `task.execution` / `complete` | `result:"error"`, `silent:true` |
| D | `task.execution` / `create` | `trigger:"schedule"`, `schedule_id:<S>`, `silent:true` |
| D | `task.execution` / `complete` | `result:"success"`, `silent:true` |

The audit page in the UI (if the build exposes it) shows the same events with
the metadata; the quiet runs are therefore auditable even though their alerts
were suppressed. A direct SQLite cross-check (`select id,status,silent from
task where id in (...)` and
`select silent from project__task_params where id=<S task_params_id>`) matches.

## 7. Permission boundary and API rejection

1. Add a user **reader** with the built-in **Guest** project role (no
   `CanRunProjectTasks`) and sign in as that user in a separate session.
   `POST /api/project/P/tasks` with `{"template_id":<T1>,"silent":true}` returns
   `403`; the task history set for project **P** is unchanged (no task created).
   The silent option grants no new permission — starting a task still requires
   run permission.
2. As the owner, post a malformed flag:
   `POST /api/project/P/tasks` body
   `{"template_id":<T1>,"silent":"yes"}` with `Content-Type: application/json`.
   Expected `400` (JSON/bool binding error); no task is created. A valid
   `silent` value is only JSON boolean `true`/`false`.
3. Leave no run behind: stop any still-running task and delete or disable the
   schedules created in case 4.
