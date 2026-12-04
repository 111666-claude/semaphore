# Allowed inventory sets on templates

Run the cases in order on one fresh project. The suite proves that a template with an explicit
allowed-inventory set refuses every other inventory at task creation, while templates without a set
keep every inventory selectable, including an old schedule created before the restriction existed.

## Fixture

Use the English UI on a stand with a local runner. Sign in as the project owner.

1. Create a project repository containing one playbook `site.yml` with body

   ```yaml
   - hosts: all
     gather_facts: false
     tasks:
       - ansible.builtin.debug:
           msg: "running on {{ inventory_hostname }}"
   ```

   and register the repository in the project.
2. Create two static Ansible inventories in the project:

   | Name | Inventory text |
   | --- | --- |
   | **test-inv** | `[web]\nlocalhost` |
   | **prod-inv** | `[web]\nprod-host.example.org` |

   Record their IDs from the inventory page URLs as **I-test** and **I-prod**.
3. Create two Ansible task templates, both using the repository and playbook `site.yml`:

   | Template | Default inventory | Allowed inventories |
   | --- | --- | --- |
   | **Restricted** | test-inv | test-inv only |
   | **Legacy** | test-inv | leave the field empty |

   On **Restricted**, open **Allowed inventories**, select only **test-inv** and save. Re-open the
   template and verify the field still shows only **test-inv**. On **Legacy**, verify the
   **Allowed inventories** field is empty after saving.
4. Create an active cron schedule **old-nightly** on **Legacy** that runs every minute, whose task
   params override the inventory to **prod-inv**. Record its ID as **S-old**.

## 1. The run dialog offers only the allowed set

1. Open the task dialog of **Restricted**. The inventory autocomplete lists only **test-inv**;
   **prod-inv** is absent.
2. Open the task dialog of **Legacy**. The inventory autocomplete lists both **test-inv** and
   **prod-inv**.
3. Close both dialogs without starting a task.

## 2. A direct API call to the production inventory is rejected

1. As the project owner, call the task API of **Restricted** with the production inventory id:

   ```bash
   curl -sS -X POST "$STAND/api/project/<project ID>/tasks" \
     -H "Content-Type: application/json" -H "Cookie: $SESSION" \
     -d '{"template_id":<Restricted template ID>,"inventory_id":I-prod}' -w '\n%{http_code}\n'
   ```

2. The response is HTTP `400` and its error text contains `allowed inventory set`. No new task
   appears on the **Restricted** history page.
3. Repeat the call with `"inventory_id":I-test`. The response is HTTP `201` and the new task runs
   (or queues) successfully.

## 3. A schedule is rejected when its inventory leaves the allowed set

1. Create a new schedule on **Restricted** with task params overriding the inventory to
   **prod-inv**. Saving the schedule fails with an HTTP `400` whose error text contains
   `allowed inventory set`; no schedule is created.
2. Create the same schedule with **test-inv**. It is saved and can be activated. Delete it again so
   it does not fire during the rest of the suite.

## 4. The old schedule of an unrestricted template keeps working

1. Wait for the next minute boundary. **S-old** on **Legacy** starts a task.
2. Open the task and confirm it ran with **prod-inv** as its effective inventory. The legacy
   template's empty allowed set did not block the override saved before the feature existed.

## 5. Removing an inventory from the set cannot be bypassed at run time

1. Edit **Restricted** so its allowed set still contains **test-inv** (no change needed), then start
   a task through the UI and confirm it succeeds.
2. Using the API, attempt again to start **Restricted** with `inventory_id=I-prod` (case 2). It is
   still rejected with HTTP `400`.
3. Delete **prod-inv** from the project after removing it from every template that references it.
   The junction rows of **Restricted** are unaffected: re-opening the template shows
   **test-inv** in its allowed set, and a task started without an inventory override still runs with
   the default **test-inv**.

## 6. Clearing the restriction restores the legacy behaviour

1. Edit **Restricted**, remove every entry from **Allowed inventories** and save. Re-open the
   template and confirm the field is empty.
2. Start a task of **Restricted** through the API with `inventory_id=I-test`; it is accepted with
   HTTP `201`. The template is now unrestricted and every project inventory is selectable again.
