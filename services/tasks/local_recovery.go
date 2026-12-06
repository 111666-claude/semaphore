package tasks

import (
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/random"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/util"
	log "github.com/sirupsen/logrus"
)

// InstanceIDOptionKey stores the stable identity of this Semaphore
// installation's server process lineage in the option table. A standalone
// restart resolves the same id, so stale local task rows stamped with it are
// provably runs of the current instance's previous process.
const InstanceIDOptionKey = "semaphore.server_instance_id"

// LocalRecoveryAction is the startup sweep's decision for one unfinished
// task row found in the database.
type LocalRecoveryAction int

const (
	// LocalRecoveryKeep leaves the row untouched: it is terminal, dispatched
	// to a remote runner, owned by another instance/node, or in a human-gated
	// state (waiting/approval).
	LocalRecoveryKeep LocalRecoveryAction = iota
	// LocalRecoveryFail settles a lost local run (starting/running) as failed
	// with end_reason "instance_restarted". A partially executed job is never
	// silently restarted.
	LocalRecoveryFail
	// LocalRecoveryStop settles a task that was already "stopping" when the
	// process died as "stopped", honoring the user's stop intent.
	LocalRecoveryStop
)

// Recovery messages are persisted on task.message (column is varchar(250));
// keep them short and stable so UI and audit consumers can rely on them.
const (
	recoveryMessageFailed  = "Server restarted while this local task was running; its process was lost. Startup recovery marked it failed."
	recoveryMessageStopped = "Server restarted while the stop was in progress; startup recovery marked the task stopped."
)

// LocalRecoveryReport summarizes one startup recovery sweep.
type LocalRecoveryReport struct {
	Scanned int
	Failed  int
	Stopped int
	Kept    int
}

// resolvePersistentInstanceID loads the stable standalone instance id from the
// option table, creating it on first use. It is nil-store safe (returns an
// ephemeral random id) and never returns an error: a persistence failure only
// weakens cross-restart ownership precision, the runner_id boundary still
// protects remote tasks.
func resolvePersistentInstanceID(store db.Store) string {
	if store == nil {
		return random.String(32)
	}

	id, err := store.GetOption(InstanceIDOptionKey)
	if err != nil {
		log.WithError(err).Warn("local recovery: failed to read server instance id")
	}
	if id != "" {
		return id
	}

	id = random.String(32)
	if err := store.SetOption(InstanceIDOptionKey, id); err != nil {
		log.WithError(err).Warn("local recovery: failed to persist server instance id")
	}
	return id
}

// resolvePoolInstanceID returns the identity a pool stamps its local runs with.
// In HA every node has its own node id (configured via SEMAPHORE_HA_NODE_ID or
// generated at startup and passed through util.InitHANodeID), so nodes sharing
// one database never share a stamp and a restarting node only reclaims its own
// previous runs. Outside HA it is the stable per-database instance id persisted
// in the option table, so a plain restart of the same installation resolves the
// same identity. It is nil-store safe.
func resolvePoolInstanceID(store db.Store) string {
	if nodeID := util.HANodeID(); nodeID != "" {
		return "ha-node:" + nodeID
	}
	return resolvePersistentInstanceID(store)
}

// PoolInstanceID returns the identity used to stamp local task runs. The
// constructor resolves it once; struct-literal test pools with an empty
// instanceID resolve it on demand. The value is treated as read-only after
// construction so task goroutines can call it concurrently.
func (p *TaskPool) PoolInstanceID() string {
	if p.instanceID != "" {
		return p.instanceID
	}
	return resolvePoolInstanceID(p.store)
}

// DecideLocalRecovery classifies an unfinished task row at startup. It is a
// pure function so the ownership and remote-runner boundaries are table-testable.
//
// Safety boundaries, in order:
//   - terminal rows are never touched;
//   - rows with runner_id set belong to a remote runner and are owned by the
//     runner reconciler — the runner may still be executing them;
//   - rows stamped with another instance id belong to another server/node and
//     are never reclaimed;
//   - a stamped row matching this instance, or an unstamped row in a
//     non-HA deployment (an upgrade from a version without the column, where the
//     single local instance is necessarily the owner), is recovered;
//   - waiting/approval states have no lost execution process and are kept.
func DecideLocalRecovery(row db.Task, instanceID string, ha bool) (LocalRecoveryAction, string) {
	if row.Status.IsFinished() {
		return LocalRecoveryKeep, "task is already terminal"
	}

	if row.RunnerID != nil {
		return LocalRecoveryKeep, "task is executed by a remote runner"
	}

	switch row.Status {
	case task_logger.TaskRunningStatus, task_logger.TaskStartingStatus:
		if !recoveryOwnershipMatches(row.ExecutionInstance, instanceID, ha) {
			return LocalRecoveryKeep, "task belongs to another server instance"
		}
		return LocalRecoveryFail, "server instance restarted while the local task was active"

	case task_logger.TaskStoppingStatus:
		if !recoveryOwnershipMatches(row.ExecutionInstance, instanceID, ha) {
			return LocalRecoveryKeep, "task belongs to another server instance"
		}
		return LocalRecoveryStop, "server instance restarted while the stop was in progress"

	default:
		// waiting, waiting_confirmation, confirmed, rejected: no live local
		// execution to reclaim; queue and approval flows own these rows.
		return LocalRecoveryKeep, "task is not in an execution-active state"
	}
}

