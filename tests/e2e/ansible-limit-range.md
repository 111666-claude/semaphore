# Numeric ranges in the Ansible limit

> Draft: not yet executed against a stand built from the branch. The expected
> results come from the unit tests in `services/tasks/limit_*_test.go`.

Run the cases in order on one project. The letters A–D stand for task IDs recorded during the
suite; never hard-code an ID, read it from the task log URL (`?t=`) and refer to it by letter.

## Fixture

Use the English UI on a stand built from the PR branch, with a local runner that has
`ansible-playbook` and can reach localhost over SSH. Sign in as the project owner.

1. Create a static YAML inventory named **Nine hosts** with exactly these nine enabled hosts,
   three groups of three:

   | Group | Hosts |
   | --- | --- |
   | `web` | `web01.example.com`, `web02.example.com`, `web03.example.com` |
   | `app` | `app01.example.com`, `app02.example.com`, `app03.example.com` |
   | `db`  | `db01.example.com`, `db02.example.com`, `db03.example.com` |

   Point every host at the local machine with the host variable
   `ansible_connection: local` so no remote machine is needed.
2. In the template repository add `site.yml`, a playbook over `all` that prints the inventory
   host name (`ansible.builtin.debug: msg: "{{ inventory_hostname }}"`).
3. Create an Ansible template named **Range limit** on that repository and inventory, playbook
   `site.yml`. Tick **Allow override limit**.
4. Default wait rule: wait for the task status to stop changing, timeout two minutes. On timeout
   record the status and the last 20 task-log lines as the failure.

## 1. A range on the template expands to every host it names, not only the ends

1. Edit **Range limit**, put one limit chip `web[01:03].example.com`, and save.
2. Start a task without changing the limit. Record its ID as **A**.
3. Wait for A to reach `success`.
4. Open the task log. The debug line of each of `web01.example.com`, `web02.example.com` and
   `web03.example.com` appears once. `app01.example.com` and `db01.example.com` do not appear.
5. In the task details, the rendered limit is the three explicit host names joined by commas; no
   square bracket reaches the `ansible-playbook` command line.

## 2. A manual override expands with the same rules

1. Start a task from **Range limit**, replace the limit with one chip `db[01:02].example.com`.
   Record its ID as **B**.
2. Wait for B to reach `success`.
3. The task log shows `db01.example.com` and `db02.example.com` only, each once. No `web` or
   `app` host appears.

## 3. An out-of-range expression is rejected before the playbook runs

1. Start a task with one limit chip `web[01:09].example.com`. Record its ID as **C**.
2. C reaches `error` (never `success`). Its log names the hosts the inventory does not define,
   starting with `web04.example.com`, and quotes the rejected pattern `web[01:09].example.com`.
3. The log contains no play recap and no debug line of any host: `ansible-playbook` never started.
4. Repeat with a malformed chip `web[09:01].example.com` (end before start). The task reaches
   `error` with a message saying the end of the range must not be smaller than its start, and
   again no play recap.

## 4. Plain host and group patterns keep working

1. Start a task with one limit chip `web` (the group name). Record its ID as **D**.
2. Wait for D to reach `success`. The log shows the three `web*.example.com` hosts only.
3. Start another task with one chip `web01.example.com`. It succeeds and its log shows exactly
   that one host.
4. Start a task with no limit chips. It succeeds and its log shows all nine hosts.
