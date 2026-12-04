package tasks

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db/sql"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/audit/audittest"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTaskCreateMetadata_RecordsSilentOption(t *testing.T) {
	scheduleID := 9
	tests := []struct {
		name       string
		task       db.Task
		trigger    string
		wantSilent bool
	}{
		{"silent api run", db.Task{TemplateID: 7, Silent: true}, audit.TriggerAPI, true},
		{"normal api run", db.Task{TemplateID: 7}, audit.TriggerAPI, false},
		{"silent scheduled run keeps schedule id", db.Task{TemplateID: 7, Silent: true, ScheduleID: &scheduleID}, audit.TriggerSchedule, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta := taskCreateMetadata(tt.trigger, tt.task)
			assert.Equal(t, tt.wantSilent, meta.Silent)
			assert.Equal(t, 7, meta.TemplateID)
			if tt.task.ScheduleID != nil {
				require.NotNil(t, meta.ScheduleID)
				assert.Equal(t, scheduleID, meta.ScheduleID)
			}
		})
	}
}

func TestRecordComplete_IncludesSilentAndRealStatus(t *testing.T) {
	rec := &audittest.Recorder{}
	pool := &TaskPool{logger: make(chan logRecord, 4)}
	pool.SetAuditRecorder(rec)

	tr := &TaskRunner{
		Task:     db.Task{ID: 5, ProjectID: 1, TemplateID: 2, Status: task_logger.TaskFailStatus, Silent: true},
		Template: db.Template{ID: 2, Name: "t"},
		pool:     pool,
	}

	tr.recordComplete(audit.SystemActor(audit.ComponentTaskRunner))

	recorded, err := rec.Only(audit.TaskExecutionComplete)
	require.NoError(t, err)
	meta, ok := recorded.Event.Metadata.(audit.TaskCompleteMetadata)
	require.True(t, ok)
	assert.True(t, meta.Silent, "the completion audit keeps the silent option")
	assert.Equal(t, string(task_logger.TaskFailStatus), meta.Result, "silence never rewrites the failure result")
}

func TestShouldSkipStatusAlert_SilentRun(t *testing.T) {
	tests := []struct {
		name                  string
		silent                bool
		status                task_logger.TaskStatus
		suppressSuccessAlerts bool
		suppressErrorAlerts   bool
		expected              bool
	}{
		{"silent success", true, task_logger.TaskSuccessStatus, false, false, true},
		{"silent failure", true, task_logger.TaskFailStatus, false, false, true},
		{"silent stopped", true, task_logger.TaskStoppedStatus, false, false, true},
		{"silent approval request", true, task_logger.TaskWaitingConfirmation, false, false, true},
		// The per-run flag wins even when the template keeps its alerts on.
		{"silent overrides template success preference", true, task_logger.TaskSuccessStatus, false, false, true},
		{"non-silent success follows template flag", false, task_logger.TaskSuccessStatus, true, false, true},
		{"non-silent failure follows template flag", false, task_logger.TaskFailStatus, false, true, true},
		{"non-silent without flags not skipped", false, task_logger.TaskSuccessStatus, false, false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &TaskRunner{
				Task: db.Task{
					Status: tt.status,
					Silent: tt.silent,
				},
				Template: db.Template{
					SuppressSuccessAlerts: tt.suppressSuccessAlerts,
					SuppressErrorAlerts:   tt.suppressErrorAlerts,
				},
			}

			assert.Equal(t, tt.expected, runner.shouldSkipStatusAlert())
		})
	}
}

// silentCountingTransport counts outbound HTTP requests and keeps their bodies.
type silentCountingTransport struct {
	calls  int
	bodies []string
}

