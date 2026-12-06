package tasks

import (
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStopTaskRunner_StartingPropagatesCancel verifies that a stop requested
// while the task is still in "starting" (the window before the executor reports
// running) still delivers cancellation to the job, and that a nil job (bare
// hydrated stub) is handled without a panic.
func TestStopTaskRunner_StartingPropagatesCancel(t *testing.T) {
	store := sql.InitConfigCreateTestStore()
	pool := newReconcilerTestPool(store, NewMemoryTaskStateStore())

	t.Run("graceful stop of starting task kills the job", func(t *testing.T) {
		job := newTimeoutFakeJob()
		tr := &TaskRunner{
			Task: db.Task{ID: 901, ProjectID: 1, TemplateID: 1, Status: task_logger.TaskStartingStatus},
			pool: &pool,
			job:  job,
		}

		pool.stopTaskRunner(tr, false)

		assert.Equal(t, task_logger.TaskStoppingStatus, tr.Task.Status)
		select {
		case <-job.killCh:
		case <-time.After(time.Second):
			require.FailNow(t, "cancellation was not propagated to the starting task's job")
		}
		assert.Equal(t, int32(1), job.killCount.Load())

		// A second stop is idempotent at the job level.
		pool.stopTaskRunner(tr, false)
		assert.Equal(t, int32(1), job.killCount.Load())
	})

	t.Run("force stop of starting task kills the job immediately", func(t *testing.T) {
		job := newTimeoutFakeJob()
		tr := &TaskRunner{
			Task: db.Task{ID: 902, ProjectID: 1, TemplateID: 1, Status: task_logger.TaskStartingStatus},
			pool: &pool,
			job:  job,
		}

		pool.stopTaskRunner(tr, true)

		assert.Equal(t, task_logger.TaskStoppedStatus, tr.Task.Status)
		select {
		case <-job.killCh:
		case <-time.After(time.Second):
			require.FailNow(t, "force cancellation was not propagated")
		}
	})

	t.Run("bare stub without a job does not panic", func(t *testing.T) {
		tr := &TaskRunner{
			Task: db.Task{ID: 903, ProjectID: 1, TemplateID: 1, Status: task_logger.TaskStartingStatus},
			pool: &pool,
		}
		assert.NotPanics(t, func() { pool.stopTaskRunner(tr, false) })
		assert.Equal(t, task_logger.TaskStoppingStatus, tr.Task.Status)
	})
}

// TestStopTaskRunner_RunningStillKills guards the original running-window path.
func TestStopTaskRunner_RunningStillKills(t *testing.T) {
	store := sql.InitConfigCreateTestStore()
	pool := newReconcilerTestPool(store, NewMemoryTaskStateStore())
	job := newTimeoutFakeJob()
	tr := &TaskRunner{
		Task: db.Task{ID: 904, ProjectID: 1, TemplateID: 1, Status: task_logger.TaskRunningStatus},
		pool: &pool,
		job:  job,
	}

	pool.stopTaskRunner(tr, false)

	select {
	case <-job.killCh:
	case <-time.After(time.Second):
		require.FailNow(t, "running task was not killed on stop")
	}
	assert.Equal(t, task_logger.TaskStoppingStatus, tr.Task.Status)
}
