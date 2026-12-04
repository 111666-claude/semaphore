# Per-project syslog forwarding of task output

Run cases 1–6 in order; they share one project and two local syslog receivers. The letters A–C
stand for target IDs and task IDs recorded during the run. The suite is API-driven (no UI page
exists yet), so every step is an HTTP call with an authenticated session cookie or API token.

## Fixture

Environment: English UI, community build of the PR branch, local runner, one project owner
account. Two throwaway TCP syslog receivers run on the stand host. No external SIEM is needed.

1. Start two receivers that append every received frame to a file. Substitute free ports for
   `6514`/`6515`. Record the absolute paths as **R1** and **R2**.

   ```bash
   nc -lk 127.0.0.1 6514 > /tmp/syslog-r1.log &
   nc -lk 127.0.0.1 6515 > /tmp/syslog-r2.log &
   ```

2. Start a third port with nothing listening (record it as **DOWN**, e.g. `127.0.0.1:6999`) to
   exercise the unreachable-receiver path.
3. Sign in as the owner, create an empty project and record its ID as **P**. Create a Bash
   template with a local repository whose script prints a fixed line and exits 0.
4. Set `BASE=http://<stand>/api` and `AUTH` to a logged-in session cookie or an API token. All
   calls below send `-H "Cookie: $AUTH"` (or the token header).

Default wait rule: poll the task state until `status` is one of `success`, `error`, `stopped`,
with a two-minute timeout; on timeout record the current status and fail the case. Never wait on
a fixed duration except where the send itself is being observed.

## 1. Create two targets and confirm project scoping

1. `POST $BASE/project/P/syslog_targets` with body
   `{"project_id":P,"name":"siem-a","enabled":true,"network":"tcp","address":"127.0.0.1:6514"}`.
   Expect 201; record `id` as **A**.
2. Create a second target `siem-b` on port 6515; record its ID as **B**.
3. `GET $BASE/project/P/syslog_targets` returns both rows. `GET .../syslog_targets/A` returns
   only A.
4. Create a second project **P2**. `GET $BASE/project/P2/syslog_targets` returns an empty list,
   and `GET $BASE/project/P2/syslog_targets/A` returns 404 — targets never cross projects.
5. Reject bad input: a body with `address":"user:pw@host:514"` returns 400 mentioning
   `credential`; `address":"no-port"` returns 400 mentioning `host:port`.

## 2. The test-connection action distinguishes reachable and down receivers

1. `POST $BASE/project/P/syslog_targets/test` with the siem-a body returns 200
   `{"status":"reachable"}` and writes nothing to R1.
2. The same call with `address":"127.0.0.1:6999"` returns 502 with a `connection failed` error.
3. No task data is sent by either call (R1 stays empty).

## 3. A task's ordered output and one terminal event reach both receivers

1. Run the Bash template once and record the task ID as **T1**. Wait for `success`.
2. Within the send interval (well under a second for TCP on localhost), inspect R1 and R2. Both
   files contain the same number of frames for T1: every output line plus exactly one frame whose
   structured data has `event="task_terminal"` and `status="success"`.
3. Every frame carries `project_id="P"`, `task_id="T1"`, and a `seq` value. Reading the frames in
   file order, the `seq` values start at 1, increase by one per frame, and the terminal frame has
   the highest `seq`.
4. The terminal frame's PRI severity is informational (success). Re-run with a failing script and
   confirm the terminal frame then carries error severity and `status="error"`.

## 4. Project isolation — another project's traffic stays on its own receiver

1. In project P2 create one target pointing at a fourth receiver file **R3** on a new port.
2. Run a task in P2 (task ID **T2**) and wait for `success`.
3. R3 contains frames tagged `project_id="P2"` and `task_id="T2"`. R1 and R2 contain no frame
   with `project_id="P2"` and none of T2's output. R3 contains no frame from P or T1.

## 5. A down receiver is traced, retried and bounded, and does not affect others

1. In P create a third target `siem-down` with `address":"127.0.0.1:6999"`,
   `retry_attempts":2`, `max_queue_events":200`.
2. Run a task that emits at least 300 output lines, then wait for `success`.
3. R1 and R2 still receive the complete, ordered stream including the terminal event — the down
   target did not stall delivery to healthy receivers.
4. The server log contains `context=syslog_forward` warnings with `syslog_target_id` of the down
   target, a dial `connection refused` error and an
   `unreachable after 2 attempts; dropping ... event(s)` error. The Prometheus endpoint
   `/api/metrics` (or the configured metrics path) shows increasing
   `semaphore_syslog_forward_send_failures_total`, `..._connections_total{success="false"}` and
   `..._events_dropped_total` for that target.
5. Delete `siem-down`. Start a listener on 6999, run one more task, and confirm R1/R2 (and now
   the recovered receiver) each get exactly one terminal event for that task.

## 6. Secrets never leave the process

1. Add a survey variable of secret type named `db_password` to the template, default
   `s3cret-value-1234`, and make the script print `connecting with s3cret-value-1234`.
2. Run the task and wait for `success`.
3. In every receiver file, the string `s3cret-value-1234` never appears; the output frame instead
   contains `***`. A frame that includes a URL such as `https://deploy:hunter2@host/repo` shows the
   password replaced by `***` while the host remains readable.
4. The plaintext is still visible in the task's own stored log view only insofar as the task
   printed it — masking applies to the syslog copy, not the database copy.

## 7. A duplicated terminal completion is sent once

1. Configure only one receiver (disable B) and run a task T3 to `success`.
2. Count frames in R1 with `event="task_terminal"` and `task_id="T3"`: exactly one, even though
   the pool may finalize a remote task through more than one internal signal. The output frames
   preceding it keep a continuous `seq` run with no repeated number.

## Draft status

Not yet executed against a running stand in this pass — the equivalent behaviour is covered by
Go tests in `services/syslogforward` (two in-process TCP receivers, project isolation, terminal
de-duplication, secret masking, outage retry/drop) and `api/projects/syslog_targets_test.go`.
Run this document on a PR-branch stand before merging and replace the expected results with the
observed ones.
