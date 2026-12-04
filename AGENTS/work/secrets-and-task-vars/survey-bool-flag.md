# Boolean flag survey variables (`type: "bool"` + `flag`)

Added 2026-12-05 on snapshot `bfd2e119` (uid484 task): a validated boolean survey parameter
that maps a checkbox to a **declared CLI flag** for shell-family templates (the motivating case is
a Python script whose `--dry-run` presence decides whether it writes). The prompt:
`tests/e2e/python-bool-flag-survey.md` (draft, not run on a stand; the automated argv check below
is the executed evidence).

## Contract

- New `db.SurveyVarType` `SurveyVarBool = "bool"` and new `SurveyVar.Flag string`
  (`json:"flag,omitempty" backup:"flag"`). The flag is metadata on the template variable, never a
  user-supplied string.
- Delivery (one place, `services/tasks/survey_flag.go` + `getShellArgs` in
  `services/tasks/local_executor.go`): for each bool var in template order, resolve the effective
  boolean from the merged task variables (`getEnvironmentExtraVars` map = template variable-group
  JSON overlaid by `task.environment` overrides + survey secrets), falling back to
  `DefaultValue`, then `false`. Enabled → append **exactly** `v.Flag` as one argv element; disabled
  → append nothing (never `--flag=false`). Bool vars are skipped by the legacy `NAME=value` loop,
  so the answer never leaks as `dry_run=...`.
