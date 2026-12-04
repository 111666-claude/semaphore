# Per-project syslog forwarding of task output

Status (2026-12-05): implemented in community code. Forwards the ordered output lines and one
terminal event of a project's tasks to optional, per-project syslog receivers (a SIEM). It is a
separate component from the global audit syslog exporter (`util.AuditConfig.Syslog`, Pro-only,
audit events only): a project target can never touch the audit stream.

## What it does

- A project owns zero or more `project__syslog_target` rows (table added in migration v2.21.11).
  Each target is network-only: `network` (tcp/tls/udp), `address` host:port, optional tag, TLS
  CA file and server name, plus bounded line/queue/retry settings. No credential is stored;
  TLS authenticates the receiver, and an address containing `@` is rejected at validation.
- `services/syslogforward` runs one `targetWorker` per enabled target. Every worker has its own
  bounded FIFO (`max_queue_events`) and its own dialer, so an unreachable receiver blocks only
  that target's queue — other projects and the audit stream keep running.
- Messages are RFC 5424 over the chosen transport. Structured data carries the stable task
  identity (`project_id`, `task_id`, `template_id`, `seq`, `event`, optional `status`/`alias`);
  the MSG section is the output line or a terminal summary.
- One sequence number per event, shared across all targets of the project, gives the receiver a
  total order even if frames arrive out of order.

## Where it hooks the task pipeline

- Output: `TaskPool.writeLogs` forwards each record only **after** `InsertTaskOutputBatch`
  succeeds, so a receiver outage can never fail a task or change its stored log. Both local
  tasks and remote-runner tasks reach this point: the runner progress endpoint re-injects lines
  through `TaskRunner.LogWithTime`, which feeds the same `pool.logger` batcher.
- Terminal: `TaskRunner.finishRun` is the single completion point shared by the local deferred
  path and `FinalizeRemoteTask` (cluster-deduped by `state.TryFinalize`, Redis SETNX in HA), so
  the terminal event is emitted once across the cluster.

## Bounded delivery, retries and traceability

- Sending is non-blocking to the task pipeline. A full queue head-drops the oldest output and
  counts it; the terminal event gets one short bounded wait before it too can drop.
- A failed send retries the whole batch up to `retry_attempts` with capped exponential backoff
  (jitter stays inside the 30s cap), then drops the batch and moves on. Nothing retries forever.
- Every outcome is counted in Prometheus (`semaphore_syslog_forward_*`) and failures are logged
  with `context=syslog_forward` plus target/project ids — a receiver outage is traceable without
  the task log.

## Secret protection

- Semaphore itself never writes a secret into a task log. The forwarder adds value masking:
  `taskSecretProvider` loads the task-bound survey secrets and every attached environment's
  decrypted secrets on first use, and a `redactor` replaces each known value (and any
  `scheme://user:pass@host` URL credential) with `***` before serialization. The redactor is
  dropped when the task terminates; secret material never outlives the run.
- A secret lookup failure never stops forwarding — the URL-credential backstop still applies.

## Code map

- Model/store: `db/SyslogTarget.go`, `db/sql/syslog_target.go`, manager in `db/Store.go`,
  migration `db/sql/migrations/v2.21.11.{sql,err.sql}`.
- Service: `services/syslogforward/` (dialer, RFC5424 message, redactor, worker, service,
  Prometheus adapter).
- Task wiring: `services/tasks/syslog_forwarder.go` (pool seam + identity),
  `services/tasks/syslog_secret_provider.go`, hooks in `TaskPool.writeLogs` and
  `TaskRunner.finishRun`; setter `TaskPool.SetSyslogForwarder`.
- API: `api/projects/syslog_targets.go`, routes under `/project/{id}/syslog_targets` in
  `api/router.go`, audit kinds `resource.syslog_target/*`.
- Bootstrap: `cli/cmd/root.go` constructs the service after the TaskPool and injects it.

## Not in scope / deliberate choices

- Not included in project backup/restore: a target is environment-specific (receiver address,
  CA path), and the table is not referenced by `BackupFormat`, so it is simply not exported.
- No global config-file option; targets are per-project data managed through the project API.
- UI page not added in this pass — the REST API and audit events are complete; a Vue management
  screen under project settings is the natural follow-up.
