package tasks

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/audit/audittest"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// timeoutFakeJob blocks Run until Kill closes killCh and counts Kill calls.
type timeoutFakeJob struct {
	started   chan struct{}
	killCh    chan struct{}
	once      sync.Once
	killCount atomic.Int32
	killed    atomic.Bool
	onRun     func()
}

func newTimeoutFakeJob() *timeoutFakeJob {
	return &timeoutFakeJob{
		started: make(chan struct{}),
		killCh:  make(chan struct{}),
	}
}

func (j *timeoutFakeJob) Run(string, *string, string) error {
	close(j.started)
	if j.onRun != nil {
		j.onRun()
	}
	<-j.killCh
	return nil
}

func (j *timeoutFakeJob) Kill() {
	j.killCount.Add(1)
	j.killed.Store(true)
	j.once.Do(func() { close(j.killCh) })
}

func (j *timeoutFakeJob) IsKilled() bool { return j.killed.Load() }
func (j *timeoutFakeJob) Async() bool    { return false }

// TestTaskRunner_MaxDurationTimeout_CancelsAndSettlesOnce verifies the
// configurable deadline: at MaxTaskDurationSec the callback delivers
// cancellation to the fake executor exactly once, the run settles as failed
// with end_reason=timeout, the status listener is notified, and a duplicate
// callback / duplicate finishRun cannot record a second completion.
func TestTaskRunner_MaxDurationTimeout_CancelsAndSettlesOnce(t *testing.T) {
	prevCfg := util.Config
	t.Cleanup(func() { util.Config = prevCfg })

	fixture := newTaskRunnerRunFixture(t)
	util.Config.MaxTaskDurationSec = 1

	rec := &audittest.Recorder{}
	fixture.pool.SetAuditRecorder(rec)

	job := newTimeoutFakeJob()
	tr := &TaskRunner{
		Task:         fixture.task,
		Template:     fixture.template,
		pool:         &fixture.pool,
		keyInstaller: fixture.keyInstaller,
		job:          job,
	}

	var (
		mu       sync.Mutex
		statuses []task_logger.TaskStatus
	)
	tr.AddStatusListener(func(status task_logger.TaskStatus) {
		mu.Lock()
		statuses = append(statuses, status)
		mu.Unlock()
	})

	runDone := make(chan struct{})
	go func() {
		tr.run()
		close(runDone)
	}()

	select {
	case <-job.started:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "fake executor did not start")
	}

	select {
	case <-runDone:
		require.FailNow(t, "run returned before the timeout deadline; the fake should have been cancelled")
	case <-time.After(300 * time.Millisecond):
		// Still blocked waiting for the deadline; expected.
	}

	select {
	case <-runDone:
	case <-time.After(8 * time.Second):
		require.FailNow(t, "timed-out run did not settle after cancellation")
	}

	// Cancellation reached the executor exactly once.
	assert.Equal(t, int32(1), job.killCount.Load(), "timeout callback must Kill the job once")
	assert.True(t, job.killed.Load())

	// The run settled as a timeout failure (not a user stop).
	assert.Equal(t, task_logger.TaskFailStatus, tr.Task.Status)
	assert.True(t, tr.timeoutFired.Load())

	persisted, err := fixture.store.GetTaskByID(fixture.task.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskFailStatus, persisted.Status)
	require.NotNil(t, persisted.End)

	// The status-change notification fan-out observed the terminal error.
	mu.Lock()
	sawError := false
	for _, s := range statuses {
		if s == task_logger.TaskFailStatus {
			sawError = true
		}
	}
	mu.Unlock()
	assert.True(t, sawError, "status listeners must receive the timeout failure")

	// Exactly one auditable completion with the timeout end reason.
	got, err := rec.Only(audit.TaskExecutionComplete)
	require.NoError(t, err)
	meta, ok := got.Event.Metadata.(audit.TaskCompleteMetadata)
	require.True(t, ok)
	assert.Equal(t, "error", meta.Result)
	assert.Equal(t, audit.EndReasonTimeout, meta.EndReason)
	assert.Equal(t, audit.SystemActor(audit.ComponentTaskRunner), got.Actor)

	// Duplicate timeout callback is a no-op (no second Kill).
	tr.onMaxDurationTimeout(time.Second)
	assert.Equal(t, int32(1), job.killCount.Load())

	// Duplicate settlement is suppressed by the completed CAS.
	tr.finishRun(audit.SystemActor(audit.ComponentTaskRunner))
	_, err = rec.Only(audit.TaskExecutionComplete)
	assert.NoError(t, err, "a second finishRun must not record another completion")
}

// fastSuccessJob runs once, reports running via the hook and returns nil without
// any cancellation; used to prove the deadline is disarmed on fast completion.
type fastSuccessJob struct {
	started chan struct{}
	onRun   func()
	killed  atomic.Bool
	killCnt atomic.Int32
}

func newFastSuccessJob() *fastSuccessJob {
	return &fastSuccessJob{started: make(chan struct{})}
}

func (j *fastSuccessJob) Run(string, *string, string) error {
	close(j.started)
	if j.onRun != nil {
		j.onRun()
	}
	return nil
}

func (j *fastSuccessJob) Kill() {
	j.killCnt.Add(1)
	j.killed.Store(true)
}

func (j *fastSuccessJob) IsKilled() bool { return j.killed.Load() }
func (j *fastSuccessJob) Async() bool    { return false }

// TestTaskRunner_MaxDurationTimeout_FastRunCompletesBeforeDeadline verifies the
// timer is disarmed on normal completion: a fast successful run is not killed
// and records success without a timeout reason.
func TestTaskRunner_MaxDurationTimeout_FastRunCompletesBeforeDeadline(t *testing.T) {
	prevCfg := util.Config
	t.Cleanup(func() { util.Config = prevCfg })

	fixture := newTaskRunnerRunFixture(t)
	util.Config.MaxTaskDurationSec = 1

	rec := &audittest.Recorder{}
	fixture.pool.SetAuditRecorder(rec)

	job := newFastSuccessJob()
	tr := &TaskRunner{
		Task:         fixture.task,
		Template:     fixture.template,
		pool:         &fixture.pool,
		keyInstaller: fixture.keyInstaller,
		job:          job,
	}
	job.onRun = func() { tr.SetStatus(task_logger.TaskRunningStatus) }

	tr.run()

	assert.Equal(t, task_logger.TaskSuccessStatus, tr.Task.Status)
	assert.False(t, tr.timeoutFired.Load(), "the deadline must not fire for a completed run")
	assert.Equal(t, int32(0), job.killCnt.Load(), "a successful run must not be killed")

	got, err := rec.Only(audit.TaskExecutionComplete)
	require.NoError(t, err)
	meta := got.Event.Metadata.(audit.TaskCompleteMetadata)
	assert.Equal(t, "success", meta.Result)
	assert.Empty(t, meta.EndReason)
}
