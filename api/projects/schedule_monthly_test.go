package projects

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/schedules"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const monthlyThursdayBody = `{
  "name": "first-thursday-maintenance",
  "type": "monthly_weekday",
  "timezone": "Europe/London",
  "weekday": 4,
  "month_week": 1,
  "local_hour": 9,
  "local_minute": 0,
  "active": true
}`

// TestAddSchedule_MonthlyWeekday creates a calendar schedule through the
// controller and asserts every calendar column is persisted and returned.
func TestAddSchedule_MonthlyWeekday(t *testing.T) {
	f := newResourceFixture(t)
	pool := f.schedulePool(t)
	template := f.template(t)

	body := `{"name":"first-thursday-maintenance","project_id":` + strconv.Itoa(f.project.ID) +
		`,"template_id":` + strconv.Itoa(template.ID) + `,` +
		`"type":"monthly_weekday","timezone":"Europe/London","weekday":4,"month_week":1,"local_hour":9,"local_minute":0,"active":true}`
	r, rec := f.request(http.MethodPost, body, map[string]any{"schedule_pool": pool}, nil)
	w := httptest.NewRecorder()

	scheduleController(allFeatures).AddSchedule(w, r)

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	var created db.Schedule
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	assert.NotZero(t, created.ID)
	assert.Equal(t, db.ScheduleTypeMonthlyWeekday, created.Type)
	assert.Equal(t, "Europe/London", created.Timezone)
	assert.Equal(t, 4, created.Weekday)
	assert.Equal(t, 1, created.MonthWeek)
	assert.Equal(t, 9, created.LocalHour)
	assert.Equal(t, 0, created.LocalMinute)
	assert.Empty(t, created.CronFormat, "a monthly rule does not carry a cron expression")
	assert.Nil(t, created.RunAt)

	stored, err := f.store.GetSchedule(f.project.ID, created.ID)
	require.NoError(t, err)
	assert.Equal(t, created.Timezone, stored.Timezone)
	assert.Equal(t, created.Weekday, stored.Weekday)
	assert.Equal(t, created.MonthWeek, stored.MonthWeek)
	assert.Equal(t, created.LocalHour, stored.LocalHour)
	assert.Equal(t, created.LocalMinute, stored.LocalMinute)

	// The create is audited as a schedule creation with the template target.
	event := only(t, rec, audit.ResourceScheduleCreate)
	assert.Equal(t, audit.ScheduleMetadata{TemplateID: template.ID}, event.Event.Metadata)
}

// TestAddSchedule_MonthlyWeekday_RejectsInvalidRule checks the API validation
// surface for bad timezone and out-of-range selectors.
func TestAddSchedule_MonthlyWeekday_RejectsInvalidRule(t *testing.T) {
	tests := []struct {
		name string
		rule string
	}{
		{"bad timezone", `"timezone":"Not/AZone","weekday":4,"month_week":1,"local_hour":9,"local_minute":0`},
		{"missing timezone", `"timezone":"","weekday":4,"month_week":1,"local_hour":9,"local_minute":0`},
		{"weekday out of range", `"timezone":"Europe/London","weekday":7,"month_week":1,"local_hour":9,"local_minute":0`},
		{"ordinal out of range", `"timezone":"Europe/London","weekday":4,"month_week":9,"local_hour":9,"local_minute":0`},
		{"hour out of range", `"timezone":"Europe/London","weekday":4,"month_week":1,"local_hour":24,"local_minute":0`},
		{"minute out of range", `"timezone":"Europe/London","weekday":4,"month_week":1,"local_hour":9,"local_minute":60`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newResourceFixture(t)
			pool := f.schedulePool(t)
			template := f.template(t)
			body := `{"name":"bad","project_id":` + strconv.Itoa(f.project.ID) +
				`,"template_id":` + strconv.Itoa(template.ID) + `,"type":"monthly_weekday",` + tt.rule + `}`
			r, _ := f.request(http.MethodPost, body, map[string]any{"schedule_pool": pool}, nil)
			w := httptest.NewRecorder()

			scheduleController(allFeatures).AddSchedule(w, r)

			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			schedules, err := f.store.GetProjectSchedules(f.project.ID, false, true)
			require.NoError(t, err)
			assert.Empty(t, schedules, "no schedule is persisted for an invalid rule")
		})
	}
}

// TestPreviewSchedule_MonthlyWeekday returns the backend-authoritative next
// runs; the first one must agree with the engine and land on a first Thursday
// 09:00 Europe/London.
func TestPreviewSchedule_MonthlyWeekday(t *testing.T) {
	f := newResourceFixture(t)

	r, _ := f.request(http.MethodPost, monthlyThursdayBody, nil, nil)
	w := httptest.NewRecorder()
	PreviewSchedule(w, r)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var preview SchedulePreviewResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &preview))
	assert.Equal(t, db.ScheduleTypeMonthlyWeekday, preview.Type)
	assert.Equal(t, "Europe/London", preview.Timezone)
	assert.Contains(t, preview.DSTPolicy, "gap")
	assert.Contains(t, preview.DSTPolicy, "overlap")

	require.Len(t, preview.NextRuns, 5)
	assert.True(t, preview.NextRun.Equal(preview.NextRuns[0]))
	for i := 1; i < len(preview.NextRuns); i++ {
		assert.True(t, preview.NextRuns[i].After(preview.NextRuns[i-1]))
	}

	// The handler computes from time.Now(); the engine over the same instant
	// must produce the same upcoming occurrence.
	rule := schedules.MonthlyWeekdayRule{
		Timezone: "Europe/London", Weekday: int(time.Thursday), MonthWeek: 1, Hour: 9, Minute: 0,
	}
	want := rule.Next(time.Now())
	require.False(t, want.IsZero())
	assert.True(t, preview.NextRun.Equal(want), "preview %v != engine next %v", preview.NextRun, want)

	loc, err := time.LoadLocation("Europe/London")
	require.NoError(t, err)
	local := preview.NextRun.In(loc)
	assert.Equal(t, time.Thursday, local.Weekday())
	assert.Equal(t, 9, local.Hour())
	assert.Equal(t, 0, local.Minute())
	firstDay := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
	expectedDay := 1 + (int(time.Thursday)-int(firstDay.Weekday())+7)%7
	assert.Equal(t, expectedDay, local.Day())
}

// TestPreviewSchedule_RejectsBadPayloads covers the preview endpoint's own
// validation and its type guard.
func TestPreviewSchedule_RejectsBadPayloads(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"bad rule", `{"type":"monthly_weekday","timezone":"Bad/Zone","weekday":4,"month_week":1,"local_hour":9,"local_minute":0}`},
		{"cron type not previewable", `{"type":"","cron_format":"0 9 * * 4"}`},
		{"run_at type not previewable", `{"type":"run_at","run_at":"2030-01-01T00:00:00Z"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newResourceFixture(t)
			r, _ := f.request(http.MethodPost, tt.body, nil, nil)
			w := httptest.NewRecorder()
			PreviewSchedule(w, r)
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		})
	}
}

