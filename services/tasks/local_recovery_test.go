package tasks

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/pro_interfaces"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/audit/audittest"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDecideLocalRecovery is the pure boundary table for the startup sweep:
// terminal rows, remote-runner rows and other-instance rows must never be
// reclaimed; only this instance's execution-active local rows are.
func TestDecideLocalRecovery(t *testing.T) {
	const thisInstance = "instance-A"
	const otherInstance = "instance-B"
	now := time.Now()
	start := now.Add(-time.Minute)

	tests := []struct {
		name       string
		row        db.Task
		instanceID string
		ha         bool
		want       LocalRecoveryAction
	}{
		{"terminal success is kept", db.Task{ID: 1, Status: task_logger.TaskSuccessStatus, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryKeep},
		{"terminal error is kept", db.Task{ID: 2, Status: task_logger.TaskFailStatus, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryKeep},
		{"terminal stopped is kept", db.Task{ID: 3, Status: task_logger.TaskStoppedStatus, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryKeep},
		{"running on a remote runner is kept even without a stamp", db.Task{ID: 4, Status: task_logger.TaskRunningStatus, RunnerID: ptrInt(7)}, thisInstance, false, LocalRecoveryKeep},
		{"running on a remote runner is kept with a stamp", db.Task{ID: 5, Status: task_logger.TaskRunningStatus, RunnerID: ptrInt(7), ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryKeep},
		{"running local stamped with this instance is failed", db.Task{ID: 6, Status: task_logger.TaskRunningStatus, Start: &start, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryFail},
		{"starting local stamped with this instance is failed", db.Task{ID: 7, Status: task_logger.TaskStartingStatus, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryFail},
		{"stopping local stamped with this instance is settled stopped", db.Task{ID: 8, Status: task_logger.TaskStoppingStatus, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryStop},
		{"running stamped with another instance is kept (standalone)", db.Task{ID: 9, Status: task_logger.TaskRunningStatus, ExecutionInstance: otherInstance}, thisInstance, false, LocalRecoveryKeep},
		{"running stamped with another node is kept in HA", db.Task{ID: 10, Status: task_logger.TaskRunningStatus, ExecutionInstance: "ha-node-other"}, "ha-node-this", true, LocalRecoveryKeep},
		{"unstamped running row is reclaimed on a single instance (upgrade)", db.Task{ID: 11, Status: task_logger.TaskRunningStatus}, thisInstance, false, LocalRecoveryFail},
		{"unstamped running row is kept in HA (claim/orphan ownership)", db.Task{ID: 12, Status: task_logger.TaskRunningStatus}, "ha-node-this", true, LocalRecoveryKeep},
		{"unstamped stopping row is settled stopped on a single instance", db.Task{ID: 13, Status: task_logger.TaskStoppingStatus}, thisInstance, false, LocalRecoveryStop},
		{"waiting row is kept even when stamped", db.Task{ID: 14, Status: task_logger.TaskWaitingStatus, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryKeep},
		{"waiting confirmation is kept", db.Task{ID: 15, Status: task_logger.TaskWaitingConfirmation, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryKeep},
		{"confirmed is kept", db.Task{ID: 16, Status: task_logger.TaskConfirmed, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryKeep},
		{"rejected is kept", db.Task{ID: 17, Status: task_logger.TaskRejected, ExecutionInstance: thisInstance}, thisInstance, false, LocalRecoveryKeep},
		{"stopping of another instance is kept", db.Task{ID: 18, Status: task_logger.TaskStoppingStatus, ExecutionInstance: otherInstance}, thisInstance, false, LocalRecoveryKeep},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action, reason := DecideLocalRecovery(tt.row, tt.instanceID, tt.ha)
			assert.Equal(t, tt.want, action, "reason: %s", reason)
		})
	}
}

func ptrInt(v int) *int { return &v }

// restartFakeJob is a short-lived fake executor: Run blocks until Kill closes
// killCh (or the test releases it). It records cancellation delivery and counts
// Kill calls so idempotency of the timeout/stop path is observable.
type restartFakeJob struct {
	started   chan struct{}
	killCh    chan struct{}
	releaseCh chan struct{}
	once      sync.Once
	killCount atomic.Int32
	killed    atomic.Bool
	onRun     func()
}

func newRestartFakeJob() *restartFakeJob {
	return &restartFakeJob{
		started:   make(chan struct{}),
		killCh:    make(chan struct{}),
		releaseCh: make(chan struct{}),
	}
}

func (j *restartFakeJob) Run(string, *string, string) error {
	close(j.started)
	if j.onRun != nil {
		j.onRun()
	}
	select {
	case <-j.killCh:
		return nil
	case <-j.releaseCh:
		return nil
	}
}

func (j *restartFakeJob) Kill() {
	j.killCount.Add(1)
	j.killed.Store(true)
	j.once.Do(func() { close(j.killCh) })
}

func (j *restartFakeJob) IsKilled() bool { return j.killed.Load() }
func (j *restartFakeJob) Async() bool    { return false }

// capturingLogWriteService records TaskLogRecord writes (the task event log
// path) while delegating the rest to the no-op mock.
type capturingLogWriteService struct {
	mockLogWriteService
	mu      sync.Mutex
	records []pro_interfaces.TaskLogRecord
}

func (c *capturingLogWriteService) WriteTaskLog(rec pro_interfaces.TaskLogRecord) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, rec)
	return nil
}

func (c *capturingLogWriteService) snapshot() []pro_interfaces.TaskLogRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]pro_interfaces.TaskLogRecord(nil), c.records...)
}

// recoveryFixture is the FK chain a task row needs, with alerting enabled on
// the project so the recovery's error transition drives a real webhook.
type recoveryFixture struct {
	store    *sql.SqlDb
	project  db.Project
	template db.Template
}

func createRecoveryFixture(t *testing.T, store *sql.SqlDb) recoveryFixture {
	t.Helper()

	alertChat := "#ops"
	proj, err := store.CreateProject(db.Project{Alert: true, AlertChat: &alertChat})
	require.NoError(t, err)

	key, err := store.CreateAccessKey(db.AccessKey{ProjectID: &proj.ID, Type: db.AccessKeyNone})
	require.NoError(t, err)

	repo, err := store.CreateRepository(db.Repository{
		ProjectID: proj.ID,
		SSHKeyID:  key.ID,
		Name:      "Test",
		GitURL:    "git@example.com:test/test",
		GitBranch: "master",
	})
	require.NoError(t, err)

	inv, err := store.CreateInventory(db.Inventory{ProjectID: proj.ID})
	require.NoError(t, err)

	tpl, err := store.CreateTemplate(db.Template{
		Name:         "Recovery Test",
		Playbook:     "test.yml",
		ProjectID:    proj.ID,
		RepositoryID: repo.ID,
		InventoryID:  &inv.ID,
		Type:         db.TemplateTask,
	})
	require.NoError(t, err)

	return recoveryFixture{store: store, project: proj, template: tpl}
}

func findCompleteRecord(t *testing.T, rec *audittest.Recorder, taskID int) (audittest.Recorded, int) {
	t.Helper()
	wantTarget := strconv.Itoa(taskID)
	count := 0
	var found audittest.Recorded
	for _, r := range rec.All() {
		if r.Event.Kind != audit.TaskExecutionComplete || r.Event.Target.ID != wantTarget {
			continue
		}
		count++
		found = r
	}
	return found, count
}

// TestRecoverLostLocalTasks_SimulatedRestart is the end-to-end verification
// requested by the task: a short fake executor runs a local task on "instance
// A"; the process is abandoned (simulated crash/restart); a second pool over
// the same database (the restarted instance B, same persisted instance id)
// runs the startup recovery. It then checks the terminal DB state, the queue
// slot can run a new task under MaxParallelTasks=1, and the audit/log/Slack
// notifications fire exactly once. Remote-runner and other-instance rows are
// provably left alone; a second recovery pass settles nothing again.
func TestRecoverLostLocalTasks_SimulatedRestart(t *testing.T) {
	prevCfg := util.Config
	t.Cleanup(func() { util.Config = prevCfg })

	store := sql.InitConfigCreateTestStore()
	fx := createRecoveryFixture(t, store)

	// Capture Slack notifications through a real HTTP endpoint.
	var slackMu sync.Mutex
	slackBodies := make([]string, 0, 4)
	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		slackMu.Lock()
		slackBodies = append(slackBodies, string(body))
		slackMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(slackSrv.Close)

	util.Config.MaxParallelTasks = 1
	util.Config.SlackAlert = true
	util.Config.SlackUrl = slackSrv.URL
	util.Config.WebHost = "http://semaphore-test.example"

	// ---- Instance A: a pool that ran a local task with a fake executor. ----
	poolA := CreateTaskPool(
		store, NewMemoryTaskStateStore(), nil,
		&InventoryServiceMock{}, &EncryptionServiceMock{}, &KeyInstallerMock{},
		&mockLogWriteService{}, nil, nil,
	)
	recA := &audittest.Recorder{}
	poolA.SetAuditRecorder(recA)
	poolA.queueEvents = make(chan PoolEvent, 64)
	instanceA := poolA.PoolInstanceID()
	require.NotEmpty(t, instanceA)

	taskA, err := store.CreateTask(db.Task{ProjectID: fx.project.ID, TemplateID: fx.template.ID}, 0)
	require.NoError(t, err)

	fakeA := newRestartFakeJob()
	trA := &TaskRunner{
		Task:         taskA,
		Template:     fx.template,
		pool:         &poolA,
		keyInstaller: &KeyInstallerMock{},
		job:          fakeA,
	}
	fakeA.onRun = func() { trA.SetStatus(task_logger.TaskRunningStatus) }

	runADone := make(chan struct{})
	go func() {
		trA.run()
		close(runADone)
	}()

	select {
	case <-fakeA.started:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "fake executor did not start")
	}
	require.Eventually(t, func() bool {
		row, gErr := store.GetTaskByID(taskA.ID)
		return gErr == nil && row.Status == task_logger.TaskRunningStatus && row.ExecutionInstance == instanceA && row.Start != nil
	}, 5*time.Second, 20*time.Millisecond, "instance A task did not reach running with its instance stamp")

	// Simulate the process disappearing: poolA and its goroutine are abandoned
	// with the fake still blocked. Release/kill it only in cleanup.
	t.Cleanup(func() {
		fakeA.Kill()
		select {
		case <-runADone:
		case <-time.After(5 * time.Second):
		}
	})

	// ---- Boundary rows the recovery must distinguish. ----
	now := time.Now()
	recentStart := now.Add(-2 * time.Minute)

	// A task still executing on a remote runner (runner_id set): must be kept.
	remoteTask, _ := createReconcilerTestTask(t, store, task_logger.TaskRunningStatus, &recentStart)

	// A local run stamped with a DIFFERENT instance: must be kept.
	otherTask, err := store.CreateTask(db.Task{
		ProjectID: fx.project.ID, TemplateID: fx.template.ID,
		Status: task_logger.TaskRunningStatus, Start: &recentStart,
		ExecutionInstance: "some-other-instance",
	}, 0)
	require.NoError(t, err)

	// A stopping task of THIS instance: settled to stopped.
	stoppingTask, err := store.CreateTask(db.Task{
		ProjectID: fx.project.ID, TemplateID: fx.template.ID,
		Status: task_logger.TaskStoppingStatus, Start: &recentStart,
		ExecutionInstance: instanceA,
	}, 0)
	require.NoError(t, err)

	// An already terminal row of this instance: untouched.
	endTime := now.Add(-time.Minute)
	terminalTask, err := store.CreateTask(db.Task{
		ProjectID: fx.project.ID, TemplateID: fx.template.ID,
		Status: task_logger.TaskSuccessStatus, Start: &recentStart, End: &endTime,
		ExecutionInstance: instanceA,
	}, 0)
	require.NoError(t, err)

	// ---- Restart: a brand-new pool over the same database. ----
	logWriterB := &capturingLogWriteService{}
	poolB := CreateTaskPool(
		store, NewMemoryTaskStateStore(), nil,
		&InventoryServiceMock{}, &EncryptionServiceMock{}, &KeyInstallerMock{},
		logWriterB, nil, nil,
	)
	recB := &audittest.Recorder{}
	poolB.SetAuditRecorder(recB)
	poolB.queueEvents = make(chan PoolEvent, 64)

	instanceB := poolB.PoolInstanceID()
	assert.Equal(t, instanceA, instanceB, "restarted instance must resolve the same persisted identity")

	// The queue loop is running, exactly as TaskPool.Run starts it, so the
	// Finished events from recovery release pool bookkeeping.
	go poolB.handleQueue()

	report := poolB.RecoverLostLocalTasks()
	// The sweep queries only non-terminal rows: taskA (running, this instance),
	// the remote-runner task, the other-instance task and the stopping task.
	// The pre-seeded success row is terminal and therefore not scanned.
	assert.Equal(t, 4, report.Scanned)
	assert.Equal(t, 1, report.Failed, "only the running local task of this instance fails")
	assert.Equal(t, 1, report.Stopped, "the in-flight stop is settled as stopped")

	// ---- Status / durable terminal state. ----
	recoveredA, err := store.GetTaskByID(taskA.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskFailStatus, recoveredA.Status)
	require.NotNil(t, recoveredA.End, "recovered task must record End")
	assert.Contains(t, recoveredA.Message, "restarted")
	assert.Equal(t, instanceA, recoveredA.ExecutionInstance)

	recoveredStopping, err := store.GetTaskByID(stoppingTask.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskStoppedStatus, recoveredStopping.Status)
	require.NotNil(t, recoveredStopping.End)

	// Remote and other-instance rows are untouched.
	remoteRow, err := store.GetTaskByID(remoteTask.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskRunningStatus, remoteRow.Status)
	assert.Nil(t, remoteRow.End)
	assert.NotNil(t, remoteRow.RunnerID)

	otherRow, err := store.GetTaskByID(otherTask.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskRunningStatus, otherRow.Status)
	assert.Nil(t, otherRow.End)

	terminalRow, err := store.GetTaskByID(terminalTask.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskSuccessStatus, terminalRow.Status)

	// ---- Auditable terminal state: exactly one completion audit per recovered task. ----
	recAComplete, countA := findCompleteRecord(t, recB, taskA.ID)
	assert.Equal(t, 1, countA, "recovered running task must settle exactly once")
	require.Equal(t, audit.TaskExecutionComplete, recAComplete.Event.Kind)
	assert.Equal(t, audit.SystemActor(audit.ComponentServer), recAComplete.Actor)
	metaA, ok := recAComplete.Event.Metadata.(audit.TaskCompleteMetadata)
	require.True(t, ok)
	assert.Equal(t, "error", metaA.Result)
	assert.Equal(t, audit.EndReasonInstanceRestarted, metaA.EndReason)
	assert.NoError(t, audit.Validate(recAComplete.Event))

	recStop, countStop := findCompleteRecord(t, recB, stoppingTask.ID)
	assert.Equal(t, 1, countStop)
	metaStop, ok := recStop.Event.Metadata.(audit.TaskCompleteMetadata)
	require.True(t, ok)
	assert.Equal(t, "stopped", metaStop.Result)
	assert.Equal(t, audit.EndReasonInstanceRestarted, metaStop.EndReason)

	_, countRemote := findCompleteRecord(t, recB, remoteTask.ID)
	assert.Equal(t, 0, countRemote, "remote runner task must not be finalized by local recovery")
	_, countOther := findCompleteRecord(t, recB, otherTask.ID)
	assert.Equal(t, 0, countOther)
	_, countTerminal := findCompleteRecord(t, recB, terminalTask.ID)
	assert.Equal(t, 0, countTerminal)

	// The task event log carries the terminal transition.
	logRecords := logWriterB.snapshot()
	var sawErrorLog bool
	for _, rec := range logRecords {
		if rec.TaskID == taskA.ID && rec.Status == task_logger.TaskFailStatus {
			sawErrorLog = true
			require.NotNil(t, rec.Description)
			assert.Contains(t, *rec.Description, "ERROR")
		}
	}
	assert.True(t, sawErrorLog, "a terminal task log record with status error must be written")

	// ---- Notification: the error transition drives the Slack webhook once. ----
	require.Eventually(t, func() bool {
		slackMu.Lock()
		defer slackMu.Unlock()
		return len(slackBodies) == 1
	}, 3*time.Second, 20*time.Millisecond, "expected exactly one Slack notification for the recovered failure")
	slackMu.Lock()
	slackBody := slackBodies[0]
	slackMu.Unlock()
	// The Slack template renders the task id/link and the formatted status;
	// the recovery reason is carried by the task row message, audit metadata
	// and task log (asserted above), not by this template.
	assert.Contains(t, slackBody, strconv.Itoa(taskA.ID))
	assert.Contains(t, slackBody, "Recovery Test")
	assert.Contains(t, slackBody, "ERROR")

	// ---- Idempotent re-run: a second startup pass settles nothing. ----
	eventsAfterFirst := len(recB.All())
	second := poolB.RecoverLostLocalTasks()
	assert.Equal(t, 0, second.Failed)
	assert.Equal(t, 0, second.Stopped)
	assert.Equal(t, eventsAfterFirst, len(recB.All()), "duplicate recovery must not record a second completion")

	// ---- Queue slot: with MaxParallelTasks=1 the queue still starts a new task. ----
	newTask, err := store.CreateTask(db.Task{ProjectID: fx.project.ID, TemplateID: fx.template.ID}, 0)
	require.NoError(t, err)

	fast := newRestartFakeJob()
	close(fast.releaseCh) // Run observes the closed channel and returns immediately
	newTr := &TaskRunner{
		Task:         newTask,
		Template:     fx.template,
		pool:         &poolB,
		keyInstaller: &KeyInstallerMock{},
		job:          fast,
	}
	fast.onRun = func() { newTr.SetStatus(task_logger.TaskRunningStatus) }

	poolB.state.Enqueue(newTr)
	poolB.queueEvents <- PoolEvent{EventTypeEmpty, nil}

	select {
	case <-fast.started:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "queued replacement task was not claimed/started after recovery")
	}

	require.Eventually(t, func() bool {
		row, gErr := store.GetTaskByID(newTask.ID)
		return gErr == nil && row.Status == task_logger.TaskSuccessStatus && row.End != nil
	}, 10*time.Second, 20*time.Millisecond, "replacement task must run to success and release its slot")

	require.Eventually(t, func() bool {
		return poolB.state.RunningCount() == 0
	}, 5*time.Second, 20*time.Millisecond, "finished replacement task must release the running slot")
	assert.Equal(t, 0, poolB.state.ActiveCount(fx.project.ID))
}
