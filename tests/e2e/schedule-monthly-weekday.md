# Monthly Nth/last weekday schedules

Verifies the `monthly_weekday` schedule type: the first/last weekday of a month at a saved local
time in a saved IANA zone, the backend next-run preview, the Europe/London daylight-saving
behaviour, and persistence across a restart. Existing cron and run-once schedules keep working.

Use a fresh project for this suite. Record IDs as letters; never hard-code them. The stand needs
the Go backend with this feature and a Bash template (no runner is needed for the scheduling
checks; firing is checked only by the scheduler registering the next run).

## Fixture

Use the English UI on a stand where the server timezone is `UTC` (the default). Sign in as the
project owner.

1. Create a project named **Monthly Calendar**.
2. Create a Bash task template named **Maintenance** in that project (any playbook, for example
   `echo maintenance`). Record its ID as **T**.
3. Open **Schedules → New schedule → Monthly weekday**. The dialog shows **Occurrence of the
   weekday**, **Weekday**, **Local time** and **Time zone** fields.
4. Build the headline rule: **Occurrence = First**, **Weekday = Thursday**, **Local time =
   09:00**, **Time zone = Europe/London**, name it **First Thursday maintenance**, keep
   **Enabled** on, and save. Record the schedule ID as **S1**.
5. Create a second schedule with **Occurrence = Fifth**, **Weekday = Thursday**, **Local time =
   09:00**, **Time zone = Europe/London**, name **Fifth Thursday**, save. Record its ID as **S2**.
6. Create a third schedule with **Occurrence = Last**, **Weekday = Thursday**, **Local time =
   09:00**, **Time zone = Europe/London**, name **Last Thursday**, save. Record its ID as **S3**.
7. Create an ordinary cron schedule **Nightly cron** (`0 0 * * *`, template **Maintenance**) and
   a **Run once** schedule at a future time named **One shot**. Record their IDs as **S4** and
   **S5**.

## 1. List and form display

1. The Schedule list shows **First Thursday maintenance** with the row text
   `First Thursday at 09:00 (Europe/London)` (test id `schedule-rowMonthly`); **Fifth Thursday**
   shows `Fifth Thursday at 09:00 (Europe/London)`; **Last Thursday** shows
   `Last Thursday at 09:00 (Europe/London)`.
2. The cron row still shows `0 0 * * *` (`schedule-rowCron`) and the run-once row shows its
   formatted time with the server zone (`schedule-rowRunAt`).
3. Edit **S1**: the dialog opens in the monthly mode with the four fields restored to
   First / Thursday / `09:00` / `Europe/London`. The **Next run time** table's first row zone is
   `Europe/London`; its date/time is the next first-Thursday 09:00 London instant.

## 2. Backend preview against the Europe/London oracle

Use an authenticated HTTP client with the owner session against `/api/project/<project ID>`.

1. POST `/schedules/preview` with the **S1** rule body
   (`type: "monthly_weekday"`, `timezone: "Europe/London"`, `weekday: 4`, `month_week: 1`,
   `local_hour: 9`, `local_minute: 0`). Expect `200` and five `next_runs`. When the check runs
   between 2026-01-01 and 2026-12-03, the returned sequence must contain these exact UTC instants
   in order (the March run is GMT, the October run is BST):

   | Local rule | Expected UTC instant |
   | --- | --- |
   | First Thursday 2026-03-05 09:00 Europe/London | `2026-03-05T09:00:00Z` |
   | First Thursday 2026-10-01 09:00 Europe/London | `2026-10-01T08:00:00Z` |
   | First Thursday 2026-12-03 09:00 Europe/London | `2026-12-03T09:00:00Z` |

   The first `next_run` must equal the engine's next occurrence after the server clock and the
   response must include a non-empty `dst_policy`.
2. Preview the **S2** (fifth Thursday) rule anchored by the server clock: the chain
   `2026-01-29T09:00:00Z → 2026-04-30T08:00:00Z → 2026-07-30T08:00:00Z →
   2026-10-29T09:00:00Z → 2026-12-31T09:00:00Z` proves that February, March, May, June, August,
   September and November 2026 (which have no fifth Thursday) are skipped, not clamped to the
   last Thursday.
3. Preview the **S3** (last Thursday) rule and assert `2026-03-26T09:00:00Z` (March, before
   the spring forward) and `2026-10-29T09:00:00Z` (October, after the fallback) both appear with
   the correct offsets.

## 3. Daylight-saving policy fires once

1. Preview a rule `weekday: 0` (Sunday), `month_week: -1` (last), `local_hour: 1`,
   `local_minute: 30`, `timezone: Europe/London`.
2. The March 2026 transition occurrence is the gap wall time `2026-03-29 01:30`, which does not
   exist (clocks jump `01:00 GMT → 02:00 BST`). The preview must return
   `2026-03-29T01:30:00Z`, displayed in London as `2026-03-29 02:30 BST` (gap shifted forward by
   the jump).
3. The October 2026 transition occurrence is the ambiguous `2026-10-25 01:30` (twice). The
   preview must return the first occurrence `2026-10-25T00:30:00Z`, displayed as
   `2026-10-25 01:30 BST`, never the second `2026-10-25T01:30:00Z`.
4. Walk the rule's `Next` chain for 24 months from `2026-01-01` (covered by the Go unit tests
   `TestMonthlyWeekdayRule_DSTTransitionExactlyOnce`): instants are strictly increasing and there
   is exactly one occurrence per calendar month. No UI timing wait is required.

## 4. Validation and API rejection

For each body below POST `/api/project/<project ID>/schedules` with the owner session and a valid
`template_id: T`. Expect `400` and no new schedule row:

| Body addition | Expected |
| --- | --- |
| `"type":"monthly_weekday","timezone":"Not/AZone","weekday":4,"month_week":1,"local_hour":9,"local_minute":0` | 400, invalid timezone |
| same with `"timezone":""` | 400, timezone required |
| `"weekday":7` | 400, weekday range |
| `"month_week":6` or `"month_week":0` | 400, ordinal range |
| `"local_hour":24` / `"local_minute":60` | 400, time range |

POST the same invalid bodies to `/schedules/preview` and `/schedules/validate`; both answer
`400`. A valid monthly body to `/schedules/validate` answers `200`.

## 5. Restart resumes scheduling from the database

1. Record the next run shown for **S1** before restart (or compute it from the preview).
2. Restart the Semaphore server (and, on an HA stand, restart every node). Wait for the API to
   answer again.
3. GET `/api/project/<project ID>/schedules/S1`: all calendar columns are unchanged
   (`type=monthly_weekday`, `timezone=Europe/London`, `weekday=4`, `month_week=1`,
   `local_hour=9`, `local_minute=0`).
4. The Schedule list still shows the three monthly rows and the pool has re-registered them: the
   next preview/run is the same upcoming occurrence (the scheduler reconstructs the rule from
   the row; no in-memory state is required). Toggle **S1** off and on from the list; each toggle
   returns `204` and the row stays registered exactly once (no duplicate fires).
5. The cron **S4** and run-once **S5** rows are unchanged and their schedules still register as
   before.

## 6. Existing schedule types are unchanged

1. The cron validate endpoint still rejects `not a cron` with `400` and accepts `0 9 * * 4`
   with `200`.
2. Creating a cron schedule sends no calendar columns and stores `type=""`; creating a run-once
   schedule stores `type="run_at"` with the absolute `run_at` instant and an empty
   `cron_format`.
3. A backup export/import of the project carries the monthly columns on the schedule rows (the
   backup embeds the same `Schedule` object); after restore the monthly schedule appears and can
   be previewed.