// TestValidateScheduleCronFormat_MonthlyWeekday lets the existing validate
// endpoint check calendar rules too (the form's validate call stays cron-only
// for cron payloads).
func TestValidateScheduleCronFormat_MonthlyWeekday(t *testing.T) {
	t.Run("valid rule", func(t *testing.T) {
		f := newResourceFixture(t)
		r, _ := f.request(http.MethodPost, monthlyThursdayBody, nil, nil)
		w := httptest.NewRecorder()
		ValidateScheduleCronFormat(w, r)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	})
	t.Run("invalid rule", func(t *testing.T) {
		f := newResourceFixture(t)
		body := `{"type":"monthly_weekday","timezone":"Europe/London","weekday":9,"month_week":1,"local_hour":9,"local_minute":0}`
		r, _ := f.request(http.MethodPost, body, nil, nil)
		w := httptest.NewRecorder()
		ValidateScheduleCronFormat(w, r)
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	})
	t.Run("cron expression still validated", func(t *testing.T) {
		f := newResourceFixture(t)
		r, _ := f.request(http.MethodPost, `{"cron_format":"not a cron"}`, nil, nil)
		w := httptest.NewRecorder()
		ValidateScheduleCronFormat(w, r)
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	})
}

// TestUpdateSchedule_MonthlyWeekday switches an existing calendar rule to the
// last weekday and verifies the full update persists the new selectors and
// leaves no cron/run-at timing behind.
func TestUpdateSchedule_MonthlyWeekday(t *testing.T) {
	f := newResourceFixture(t)
	pool := f.schedulePool(t)
	template := f.template(t)

	old, err := f.store.CreateSchedule(db.Schedule{
		Name: "maintenance", ProjectID: f.project.ID, TemplateID: &template.ID, Active: true,
		Type: db.ScheduleTypeMonthlyWeekday, Timezone: "Europe/London",
		Weekday: 4, MonthWeek: 1, LocalHour: 9, LocalMinute: 0,
	})
	require.NoError(t, err)

	body := `{"id":` + strconv.Itoa(old.ID) + `,"name":"maintenance-last","project_id":` + strconv.Itoa(f.project.ID) +
		`,"template_id":` + strconv.Itoa(template.ID) + `,"active":true,` +
		`"type":"monthly_weekday","timezone":"Europe/London","weekday":4,"month_week":-1,"local_hour":18,"local_minute":30}`
	r, _ := f.request(http.MethodPut, body, map[string]any{"schedule": old, "schedule_pool": pool},
		map[string]string{"schedule_id": strconv.Itoa(old.ID)})
	w := httptest.NewRecorder()
	scheduleController(allFeatures).UpdateSchedule(w, r)

	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	updated, err := f.store.GetSchedule(f.project.ID, old.ID)
	require.NoError(t, err)
	assert.Equal(t, "maintenance-last", updated.Name)
	assert.Equal(t, db.MonthlyWeekLast, updated.MonthWeek)
	assert.Equal(t, 18, updated.LocalHour)
	assert.Equal(t, 30, updated.LocalMinute)
	assert.Equal(t, "Europe/London", updated.Timezone)
	assert.Empty(t, updated.CronFormat)
	assert.Nil(t, updated.RunAt)
}
