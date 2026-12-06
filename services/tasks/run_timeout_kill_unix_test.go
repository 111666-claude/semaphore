//go:build !windows

package tasks

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/db_lib"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/audit/audittest"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTaskRunner_MaxDurationTimeout_KillsAndReapsChildProcess drives the real
// LocalExecutor/ShellApp subprocess path through TaskRunner's deadline: a
// 1-second max duration cancels a 30-second sleep in its own process group,
// the group is signalled and reaped, and the task settles as a timeout
// failure with one auditable completion. This is the "short fake executor"
// family's real-process counterpart proving cancellation reaches children.
func TestTaskRunner_MaxDurationTimeout_KillsAndReapsChildProcess(t *testing.T) {
	prevCfg := util.Config
	t.Cleanup(func() { util.Config = prevCfg })

	fixture := newTaskRunnerRunFixture(t)
	util.Config.MaxTaskDurationSec = 1

	rec := &audittest.Recorder{}
	fixture.pool.SetAuditRecorder(rec)

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")

	// The shell records its PID (which becomes the sleep PID after exec) and
	// then sleeps far beyond the 1s deadline. SIGTERM to the process group
	// ends it immediately; the timeout grace/SIGKILL path is the backstop.
	script := `
echo "$$" > "$PID_FILE"
exec sleep 30
`

	logger := task_logger.NopLogger{}
	app := &db_lib.ShellApp{
		Logger:     logger,
		Template:   db.Template{ID: 1},
		Repository: db.Repository{GitURL: dir},
		App:        db.AppBash,
	}
	executor := &LocalExecutor{
		Task:            fixture.task,
		Template:        fixture.template,
		Logger:          logger,
		App:             app,
		prepared:        true,
		preparedArgsMap: map[string][]string{"default": {"-c", script}},
		preparedEnv:     []string{"PID_FILE=" + pidFile},
		KeyInstaller:    fixture.keyInstaller,
		RepoLock:        fixture.pool.repoLock,
	}

	tr := &TaskRunner{
		Task:         fixture.task,
		Template:     fixture.template,
		pool:         &fixture.pool,
		keyInstaller: fixture.keyInstaller,
		job:          executor,
	}

	// Best-effort cleanup of the process group if the assertion path fails
	// before the deadline machinery reaps it.
	t.Cleanup(func() {
		if value, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(value))); err == nil {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	runDone := make(chan struct{})
	go func() {
		tr.run()
		close(runDone)
	}()

	// Wait for the child to record its PID (proof the process actually started).
	require.Eventually(t, func() bool {
		_, err := os.Stat(pidFile)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "child process did not start")

	select {
	case <-runDone:
	case <-time.After(20 * time.Second):
		require.FailNow(t, "timed-out local run did not return after cancelling the child")
	}

	assert.Equal(t, task_logger.TaskFailStatus, tr.Task.Status)
	assert.True(t, tr.timeoutFired.Load())

	persisted, err := fixture.store.GetTaskByID(fixture.task.ID)
	require.NoError(t, err)
	assert.Equal(t, task_logger.TaskFailStatus, persisted.Status)
	require.NotNil(t, persisted.End)

	got, err := rec.Only(audit.TaskExecutionComplete)
	require.NoError(t, err)
	meta := got.Event.Metadata.(audit.TaskCompleteMetadata)
	assert.Equal(t, "error", meta.Result)
	assert.Equal(t, audit.EndReasonTimeout, meta.EndReason)

	// The child (group leader) must be gone and reaped.
	value, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(value)))
	require.NoError(t, err)
	require.NotZero(t, pid)

	err = syscall.Kill(pid, 0)
	assert.ErrorIs(t, err, syscall.ESRCH, "timed-out child process %d is still alive", pid)
}
