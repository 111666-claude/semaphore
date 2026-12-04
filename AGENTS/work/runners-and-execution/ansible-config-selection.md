# Per-template ansible.cfg selection

Two Ansible templates of one repository can need different Ansible configuration
(galaxy servers, callback settings, SSH defaults), and Semaphore previously relied
only on Ansible's own discovery: `ansible.cfg` next to the playbook, `ANSIBLE_CONFIG`
of the environment, or `~/.ansible.cfg`. A template can now name a repository-relative
config file that replaces discovery for its tasks via `ANSIBLE_CONFIG`.

Status (2026-12-04): implemented for the local executor, which is the only executor
in the community build and the one both the server (local execution) and remote
runners (`LocalExecutorProvider`) run. Field `ansible_config` in
`AnsibleTemplateParams` (`db/Template.go`), persisted inside the existing
`task_params` JSON column, so no migration is needed.

## Decisions and why

- **Stored in `task_params`, not a new column.** It is an Ansible-only option like
  `galaxy_role_args` / `hide_dry_run`; the JSON field travels inside `JobData.Template`
  to a remote runner with no wire change, and old runners ignore the unknown JSON key
  (the template struct itself is unchanged on the wire).
- **Two-stage validation.** `db.ValidateRepositoryRelativePath`
  (`db/repository_path.go`) rejects absolute paths, Windows drive/UNC paths and any
  `..` escaping the root *lexically at template save*, before any checkout exists and
  regardless of the runner OS. `AnsiblePlaybook.resolveAnsibleConfig` checks the
  *actual checkout* right before the command is built: the file must exist, must not
  be a directory, and `filepath.EvalSymlinks` on both the root and the target rejects
  a symbolic link (including one in a parent directory) that leads out of the
  repository. The lexical check is repeated in `LocalExecutor.Prepare` as defence in
  depth for rows stored before the validation existed.
- **The env var is set in `AnsiblePlaybook.makeCmd`; a selection is authoritative.**
  A duplicate environment key has platform-dependent precedence — Python/Ansible and
  Windows `os/exec` take the last value, C the first — so when a template selects a
  config, every incoming `ANSIBLE_CONFIG` (variable groups, forwarded env) is stripped
  and the single validated file is emitted. When the template selects nothing, the
  task environment is passed through untouched: an `ANSIBLE_CONFIG` a variable group
  sets is part of Ansible's existing discovery and must keep working as before.
- **The path is never logged.** Production `LogCmd` implementations
  (`TaskRunner_logging.go`, runner `running_job.go`) pipe stdout/stderr only and never
  read `cmd.Env`. Error messages name the repository-relative path, never the
  server-side checkout root; an e2e test asserts the absolute path and the variable
  name do not appear in the captured log.
- **Symlink target uses the evaluated real path.** `ANSIBLE_CONFIG` receives the
  `EvalSymlinks` result, so even a symlink that stays inside the repository points
  Ansible at the resolved in-repo file, not a name another process could swap.

## Where the checks live

- `db/repository_path.go` — lexical validation, mirrored for the form in
  `web/src/lib/path.js`.
- `db/Template.go` — `AnsibleTemplateParams.AnsibleConfig` and `Template.Validate`.
- `db_lib/AnsiblePlaybook.go` — `resolveAnsibleConfig` and the `ANSIBLE_CONFIG`
  injection in `makeCmd`; `db_lib/AppFactory.go` passes the template value in.
- `services/tasks/local_executor.go` — lexical re-check in `Prepare`.
- Acceptance: `db_lib/ansible_config_e2e_test.go` drives the real `ansible-playbook`
  (skips when absent) with two mutually exclusive configs in one checkout, a
  discovery-only control, an out-of-repo symlink and absolute/`..` rejections.

## Open: Docker / Kubernetes executors (Pro)

⚠️ 2026-12-04: the Pro container executors in `pro_impl/services/tasks/containerexec`
were not updated because that module is not checked out in this worktree. They render
their own `sh -c` script and do not call `AnsiblePlaybook.makeCmd`, so a template's
`ansible_config` is currently ignored by container runs. The work to do there: resolve
the same relative path against the checkout *inside the container* after the repo is
cloned into the volume, reject missing/out-of-repo/escaping-symlink targets the same
way, and `export ANSIBLE_CONFIG=<absolute in-container path>` in the rendered script.
The lexical half already runs in `LocalExecutor.Prepare`, which the container
executors share for the prepare phase — verify that before adding a second copy.