func (rt *silentCountingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.calls++
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	rt.bodies = append(rt.bodies, string(body))
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

// withSlackCapture points the global Slack notifier at a counting transport and
// restores the previous globals.
func withSlackCapture(t *testing.T, rt *silentCountingTransport) {
	t.Helper()

	prevConfig := util.Config
	prevTransport := http.DefaultTransport
	t.Cleanup(func() {
		util.Config = prevConfig
		http.DefaultTransport = prevTransport
	})

	util.Config = &util.ConfigType{
		WebHost:    "http://semaphore.example.com",
		SlackAlert: true,
		SlackUrl:   "http://slack.example.com/hook",
	}
	http.DefaultTransport = rt
}

func newSilentAlertRunner(silent bool, status task_logger.TaskStatus) *TaskRunner {
	return &TaskRunner{
		Task: db.Task{
			ID:         9001,
			ProjectID:  1,
			TemplateID: 21,
			Status:     status,
			Silent:     silent,
		},
		Template: db.Template{
			ID:        21,
			ProjectID: 1,
			Name:      "Silent Check",
			Type:      db.TemplateTask,
		},
		alert: true,
		pool: &TaskPool{
			logger: make(chan logRecord, 16),
			store:  &alertScheduleStoreStub{},
		},
	}
}

// Repeated calls of the terminal alert path (duplicate terminal callbacks,
// duplicate finalize, a test sender replay) must not deliver anything for a
// silent run. The gate is evaluated on every send, so there is no queued or
// 补发 alert waiting behind the first suppression.
func TestSilentRun_SlackAlertNeverSentOnRepeatedTerminalCalls(t *testing.T) {
	rt := &silentCountingTransport{}
	withSlackCapture(t, rt)

	tr := newSilentAlertRunner(true, task_logger.TaskSuccessStatus)

	for range 3 {
		tr.sendSlackAlert()
	}

	assert.Equal(t, 0, rt.calls, "silent run must never reach the Slack webhook")
	assert.Empty(t, rt.bodies)
}

// Control: the same runner without the flag delivers on every call, proving the
// capture and the send path actually work and the flag is the only difference.
func TestNormalRun_SlackAlertSentOnEachTerminalDispatch(t *testing.T) {
	rt := &silentCountingTransport{}
	withSlackCapture(t, rt)

	tr := newSilentAlertRunner(false, task_logger.TaskSuccessStatus)

	for range 2 {
		tr.sendSlackAlert()
	}

	assert.Equal(t, 2, rt.calls)
	require.Len(t, rt.bodies, 2)
	assert.Contains(t, rt.bodies[0], "execution #9001, status:")
	assert.Contains(t, rt.bodies[0], "Silent Check")
}

// seedSilentAlertFixture creates a real SQLite-backed project/template/task and
// a pool whose status persistence works, so SetStatus runs the production alert
// dispatch exactly as in the server.
func seedSilentAlertFixture(t *testing.T, silent bool, initialStatus task_logger.TaskStatus) (*TaskRunner, *sql.SqlDb) {
	t.Helper()

	store := sql.InitConfigCreateTestStore()

	project, err := store.CreateProject(db.Project{Name: "silent-alert"})
	require.NoError(t, err)

	key, err := store.CreateAccessKey(db.AccessKey{ProjectID: &project.ID, Type: db.AccessKeyNone})
	require.NoError(t, err)

	repo, err := store.CreateRepository(db.Repository{
		ProjectID: project.ID,
		SSHKeyID:  key.ID,
		Name:      "local-repo",
		GitURL:    "/tmp/silent-alert-repo",
		GitBranch: "main",
	})
	require.NoError(t, err)

	inventory, err := store.CreateInventory(db.Inventory{ProjectID: project.ID, Name: "local"})
	require.NoError(t, err)

	tpl, err := store.CreateTemplate(db.Template{
		ProjectID:    project.ID,
		RepositoryID: repo.ID,
		InventoryID:  &inventory.ID,
		Name:         "two-run-template",
		Playbook:     "run.sh",
		App:          db.AppBash,
	})
	require.NoError(t, err)

	task, err := store.CreateTask(db.Task{
		ProjectID:  project.ID,
		TemplateID: tpl.ID,
		Silent:     silent,
		Status:     initialStatus,
	}, 0)
	require.NoError(t, err)

	pool := CreateTaskPool(store, NewMemoryTaskStateStore(), nil, nil, nil, nil, nil, nil, nil)

	tr := NewTaskRunner(task, &pool, "admin", nil)
	tr.Template = tpl
	tr.alert = true

	return tr, store
}

// TestSetStatus_SilentFailureKeepsStatusButSendsNoAlert drives the real
// SetStatus transition to failure for a silent run: the failure status is
// persisted (silence must not swallow the failure), the duplicate terminal
// transition is a no-op and no notification leaves the process.
func TestSetStatus_SilentFailure_StatusPersistedNoAlert(t *testing.T) {
	rt := &silentCountingTransport{}

	tr, store := seedSilentAlertFixture(t, true, task_logger.TaskWaitingStatus)
	// The test store constructor installs its own util.Config; swap in the
	// Slack capture only after seeding so the notification path uses it.
	withSlackCapture(t, rt)

	tr.SetStatus(task_logger.TaskRunningStatus)
	tr.SetStatus(task_logger.TaskFailStatus)
	// A repeated terminal report (the runner retrying its final batch, or a
	// duplicate finalize signal) is the same status and must not re-notify.
	tr.SetStatus(task_logger.TaskFailStatus)
	// Any direct re-dispatch of the terminal alert path stays suppressed too.
	tr.sendSlackAlert()
	tr.sendMailAlert()

	assert.Equal(t, task_logger.TaskFailStatus, tr.Task.Status, "the run keeps its real failure status")
	assert.Equal(t, 0, rt.calls, "no Slack alert for the silent failed run, even after repeated terminal calls")

	stored, err := store.GetTask(tr.Task.ProjectID, tr.Task.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskFailStatus, stored.Status, "failure is persisted for logs/audit/history")
	assert.True(t, stored.Silent)
}

// TestSetStatus_NormalSuccess_SendsAlertOnce is the matching normal run in the
// same fixture style: the terminal success transition sends exactly one alert.
func TestSetStatus_NormalSuccess_SendsAlertOnce(t *testing.T) {
	rt := &silentCountingTransport{}

	tr, store := seedSilentAlertFixture(t, false, task_logger.TaskWaitingStatus)
	withSlackCapture(t, rt)

	tr.SetStatus(task_logger.TaskRunningStatus)
	tr.SetStatus(task_logger.TaskSuccessStatus)
	tr.SetStatus(task_logger.TaskSuccessStatus)

	assert.Equal(t, task_logger.TaskSuccessStatus, tr.Task.Status)
	assert.Equal(t, 1, rt.calls, "the normal run notifies exactly once")
	require.Len(t, rt.bodies, 1)
	assert.Contains(t, rt.bodies[0], "execution #1")
	assert.Contains(t, rt.bodies[0], "SUCCESS")

	stored, err := store.GetTask(tr.Task.ProjectID, tr.Task.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskSuccessStatus, stored.Status)
	assert.False(t, stored.Silent)
}