// recoveryOwnershipMatches reports whether a row's stamp identifies the
// current instance. An empty stamp is accepted only outside HA, where there is
// exactly one server process and legacy rows predate the stamp column.
func recoveryOwnershipMatches(stamp, currentInstance string, ha bool) bool {
	if stamp != "" {
		return stamp == currentInstance
	}
	return !ha
}

// RecoverLostLocalTasks scans the database for unfinished local task rows left
// by a previous process of this instance (server restart or crash) and settles
// each through the normal completion path, so status, End time, task events,
// audit, notifications and pool queue slots all converge exactly once.
//
// It is called once from TaskPool.Run before the pool processes new work. It
// is safe to call again (e.g. from tests or a future admin trigger): settled
// rows are terminal and skipped, and per-task finalize locks plus a DB
// re-check serialize concurrent attempts.
func (p *TaskPool) RecoverLostLocalTasks() LocalRecoveryReport {
	report := LocalRecoveryReport{}

	if p.store == nil {
		return report
	}

	rows, err := p.store.GetUnfinishedTasks()
	if err != nil {
		log.WithError(err).Error("local recovery: failed to list unfinished tasks")
		return report
	}

	instanceID := p.PoolInstanceID()
	ha := util.HAEnabled()

	for i := range rows {
		row := rows[i]
		report.Scanned++

		action, reason := DecideLocalRecovery(row, instanceID, ha)
		if action == LocalRecoveryKeep {
			report.Kept++
			continue
		}

		if p.recoverLostLocalTask(row, action, reason) {
			switch action {
			case LocalRecoveryFail:
				report.Failed++
			case LocalRecoveryStop:
				report.Stopped++
			}
		} else {
			report.Kept++
		}
	}

	if report.Failed > 0 || report.Stopped > 0 {
		log.WithFields(log.Fields{
			"context":        "local_recovery",
			"instance_id":    instanceID,
			"recovered_fail": report.Failed,
			"recovered_stop": report.Stopped,
			"kept":           report.Kept,
		}).Warn("Recovered local tasks orphaned by a server restart")
	}

	return report
}

// recoverLostLocalTask settles one orphaned row. It returns true when this
// call performed the settlement. The finalize lock deduplicates concurrent
// passers; the fresh DB read under the lock is the durable exactly-once guard
// against a settlement that landed between the sweep query and this call.
func (p *TaskPool) recoverLostLocalTask(row db.Task, action LocalRecoveryAction, reason string) bool {
	if !p.state.TryFinalize(row.ID) {
		return false
	}
	defer p.state.DeleteFinalize(row.ID)

	fresh, err := p.store.GetTaskByID(row.ID)
	if err != nil {
		log.WithError(err).WithFields(log.Fields{
			"task_id": row.ID,
			"context": "local_recovery",
		}).Warn("local recovery: failed to re-read task; skipping")
		return false
	}

	recheckAction, _ := DecideLocalRecovery(fresh, p.PoolInstanceID(), util.HAEnabled())
	if recheckAction == LocalRecoveryKeep || recheckAction != action {
		// Another path settled it, or the row no longer matches this decision.
		return false
	}

	tsk, err := p.hydrateTaskRunner(fresh.ID, fresh.ProjectID)
	if err != nil {
		log.WithError(err).WithFields(log.Fields{
			"task_id": row.ID,
			"context": "local_recovery",
		}).Error("local recovery: failed to hydrate task; skipping")
		return false
	}

	fields := log.Fields{
		"task_id":     tsk.Task.ID,
		"context":     "local_recovery",
		"instance_id": p.PoolInstanceID(),
		"reason":      reason,
	}

	switch action {
	case LocalRecoveryFail:
		log.WithFields(fields).Warn("Local task lost with the previous server process; marking failed")
		tsk.Log("Server restarted; the local process running this task is gone. Marking the task as failed.")
		tsk.Task.Message = recoveryMessageFailed
		tsk.endReason.Store(audit.EndReasonInstanceRestarted)
		tsk.SetStatus(task_logger.TaskFailStatus)
	case LocalRecoveryStop:
		log.WithFields(fields).Warn("Local task was stopping when the server restarted; marking stopped")
		tsk.Log("Server restarted while the task was stopping. Marking the task as stopped.")
		tsk.Task.Message = recoveryMessageStopped
		tsk.endReason.Store(audit.EndReasonInstanceRestarted)
		tsk.SetStatus(task_logger.TaskStoppedStatus)
	}

	// finishRun persists End, writes the task event and the completion audit
	// (with the instance-restarted end reason), and emits EventTypeFinished so
	// handleQueue releases any pool bookkeeping. Its completed CAS makes the
	// settlement idempotent for this runner.
	tsk.finishRun(audit.SystemActor(audit.ComponentServer))

	return true
}
