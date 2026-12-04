# Python boolean flag survey parameter

How to run the suite: the cases are ordered and share the fixture in `## Fixture`; run them in
order on one stand. Letters stand for recorded ids/paths: `P` = project id, `R` = repository id,
`T` = template id, `U` = id of the `task_runner` user, `A` = the absolute path of the recorder
`argv.log` after the first run. Never hard-code ids: record them from the API responses and use
the letters.

Status: **draft** — written from the code and checked by the automated
`services/tasks/survey_flag_test.go` (`TestShellPython_BoolFlag_RecordedArgv`, which runs the real
`getShellArgs` + `python3` + a argv-recording fake script for true/false/default/override and
`TestShellPython_BoolFlag_IllegalFlagNeverRuns`), but the Markdown cases below were **not** run
against a live stand in the session that wrote them.

## Fixture

Environment the result depends on:

- Semaphore built from the branch that adds survey type `bool` with the `flag` field (community
  edition is enough; no Pro feature).
- UI language: English (labels quoted below are the English ones).
- Runner: the built-in local executor on the stand host; `python3` on `PATH` (the Python app
  runs `python3 <playbook>`). For case 7 a second registered runner with the local executor and
  `python3` is used.
- Roles: `owner` (or instance admin) for setup; a project member with the built-in
  **Task Runner** role (`task_runner`, permission bit `CanRunProjectTasks` only) for the boundary
  case.
- All data is built from an empty project. No external service.

1. Start a stand from the branch (recipe: `AGENTS/memory/ui-stands.md`; local stands usually on
   port 3100). Sign in as the owner.
2. On the runner host create the recorder repository directory and script (the script appends one
   JSON line with `sys.argv[1:]` to `argv.log` in its own working directory):

   ```bash
   mkdir -p /tmp/bool-flag-repo && cd /tmp/bool-flag-repo
   cat > record_argv.py <<'PY'
   import json, os, sys
   with open("argv.log", "a", encoding="utf-8") as f:
       f.write(json.dumps(sys.argv[1:]) + "\n")
   PY
   git init -q && git add record_argv.py && git -c user.email=a@b.c -c user.name=a commit -qm record
   ```

   The repository is added to Semaphore as a **local** repository with URL `/tmp/bool-flag-repo`
   (a URL starting with `/` is treated as a local path; the task runs in that directory).
3. Create the project `Bool Flag Demo` via the UI or `POST /api/projects`; record `P`.
4. Create the repository via `POST /api/project/<P>/repositories` with
   `{"name":"argv-recorder","git_url":"/tmp/bool-flag-repo","git_branch":"master"}`
   (use `main` if that is the branch `git init` created); record `R`.
5. The default wait rule for every task: poll `GET /api/project/<P>/tasks/<task id>` until
   `status` is `success` or `failed`, timeout 120 s. On timeout record the status and the tail of
   the task log and stop. A failed task is a failure of the case unless the case explicitly
   expects rejection.
6. Read `argv.log` as JSON lines; each line is one invocation's argv after the script path. Clear
   the file (`: > /tmp/bool-flag-repo/argv.log`) before each case that checks argv so lines map
   one-to-one to the case. Record `A=/tmp/bool-flag-repo/argv.log`.

The template under test (create it in case 1 through the UI so the editor's new control is
exercised; the API shape is given for the rejection cases):

- Name `Python Dry Run`; app **Python**; repository `argv-recorder`; entry point
  `record_argv.py`.
- Survey variable 1: Name `dry_run`, Title `Dry run`, Type **Boolean flag**, CLI flag
  `--dry-run`, Default checked = off.
- Survey variable 2 (legacy type, control): Name `output`, Title `Output`, Type **String**,
  Default value `report.txt`.

## 1. Checking the checkbox appends exactly the declared flag

1. Open **Templates** → **New Template**, fill the fixture values, add the two survey variables
   as above, save. Expected: the template is saved (`200`/`201`); the variable chip in the list
   shows `Dry run` with the mono suffix `--dry-run`; no error. Record `T`.
2. Open **Run** for the template. Expected: the survey shows a checkbox labelled **Dry run**
   (unchecked) and a text field **Output** pre-filled with `report.txt`.
3. Tick **Dry run**, leave Output as is, start the task. Expected: task reaches `success`; the
   task log shows the command containing `record_argv.py --dry-run output=report.txt`
   (survey/argument order may vary for the legacy `NAME=value` part, but `--dry-run` is a standalone
   token).
4. Read the last line of `A`. Expected JSON array contains `"--dry-run"` exactly once and contains
   no element `dry_run=true` / `dry_run=false`.

## 2. Unchecking omits the flag completely

1. Clear `A`. Run the template again with **Dry run** unticked (Output default).
2. Wait for `success`; read the last line of `A`. Expected: the recorded argv is
   `["output=report.txt"]` (the legacy string variable still uses the old `NAME=value` rule) and
   contains no `--dry-run` and no `dry_run=` element.

## 3. The template default checked state is applied when the dialog is untouched

