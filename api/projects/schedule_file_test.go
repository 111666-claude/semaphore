package projects

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/semaphoreui/semaphore/services/schedules"
	"github.com/semaphoreui/semaphore/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// configureFileRoots creates a temp root with an inbox directory and sets the
// schedule file-trigger allowed roots on the current global config. It must
// run AFTER f.schedulePool, which (like the test harness) resets
// util.Config.Schedule.
func configureFileRoots(t *testing.T, enabled bool) (root, watch string) {
	t.Helper()
	root = t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	watch = filepath.Join(root, "inbox")
	require.NoError(t, os.MkdirAll(watch, 0o755))

	if util.Config.Schedule == nil {
		util.Config.Schedule = &util.ScheduleConfig{Timezone: "UTC"}
	}
	if enabled {
		util.Config.Schedule.FileTrigger = &util.FileTriggerConfig{
			AllowedRoots:  []string{root},
			CoalesceDelay: "1s",
		}
	} else {
		util.Config.Schedule.FileTrigger = nil
	}
	return root, watch
}

func postSchedule(t *testing.T, f resourceFixture, pool schedules.SchedulePool, body string) *httptest.ResponseRecorder {
	t.Helper()
	r, _ := f.request(http.MethodPost, body, map[string]any{"schedule_pool": pool}, nil)
	w := httptest.NewRecorder()
	scheduleController(nil).AddSchedule(w, r)
	return w
}

// TestAddSchedule_FileTriggerValidation checks the server-side path boundary
// and event-type rules for the new file schedule type.
func TestAddSchedule_FileTriggerValidation(t *testing.T) {
	t.Run("valid file schedule inside an allowed root", func(t *testing.T) {
		f := newResourceFixture(t)
		pool := f.schedulePool(t)
		_, watch := configureFileRoots(t, true)
		tpl := f.template(t)

		body := `{"name":"inbox","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"file","watch_path":` + strconv.Quote(watch) +
			`,"file_events":["create","write"],"active":true}`

		w := postSchedule(t, f, pool, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		created, err := f.store.GetProjectSchedules(f.project.ID, false, false)
		require.NoError(t, err)
		require.Len(t, created, 1)
		assert.Equal(t, "file", created[0].Type)
		assert.Equal(t, watch, created[0].WatchPath)
		assert.Equal(t, []string{"create", "write"}, []string(created[0].FileEvents))
	})

	t.Run("path outside allowed roots is rejected", func(t *testing.T) {
		f := newResourceFixture(t)
		pool := f.schedulePool(t)
		_, _ = configureFileRoots(t, true)
		tpl := f.template(t)

		body := `{"name":"bad","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"file","watch_path":"/etc","file_events":["create"],"active":true}`

		w := postSchedule(t, f, pool, body)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "outside the allowed file trigger roots")

		schedules, err := f.store.GetProjectSchedules(f.project.ID, false, false)
		require.NoError(t, err)
		assert.Empty(t, schedules, "a rejected schedule is not persisted")
	})

	t.Run("dotdot escape is rejected", func(t *testing.T) {
		f := newResourceFixture(t)
		pool := f.schedulePool(t)
		_, watch := configureFileRoots(t, true)
		tpl := f.template(t)

		escape := filepath.Join(watch, "..", "..", "escape")
		body := `{"name":"bad","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"file","watch_path":` + strconv.Quote(escape) +
			`,"file_events":["create"],"active":true}`

		w := postSchedule(t, f, pool, body)
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "outside the allowed file trigger roots")
	})

	t.Run("relative watch path is rejected", func(t *testing.T) {
		f := newResourceFixture(t)
		pool := f.schedulePool(t)
		_, _ = configureFileRoots(t, true)
		tpl := f.template(t)

		body := `{"name":"bad","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"file","watch_path":"inbox","file_events":["create"],"active":true}`

		w := postSchedule(t, f, pool, body)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "must be an absolute path")
	})

	t.Run("unknown event type is rejected", func(t *testing.T) {
		f := newResourceFixture(t)
		pool := f.schedulePool(t)
		_, watch := configureFileRoots(t, true)
		tpl := f.template(t)

		body := `{"name":"bad","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"file","watch_path":` + strconv.Quote(watch) +
			`,"file_events":["hacker"],"active":true}`

		w := postSchedule(t, f, pool, body)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "Unsupported file event type")
	})

	t.Run("empty event list is rejected", func(t *testing.T) {
		f := newResourceFixture(t)
		pool := f.schedulePool(t)
		_, watch := configureFileRoots(t, true)
		tpl := f.template(t)

		body := `{"name":"bad","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"file","watch_path":` + strconv.Quote(watch) +
			`,"file_events":[],"active":true}`

		w := postSchedule(t, f, pool, body)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "at least one event type")
	})

	t.Run("file triggers are disabled without configured roots", func(t *testing.T) {
		f := newResourceFixture(t)
		pool := f.schedulePool(t)
		_, watch := configureFileRoots(t, false)
		tpl := f.template(t)

		body := `{"name":"bad","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"file","watch_path":` + strconv.Quote(watch) +
			`,"file_events":["create"],"active":true}`

		w := postSchedule(t, f, pool, body)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "allowed")
	})

	t.Run("cron payloads still validate as before", func(t *testing.T) {
		f := newResourceFixture(t)
		pool := f.schedulePool(t)
		tpl := f.template(t)

		body := `{"name":"cron","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"","cron_format":"0 0 * * *","active":true}`
		w := postSchedule(t, f, pool, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		badCron := `{"name":"cron-bad","template_id":` + strconv.Itoa(tpl.ID) +
			`,"type":"cron","cron_format":"not a cron","active":true}`
		w2 := postSchedule(t, f, pool, badCron)
		assert.Equal(t, http.StatusBadRequest, w2.Code)
	})
}
