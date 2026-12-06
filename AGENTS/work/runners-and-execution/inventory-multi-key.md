# Inventory multiple SSH keys: one inventory, several trusted credentials

An inventory can hold an ordered list of SSH keys, so one task reaches host
groups that trust different keys. All keys of the list are loaded into a
single task-scoped SSH agent; the agent offers them in the inventory's order.
Implemented 2026-12-07 on this branch; migration `v2.21.11`
(`project__inventory_ssh_key`).

## The model and its deterministic rules

- **Effective list** = primary `project__inventory.ssh_key_id` first, then the
  rows of `project__inventory_ssh_key` ordered by `sort_order`. The legacy
  column stays the source of truth for the first key, so old runners and old
  clients see exactly the pre-feature behavior.
- **API**: `ssh_key_ids` on the inventory is the authoritative ordered list on
  write — its first element replaces `ssh_key_id`, the rest replace the join
  rows in the same transaction (`db/sql/inventory.go`). A nil/absent list
  leaves the additional keys untouched, so an old client editing a multi-key
  inventory does not drop them. On read (single GET) it is the computed
  effective list; the list endpoint does not fill it.
- **Validation** (`db.ValidateInventorySSHKeys`): every key must belong to the
  inventory's project (isolation), additional keys must be type `ssh` (the
  primary keeps the legacy freedom: ssh / login_password / none), and a key
  may appear only once.
- **Revocation**: a key used as an additional inventory key shows up in
  `GetAccessKeyRefs` and its deletion is refused in
  `AccessKeyServiceImpl.Delete` (same pattern as host config). Removing a key
  from the inventory takes effect on the next task; a queued task keeps the
  snapshot it dispatched with. Key expiry fails the task at decrypt time as
  before.
- **Order**: `sort_order` is the position in the submitted list; the keyring
  is filled in that order and answers in fill order, so the offer order to
  sshd is exactly the user's order. The remote user comes from the primary
  key (or the inventory), never from an additional key's login.
- **No leakage**: private keys live only in the agent keyring; the socket is
  `0600` in the project tmp dir; `db.Inventory.SSHKeys` is `json:"-"` — a
  remote runner gets the IDs in `ssh_key_ids` and the decrypted keys in the
  poll payload's `AccessKeys` map, resolved back in
  `hydrateJobAccessKeys`. Audit metadata records key IDs only.

## Execution paths

- Local: `LocalExecutor.installInventory` calls `KeyInstaller.InstallMany`
  with the resolved list (falling back to `[SSHKey]` when the service did not
  resolve it — legacy callers). `InstallMany` starts one agent with every
  ssh-type key and takes login/password from the primary. `getSSHAgentEnv`
  keys off the agent existing, not the primary's type, so a password primary
  with ssh extras still publishes `SSH_AUTH_SOCK`.
- Remote runner: `collectTaskAccessKeys` decrypts every `Inventory.SSHKeys`
  entry at dispatch (rotation-safe, like host config keys); the runner's
  `hydrateJobAccessKeys` rebuilds the ordered `SSHKeys` from `SSHKeyIDs`.
  An old runner ignores the extras and runs with the primary key only.
- Decryption for the local path happens in
  `AccessKeyInstallationServiceImpl.InstallMany`, per key, before any agent
  starts.

## Backup / restore

`BackupInventory.SSHKeys` holds the additional key names in order (the
primary stays in `SSHKey`). Restore resolves names to IDs and submits the
full list; a backup without the field restores exactly as before.

## Acceptance (2026-12-07, throwaway stand)

Two local Go SSH endpoints (x/crypto/ssh server, one trusted pubkey each,
`exec` via sh, `pty-req` accepted because ansible forces `-tt`). One
inventory with both keys, one task: both hosts `ok=1` — on the local executor
and on a real `semaphore runner` process (runner tag). Legacy single-key
inventory: host1 `ok=1`, host2 `unreachable=1`. No key material in task logs.
⚠️ ansible `ControlPersist` reuses a previous task's connection — a negative
control must set `ANSIBLE_SSH_ARGS=-o ControlMaster=no` or it passes falsely.

## Key files

- `db/Inventory.go` (`SSHKeyIDs`/`SSHKeys`), `db/Store.go`
  (`ValidateInventorySSHKeys`, `InventoryManager.GetInventorySSHKeyIDs`,
  `GetInventoriesWithSSHKey`), `db/sql/inventory.go`,
  `db/sql/migrations/v2.21.11.sql`.
- `pkg/ssh/agent.go` (`StartSSHAgentForKeys`, `KeyInstaller.InstallMany`),
  `db_lib/AccessKeyInstaller.go`, `services/server/access_key_installation_svc.go`.
- `services/server/inventory_svc.go` (resolves `SSHKeys`),
  `services/tasks/local_executor_inventory.go`,
  `api/runners/runners.go` (`collectTaskAccessKeys`),
  `services/runners/executor_factory.go` (`hydrateJobAccessKeys`).
- `services/server/access_key_svc.go` (delete block),
  `db/sql/access_key.go` (refs), `services/project/{backup,restore}.go`.
- UI: `web/src/components/InventoryForm.vue` (additional-keys multi-select,
  selection order = offer order).