1. Edit template `T`: set the **Dry run** default switch to on (the dialog's **Default checked**
   switch), save. Expected: save succeeds; re-opening the variable dialog shows the switch on and
   the stored `default_value` is `"true"` (`GET /api/project/<P>/templates/<T>` shows
   `survey_vars[0].default_value == "true"` and `flag == "--dry-run"`).
2. Clear `A`. Open Run, do not touch the checkbox (it is pre-checked), start the task.
3. Wait for `success`; read `A`. Expected: argv contains `"--dry-run"`.
4. Set the default back to off for the remaining cases.

## 4. API override wins over the default (true and false)

1. With the default off, clear `A` and create a task directly:
   `POST /api/project/<P>/tasks` with
   `{"template_id":<T>,"environment":"{\"dry_run\":true}"}` (authenticate as owner).
   Expected: `201`; the task succeeds; the recorded argv contains `"--dry-run"`.
2. Clear `A`; create another task with
   `{"template_id":<T>,"environment":"{\"dry_run\":false}"}`.
   Expected: `201`; success; the recorded argv has no `--dry-run`.
3. Change the template default to `"true"` (PUT the template with `survey_vars` carrying
   `default_value:"true"`, keeping `flag:"--dry-run"`), clear `A`, create a task with
   `environment":"{\"dry_run\":false}"`. Expected: the explicit API `false` wins; argv omits the
   flag.
4. With the same `"true"` default, create a task with no `environment` field at all. Expected:
   success; the server-side default resolution appends `"--dry-run"` (this is the
   API/schedule path where the Vue form never filled defaults).

## 5. Missing value with no default means off (the 缺省 case)

1. Ensure the `dry_run` variable has no `default_value` (or `"false"`), clear `A`, create a task
   via API with `{\"template_id\":<T>}` and no environment.
2. Expected: task succeeds; recorded argv contains no `--dry-run`.

## 6. An illegal flag fragment is rejected at template save

1. As owner, POST `/api/project/<P>/templates` with a Python template whose bool variable declares
   `"flag":"--dry-run; rm -rf /"`:

   ```json
   {
     "name": "Bad Flag",
     "app": "python",
     "repository_id": <R>,
     "playbook": "record_argv.py",
     "survey_vars": [
       {"name": "dry_run", "title": "Dry run", "type": "bool", "flag": "--dry-run; rm -rf /"}
     ]
   }
   ```

   Expected: `400` with an error body whose message contains `invalid` and names the flag rule
   (`single CLI option`). No template is created (`GET /api/project/<P>/templates?search=Bad%20Flag`
   returns no such template).
2. Repeat with `--dry-run=true`, `"--dry run"`, and `""` (missing flag). Expected each: `400`;
   the empty-flag case message names `flag`.
3. In the UI editor, open the variable dialog for a bool variable, type `--dry-run; echo x` in
   **CLI flag**, press Save in the dialog. Expected: the form blocks save with the inline
   `Flag must be a single CLI option like --dry-run ...` message and the variable is not added to
   the list.

## 7. Remote runner delivers the same argv

1. Register a second runner on the stand host (or a second host) with the local executor and
   `python3`, tagged so the template targets it (runner tags / the project runner setting the stand
   uses); wait until it is online (`GET /api/runners` shows it active).
2. Clear `A`; run template `T` with **Dry run** checked and ensure the task is dispatched to the
   remote runner (the task record's `runner_id` is the second runner; the task log is streamed
   back).
3. Wait for `success`; read the recorder log **on the runner host** (`A` if same host). Expected:
   the recorded argv is `["--dry-run", "output=report.txt"]`-shaped with the flag present — the
   runner received the whole template including `survey_vars[].flag` in `JobData` and runs the same
   `LocalExecutor` argument builder.
4. Repeat unchecked on that runner; expected argv omits `--dry-run`.

## 8. Permission boundary: task runner cannot declare the flag

1. As the owner, add the second user to project `P` with the built-in **Task Runner** role
   (`task_runner`); record `U`. Sign out and sign in as that user.
2. `POST /api/project/<P>/templates` with the valid fixture payload (case 1 body). Expected:
   `403` (the route requires `CanManageProjectResources`, which `task_runner` does not hold).
3. `PUT /api/project/<P>/templates/<T>` adding/changing the flag. Expected: `403`.
4. The same user can still run template `T` (`POST /api/project/<P>/tasks` with
   `{"template_id":<T>,"environment":"{\"dry_run\":true}"}`) and the task succeeds with
   `--dry-run` recorded — running tasks is the `CanRunProjectTasks` permission.

## What must not change

- Variables of types `""` (String), `int`, `enum`, `text`, `select`, `secret` keep their previous
  delivery: shell/Python tasks still receive them as `NAME=value` arguments (select as a JSON
  array), env-target vars as process environment, Ansible/Terraform paths unchanged. The control
  variable `output` in every case above proves the legacy rule.
- A bool variable with target `env` is rejected at template save (`400`, message mentions
  `CLI flag`); the type is CLI-flag-only.
- A task with an unparseable bool answer (API sends `"maybe"`) fails at execution with a clear
  `survey variable "dry_run"` error instead of running with an arbitrary switch state.
