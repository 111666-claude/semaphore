# Workflow inputs — upstream outputs as downstream extra vars

Draft — not yet executed against a stand (the workflow engine ships in the Pro
build, which this checkout cannot compile). Every expected result below is
derived from the code; replace the expected task-log lines with the observed
ones on the first real run.

Run cases 1–6 in order against one workflow; case 7 stands alone. Letters A–C
are workflow run IDs, recorded during the run. Never hard-code a task ID:
click the node, read the id from the task log URL (`?t=` / `&t=`) and refer to
it by a letter.

## Fixture

English UI, Workflows-enabled stand, local runner, project owner signed in,
Pro build of the PR branch. Same repository and local inventory for every
template. Keep task history for the whole suite.

1. Add an Ansible playbook `produce.yml` that writes a fixed build version with
   `set_stats` and a second playbook `consume.yml` that fails unless the
   variable arrived with the expected value. Add a Bash script `branch.sh`
   that writes its argument into the outputs file.

   | File | Body |
   | --- | --- |
   | `produce.yml` | `- hosts: local`<br>`  gather_facts: false`<br>`  tasks:`<br>`    - ansible.builtin.set_stats:`<br>`        data:`<br>`          build_version: "{{ wf_build_version \| default('unset') }}"` |
   | `consume.yml` | `- hosts: local`<br>`  gather_facts: false`<br>`  tasks:`<br>`    - ansible.builtin.debug:`<br>`        var: build_version`<br>`    - ansible.builtin.assert:`<br>`        that: build_version == expected_version`<br>`        fail_msg: "expected {{ expected_version }}, got {{ build_version | default('undefined') }}"` |
   | `branch.sh` | `#!/bin/bash`<br>`set -euo pipefail`<br>`printf '{"build_version":"%s","branch_marker":"%s"}' "$1" "$2" > "$SEMAPHORE_OUTPUTS_FILE"` |
   | `show_args.sh` | `#!/bin/bash`<br>`printf 'ARGS:%s\n' "$*"` |

2. Create templates: **Produce A** (`produce.yml`, text survey `wf_build_version`),
   **Produce B** (same), **Consume** (`consume.yml`, text survey `expected_version`),
   **Branch A** and **Branch B** (`branch.sh`), **Show args** (`show_args.sh`),
   **Failer** (`branch.sh` with an `exit 1` line added before the write),
   **Standalone** (`show_args.sh`).
3. Create workflow **Input hand-off**, start version `1.0.0`, no survey
   variables. Save this graph as revision 1.

   | From | Edge condition | To |
   | --- | --- | --- |
   | Branch A | On success | Show args |
   | Branch B | On success | Show args |
   | Produce A | On success | Consume |
   | Produce B | On success | Consume |
   | Failer | On failure | Consume |

Default wait rule: a node must reach the stated state within two minutes on an
idle runner; on timeout record run status and the last task log as the failure.

## 1. Two parallel branches deliver fixed values and the shared key has one winner

1. Start the workflow. Record the run as **A**. Set Branch A args to `v-A-100 A`
   and Branch B args to `v-B-200 B` when their nodes start (or bake them into
   the node's static parameters). Set Produce A's `wf_build_version` to
   `v-A-100`, Produce B's to `v-B-200`, and Consume's `expected_version` to
   `v-B-200`.
2. Wait for A to reach `success`.
3. Open the **Show args** task log. It contains `ARGS:` with both
   `branch_marker=A` and `branch_marker=B`, and exactly one
   `build_version=...` entry equal to `build_version=v-B-200` — the task of the
   branch created latest (the higher task id) wins the shared key; the log names
   the winning task and says the other branch also produced the key, without
   printing either value outside the `ARGS:` line the script itself emitted.
4. Open the **Consume** task log. The `assert` task passes and the `debug`
   task prints `build_version: v-B-200`.

## 2. A failed parent contributes nothing

1. On run A open the **Failer** node and its downstream **Consume** task. The
   Failer task ends in `error`; the `on_failure` edge still starts Consume.
2. The Consume task log contains no line naming a Failer output; its
   `build_version` still comes from Produce A or Produce B and the assert from
   case 1 still holds. A failed task's outputs never appear among the
   `Workflow inputs:` lines.

## 3. An unfinished parent contributes nothing

1. Edit the workflow: insert a new Bash node **Slow** (`sleep 600`, writes
   `build_version` to the outputs file at the end) with an `on_success` edge
   into **Show args**. Save as revision 2 and start a run, recorded **B**.
2. While Slow is still `running`, open the **Show args** task as soon as it
   starts (the two original branches finish first). Its `ARGS:` line carries
   the Branch A/B values only; there is no output named from Slow.
3. Stop run B. Slow ends `stopped`; no later task shows a Slow output.

## 4. Values of another run never mix in

1. Start the workflow again with Branch A args `v-A-999 A` and Branch B args
   `v-B-999 B`; record the run as **C**. Wait for `success`.
2. Open the **Show args** task of run A again. Its log still shows
   `build_version=v-B-200` — run C's values did not overwrite it.
3. Open run C's **Show args** task. It shows `v-B-999`, never `v-B-200` from
   run A. Inputs are scoped by `workflow_run_id`.

## 5. Values never reach the ordinary task log

1. On a throwaway copy of the workflow, make Branch A write the document
   `{"values":{"token":"abc123"}}` to its outputs file and run the workflow once.
2. The downstream **Show args** task receives `token=abc123` (the script's own
   `ARGS:` line proves delivery). Every Semaphore-emitted `Workflow inputs:`
   line names the output key and its source task only; the string `abc123`
   appears nowhere else in the task log, the run panel or the server log.
   If the producer document additionally carries
   `"sensitive":["token"]`, the log line for `token` also carries the
   `[sensitive]` label and still never prints the value.

## 6. Standalone tasks and old template parameters keep their behaviour

1. Run the **Standalone** template directly from the template page (not from a
   workflow). Its log shows the arguments the template/task defined and no
   `Workflow inputs:` line; `SEMAPHORE_OUTPUTS_FILE` is absent from its
   environment (`env | grep SEMAPHORE_OUTPUTS_FILE` prints nothing).
2. Start any pre-existing template with variable groups and survey answers.
   The values reach the task exactly as before this change, and a survey
   variable of type **Secret** of the same name as an upstream output keeps the
   secret value, never the output.

## 7. The set_stats producer itself is the downstream consumer's only source

This case stands alone.

1. Create workflow **Chained set_stats**: node **Build** runs `produce.yml`
   with `wf_build_version = 7.3.1`, node **Ship** runs `consume.yml` with
   `expected_version = 7.3.1`, connected by one `on_success` edge.
2. Start a run and wait for `success`. Ship's log shows
   `build_version: 7.3.1` and a passing assert; its `Workflow inputs:` line
   names Build's task as the source.
3. Re-run the run with **Whole workflow** after changing Build's survey answer
   to `7.3.2` and Ship's expectation to `7.3.2`. Both tasks run again and the
   new run passes with `7.3.2`; the previous run's task still shows `7.3.1`.
