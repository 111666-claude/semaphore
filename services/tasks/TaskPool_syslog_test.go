package tasks

import (
	"sync"
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/pkg/tz"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/syslogforward"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingForwarder is a fake of the pool's SyslogForwarder seam.
type recordingForwarder struct {
	mu       sync.Mutex
	outputs  []forwardedLine
	terminal []forwardedTerminal
}

type forwardedLine struct {
	task syslogforward.TaskIdentity
	line string
	at   time.Time
}

type forwardedTerminal struct {
	task   syslogforward.TaskIdentity
	status task_logger.TaskStatus
}

func (f *recordingForwarder) ForwardOutput(task syslogforward.TaskIdentity, line string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outputs = append(f.outputs, forwardedLine{task, line, at})
}

func (f *recordingForwarder) ForwardTerminal(task syslogforward.TaskIdentity, status task_logger.TaskStatus, _ time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.terminal = append(f.terminal, forwardedTerminal{task, status})
}

func (f *recordingForwarder) snapshot() ([]forwardedLine, []forwardedTerminal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]forwardedLine(nil), f.outputs...), append([]forwardedTerminal(nil), f.terminal...)
}

// TestTaskPool_ForwardsPersistedOutput verifies the pool forwards a log line
// only after it is persisted, with the original timestamp.
func TestTaskPool_ForwardsPersistedOutput(t *testing.T) {
	fixture := newTaskRunnerRunFixture(t)
	forwarder := &recordingForwarder{}
	fixture.pool.SetSyslogForwarder(forwarder)

	tsk := &TaskRunner{Task: fixture.task, Template: fixture.template, pool: &fixture.pool}
	at := tz.Now()
	fixture.pool.writeLogs([]logRecord{{task: tsk, output: "hello forward", time: at}})

	outputs, terminal := forwarder.snapshot()
	require.Len(t, outputs, 1)
	assert.Equal(t, fixture.task.ID, outputs[0].task.ID)
	assert.Equal(t, fixture.task.ProjectID, outputs[0].task.ProjectID)
	assert.Equal(t, "hello forward", outputs[0].line)
	assert.True(t, outputs[0].at.Equal(at))
	assert.Empty(t, terminal)

	// The line was also persisted, proving forwarding follows the DB write.
	stored, err := fixture.store.GetTaskOutputs(fixture.task.ProjectID, fixture.task.ID, db.RetrieveQueryParams{})
	require.NoError(t, err)
	require.Len(t, stored, 1)
}

// TestTaskPool_ForwardsOneTerminal verifies the single completion point emits
// a terminal event carrying the final status and task identity on every
// finishRun; the service layer's per-target de-duplication (covered in
// syslogforward tests) is what turns a racing duplicate into one frame.
func TestTaskPool_ForwardsOneTerminal(t *testing.T) {
	fixture := newTaskRunnerRunFixture(t)
	// finishRun publishes a PoolEvent; give the channel room for the two
	// completions below since this test never runs handleQueue.
	fixture.pool.queueEvents = make(chan PoolEvent, 8)
	forwarder := &recordingForwarder{}
	fixture.pool.SetSyslogForwarder(forwarder)

	tsk := &TaskRunner{Task: fixture.task, Template: fixture.template, pool: &fixture.pool}
	tsk.Task.Status = task_logger.TaskSuccessStatus

	tsk.finishRun(audit.SystemActor(audit.ComponentTaskRunner))

	_, terminal := forwarder.snapshot()
	require.Len(t, terminal, 1)
	assert.Equal(t, task_logger.TaskSuccessStatus, terminal[0].status)
	assert.Equal(t, fixture.task.ID, terminal[0].task.ID)
	assert.Equal(t, fixture.template.Name, terminal[0].task.TemplateName)

	// A racing duplicate completion reaches the seam again; de-duplication to
	// exactly one terminal frame per receiver is guaranteed one layer down.
	tsk.finishRun(audit.SystemActor(audit.ComponentTaskRunner))
	_, terminal = forwarder.snapshot()
	assert.Len(t, terminal, 2)
}

// TestTaskPool_NoForwarderIsSafe verifies a nil forwarder (CE default before
// wiring, and every existing pool test) changes nothing.
func TestTaskPool_NoForwarderIsSafe(t *testing.T) {
	fixture := newTaskRunnerRunFixture(t)
	fixture.pool.queueEvents = make(chan PoolEvent, 8)
	tsk := &TaskRunner{Task: fixture.task, Template: fixture.template, pool: &fixture.pool}

	assert.NotPanics(t, func() {
		fixture.pool.writeLogs([]logRecord{{task: tsk, output: "x", time: tz.Now()}})
		tsk.Task.Status = task_logger.TaskFailStatus
		tsk.finishRun(audit.SystemActor(audit.ComponentTaskRunner))
	})
}