- Precedence: run value (UI checkbox / API `environment` JSON, bool or `"true"/"false"/1/0/yes/no/on/off`)
  → template `default_value` (`"true"`/`"false"` string per the existing default codec) → off.
  This server-side default resolution is specific to bool flags; other types still rely on the
  forms filling defaults (issue #2244 remains open — see `schedule-survey-defaults.md`).
- The server-local executor and the remote runner run the same `LocalExecutor`
  (`LocalExecutorProvider.NewExecutor`; `JobData.Template` carries the full `SurveyVars` JSON and
  `JobData.Environment` the merged env), so default/API/runner behaviour is identical by
  construction.
- Validation (`db.ValidateSurveyVar` → `SurveyVarBool` case, called by `Template.Validate` and
  `ValidateWorkflowSurveyVars`): `Flag` is required and must match
  `^-{1,2}[A-Za-z0-9][A-Za-z0-9_-]*$` (`db.ValidateSurveyFlag`) — one safe option token; spaces,
  `=`, quotes, paths and shell metacharacters are rejected, so a flag cannot be a command fragment.
  `target: "env"` is rejected for bool (delivery is CLI-flag-only). A scalar default must parse via
  `db.ParseSurveyBool`. The executor re-validates the flag and errors on unparseable run values
  (fail closed; task fails with a `survey variable "..."` log).
- Old types (`""`, `int`, `enum`, `text`, `select`, `secret`) keep every old rule; the change only
  adds a branch and skips bool names in the shell arg loop. Ansible/Terraform/agent arg builders
  are untouched (a bool var there still rides the extra-vars/`-var` map as a JSON bool if present).

## UI / API / docs

- `web/src/components/SurveyVars.vue`: new **Boolean flag** type option; a **CLI flag** text field
  with the same regex rules (form rules + `saveVar` backstop + `isValidSurveyFlag`); the target
  select is disabled for bool and reset on type pick; the default control is a switch writing
  `"true"`/`"false"`; list chips show the flag suffix. Type-change reset moved from a
  `watch('editedVar.type')` to the type select's `@update:model-value` (`onSurveyTypeChange`) so
  opening an existing bool variable no longer wipes its saved default (the watcher fired on
  `editVar` load and reset the seed).
- `web/src/components/TaskForm.vue` (Run dialog): `v-checkbox` for bool + `normalizeBoolValues`
  after the default merge.
- `web/src/components/SurveyFields.vue` (shared by `TaskParamsForm` schedules/workflow nodes and
  `WorkflowRunDialog`): checkbox + `normalizeBoolFields` in `created`/`value` watch, converting
  string defaults (the `"false"` truthiness trap) to real booleans in the owner's object.
- i18n keys added to `web/src/lang/en.js` only, per the survey-target convention (other locales
  fall back to English; the help-translations title test passes because the new doc heading is
  `CLI flag`, the English fallback of `survey_var_flag`).
- `api-docs.yml` `TemplateSurveyVar`: `bool` in the type enum + `flag` property + default note.
- In-app help: `web/src/help/dialogs/survey-variable.md` gained the `## CLI flag {#surveyVarDialog-flag}`
  section and a bool bullet in Type; the same anchor section was mirrored into all 15
  `survey-variable.<locale>.md` (structural parity required by `web/vite/help/plugin.mjs`
  `checkTranslation`; prose stays English). `surveyVarDialog-flag` was appended to the `skip:`
  list of `template.md` and all 15 `template.<locale>.md` (the field is documented by the
  survey-variable doc, exactly like the other dialog fields). The help parser forbids `###`
  headings — use bold lead-ins inside a `##` section.
- The external docs clone (`/docs`, gitignored separate repo per `../../../../AGENTS/memory/MEMORY.md`)
  was not present in this snapshot; the user guide `docs/docs/user-guide/task-templates/survey-vars.md`
  should get a Boolean flag section when the docs clone is available.

## Verification executed

- `go test ./db/ -run 'Survey|ValidateSurvey|ParseSurveyBool|TemplateValidate'` — new
  `db/survey_flag_test.go` (flag token table incl. injection fragments, bool validation, JSON
  round-trip, parser).
- `go test ./services/tasks/ -run 'TestGetShellArgs_BoolFlagSurvey|TestShellPython_BoolFlag' -v`
  — `services/tasks/survey_flag_test.go`: 14 arg-table cases plus a **live** check that builds the
  real args and runs `db_lib.ShellApp` (AppPython → `python3`) against a temp fake
  `record_argv.py` that records `sys.argv[1:]` as JSON. Recorded argv:
  true→`["--dry-run"]`; false→`[]`; omitted+default true→`["--dry-run"]`; omitted+default
  false/no default→`[]`; API false over true default→`[]`; API true over false default→
  `["--dry-run"]`. Illegal flag fails `getShellArgs` and no recorder process runs.
- Full packages green: `go test ./db/ ./db_lib/ ./services/tasks/ ./services/project/ ./api/projects/`
  (the last with `-run 'Template|Survey|Backup'`); `go build ./...` and `go vet` clean; gofmt clean.
- Frontend (Node 22 from `~/tools/node22`; the default Node 20.18 breaks vitest 5 / rolldown and
  the jsdom ESM chain; the rolldown linux binding had to be installed explicitly because `npm ci`
  skipped the optional native dep): `vitest run` → **2506 passed**, including 11 new cases in
  `tests/unit/survey-vars.spec.js` and `survey-fields.spec.js`; `npm run build` (Node 22) succeeds
  (help plugin parity + Vue compile). Build side effects reverted: `api/public/.gitkeep` deleted
  by the build restored; `web/package-lock.json` churn from the binding install reverted.

## Follow-ups / traps

- Pro container executors (`pro_impl/services/tasks/containerexec`, Docker/K8s) render their own
  `sh -c` argument lists and do not call `getShellArgs`; the real `pro_impl` clone is absent from
  this snapshot (`pro/` here is the always-failing OSS stub provider). A Pro runner configured
  with the docker/k8s executor needs the same flag injection there (the JobData.Template already
  carries `flag`). The default and only testable runner executor here is `local`, which shares
  `LocalExecutor`.
- Launch-time survey *value* validation for the new type (reject `"maybe"` at `POST /tasks` with
  400 instead of failing the run) is not added; this snapshot has no per-value survey validation
  at launch for any type (the `feat/survey_vars_validation` commits on other refs are not in HEAD).
- No commit was made by the agent; the harness collects the working tree (its `copy_project.py`
  excludes `.git`/`node_modules`).
