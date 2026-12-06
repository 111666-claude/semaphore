package projects

import (
	"fmt"
	"net/http"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/semaphoreui/semaphore/api/helpers"
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pro_interfaces"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/schedules"
)

// workflowSchedulesProOnly is the 403 body when a schedule would start a workflow without
// the workflow_schedules_management feature; the web client shows it as is.
const workflowSchedulesProOnly = "Schedules that run a workflow are only available for PRO users."

// ScheduleController serves the handlers that create or change a schedule. They are the only
// ones that need the license: a schedule that starts a workflow is a Pro feature.
type ScheduleController struct {
	pro proFeatureGate
}

func NewScheduleController(subscription pro_interfaces.SubscriptionService) *ScheduleController {
	return &ScheduleController{pro: newProFeatureGate(subscription)}
}

// workflowTargetAllowed lets a template target through, and a workflow target only with the
// workflow_schedules_management feature. The one exception is an update that keeps the
// workflow the schedule already has: an expired license must not freeze the name or the
// timing of an existing schedule, it only stops new workflow targets. The answer is written
// on refusal (403 without the feature, 500 when the plan cannot be read); like the other
// plan refusals this records no audit deny event.
func (c *ScheduleController) workflowTargetAllowed(w http.ResponseWriter, r *http.Request, schedule db.Schedule, old *db.Schedule) bool {
	if !schedule.RunsWorkflow() {
		return true
	}
	if old != nil && old.RunsWorkflow() && *old.WorkflowID == *schedule.WorkflowID {
		return true
	}

	features, err := c.pro.features(helpers.UserFromContext(r))
	if err != nil {
		log.WithFields(log.Fields{
			"context":    "schedules",
			"project_id": schedule.ProjectID,
		}).WithError(err).Error("Failed to read the subscription plan")
		helpers.WriteErrorStatus(w, "Failed to read the subscription plan", http.StatusInternalServerError)
		return false
	}
	if !features.WorkflowSchedulesManagement {
		helpers.WriteErrorStatus(w, workflowSchedulesProOnly, http.StatusForbidden)
		return false
	}
	return true
}

// scheduleMetadata names what the schedule starts. A schedule has exactly one
// target (Schedule.Validate and the store enforce it), so one of the two ids
// is recorded, never both.
func scheduleMetadata(schedule db.Schedule) audit.ScheduleMetadata {
	var metadata audit.ScheduleMetadata
	if schedule.RunsWorkflow() {
		metadata.WorkflowID = *schedule.WorkflowID
	} else if schedule.TemplateID != nil {
		metadata.TemplateID = *schedule.TemplateID
	}
	return metadata
}

// SchedulesMiddleware ensures a template exists and loads it to the context
func SchedulesMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := helpers.GetFromContext(r, "project").(db.Project)
		scheduleID, ok := helpers.GetIntParamOrAbort("schedule_id", w, r)
		if !ok { // not specified schedule_id
			return
		}

		schedule, err := helpers.Store(r).GetSchedule(project.ID, scheduleID)

		if err != nil {
			helpers.WriteError(w, err)
			return
		}

		r = helpers.SetContextValue(r, "schedule", schedule)
		next.ServeHTTP(w, r)
	})
}

func refreshSchedulePool(r *http.Request) {
	pool := helpers.GetFromContext(r, "schedule_pool").(schedules.SchedulePool)
	pool.Refresh()
}

// GetSchedule returns single template by ID
func GetSchedule(w http.ResponseWriter, r *http.Request) {
	schedule := helpers.GetFromContext(r, "schedule").(db.Schedule)
	helpers.WriteJSON(w, http.StatusOK, schedule)
}

func GetProjectSchedules(w http.ResponseWriter, r *http.Request) {
	project := helpers.GetFromContext(r, "project").(db.Project)

	tplSchedules, err := helpers.Store(r).GetProjectSchedules(project.ID, false, false)
	if err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.WriteJSON(w, http.StatusOK, tplSchedules)
}
func GetTemplateSchedules(w http.ResponseWriter, r *http.Request) {
	project := helpers.GetFromContext(r, "project").(db.Project)
	templateID, ok := helpers.GetIntParamOrAbort("template_id", w, r)
	if !ok {
		return
	}

	tplSchedules, err := helpers.Store(r).GetTemplateSchedules(project.ID, templateID, true)
	if err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.WriteJSON(w, http.StatusOK, tplSchedules)
}

func validateCronFormat(cronFormat string, w http.ResponseWriter) bool {
	err := schedules.ValidateCronFormat(cronFormat)
	if err == nil {
		return true
	}
	helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
		"error": "Cron: " + err.Error(),
	})
	return false
}

func validateSchedulePayload(schedule *db.Schedule, w http.ResponseWriter) bool {
	if schedule.Type == "" {
		schedule.Type = db.ScheduleTypeCron
	}

	switch schedule.Type {
	case db.ScheduleTypeRunAt:
		if schedule.RunAt == nil {
			helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
				"error": "run_at must be provided for run_at schedules",
			})
			return false
		}

		if schedule.RunAt.Before(time.Now()) {
			helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
				"error": "run_at must be in the future",
			})
			return false
		}

		schedule.CronFormat = ""
		clearMonthlyWeekdayFields(schedule)
		return true
	case db.ScheduleTypeCron:
		schedule.RunAt = nil
		clearMonthlyWeekdayFields(schedule)
		return validateCronFormat(schedule.CronFormat, w)
	case db.ScheduleTypeMonthlyWeekday:
		rule := schedules.MonthlyWeekdayRuleFromSchedule(*schedule)
		if err := rule.Validate(); err != nil {
			helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
				"error": "monthly weekday schedule: " + err.Error(),
			})
			return false
		}

		// A monthly weekday rule carries no cron expression and no absolute
		// run-at instant; drop any stale values from a full-form update that
		// switched the type.
		schedule.CronFormat = ""
		schedule.RunAt = nil
		return true
	default:
		helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": "invalid schedule type",
		})
		return false
	}
}

// clearMonthlyWeekdayFields resets the calendar-rule columns so a schedule of
// another type can never persist a half-filled monthly rule.
func clearMonthlyWeekdayFields(schedule *db.Schedule) {
	schedule.Timezone = ""
	schedule.Weekday = 0
	schedule.MonthWeek = 0
	schedule.LocalHour = 0
	schedule.LocalMinute = 0
}

// SchedulePreviewResponse is the backend-authoritative next-run preview for a
// monthly_weekday rule (and, when a cron_format is supplied, the cron
// expression is validated but the client keeps its own preview for cron).
type SchedulePreviewResponse struct {
	Type      string      `json:"type"`
	Timezone  string      `json:"timezone"`
	DSTPolicy string      `json:"dst_policy"`
	NextRun   time.Time   `json:"next_run"`
	NextRuns  []time.Time `json:"next_runs"`
}

// PreviewSchedule returns the next execution instants for the schedule timing
// in the request body. It is used by the schedule form to show a
// DST-correct preview of a monthly weekday rule before saving.
func PreviewSchedule(w http.ResponseWriter, r *http.Request) {
	var schedule db.Schedule
	if !helpers.Bind(w, r, &schedule) {
		return
	}

	if schedule.Type != db.ScheduleTypeMonthlyWeekday {
		helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": "preview is only supported for monthly_weekday schedules",
		})
		return
	}

	rule := schedules.MonthlyWeekdayRuleFromSchedule(schedule)
	runs, err := schedules.PreviewMonthlyWeekday(rule, time.Now(), 5)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": "monthly weekday schedule: " + err.Error(),
		})
		return
	}
	if len(runs) == 0 {
		helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": "no future execution time could be computed for the rule",
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, SchedulePreviewResponse{
		Type:      db.ScheduleTypeMonthlyWeekday,
		Timezone:  rule.Timezone,
		DSTPolicy: schedules.DSTPolicyDescription,
		NextRun:   runs[0],
		NextRuns:  runs,
	})
}

func ValidateScheduleCronFormat(w http.ResponseWriter, r *http.Request) {
	var schedule db.Schedule
	if !helpers.Bind(w, r, &schedule) {
		return
	}

	if schedule.Type == db.ScheduleTypeMonthlyWeekday {
		rule := schedules.MonthlyWeekdayRuleFromSchedule(schedule)
		if err := rule.Validate(); err != nil {
			helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
				"error": "monthly weekday schedule: " + err.Error(),
			})
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	_ = validateCronFormat(schedule.CronFormat, w)
}

// AddSchedule adds a schedule to the database
func (c *ScheduleController) AddSchedule(w http.ResponseWriter, r *http.Request) {
	project := helpers.GetFromContext(r, "project").(db.Project)

	var schedule db.Schedule
	if !helpers.Bind(w, r, &schedule) {
		return
	}

	if !validateSchedulePayload(&schedule, w) {
		return
	}

	schedule.ProjectID = project.ID

	if err := schedule.Validate(); err != nil {
		helpers.WriteError(w, err)
		return
	}

	if !c.workflowTargetAllowed(w, r, schedule, nil) {
		return
	}

	schedule, err := helpers.Store(r).CreateSchedule(schedule)
	if err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.EventLog(r, helpers.EventLogCreate, helpers.EventLogItem{
		UserID:      helpers.UserFromContext(r).ID,
		ProjectID:   project.ID,
		ObjectType:  db.EventSchedule,
		ObjectID:    schedule.ID,
		Description: fmt.Sprintf("Schedule ID %d created", schedule.ID),
	})

	helpers.Audit(r).Record(r.Context(), audit.Event{
		Kind:      audit.ResourceScheduleCreate,
		Target:    audit.ResourceTarget(audit.TargetSchedule, schedule.ID, schedule.Name),
		ProjectID: project.ID,
		Metadata:  scheduleMetadata(schedule),
	})

	refreshSchedulePool(r)

	helpers.WriteJSON(w, http.StatusCreated, schedule)
}

// UpdateSchedule writes a schedule to an existing key in the database
func (c *ScheduleController) UpdateSchedule(w http.ResponseWriter, r *http.Request) {
	oldSchedule := helpers.GetFromContext(r, "schedule").(db.Schedule)

	var schedule db.Schedule
	if !helpers.Bind(w, r, &schedule) {
		return
	}

	// project ID and schedule ID in the body and the path must be the same

	if schedule.ID != oldSchedule.ID {
		helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": "schedule id in URL and in body must be the same",
		})
		return
	}

	if schedule.ProjectID != oldSchedule.ProjectID {
		helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": "You can not move schedule to other project",
		})
		return
	}

	if !validateSchedulePayload(&schedule, w) {
		return
	}

	if err := schedule.Validate(); err != nil {
		helpers.WriteError(w, err)
		return
	}

	if !c.workflowTargetAllowed(w, r, schedule, &oldSchedule) {
		return
	}

	err := helpers.Store(r).UpdateSchedule(schedule)
	if err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.EventLog(r, helpers.EventLogUpdate, helpers.EventLogItem{
		UserID:      helpers.UserFromContext(r).ID,
		ProjectID:   oldSchedule.ProjectID,
		ObjectType:  db.EventSchedule,
		ObjectID:    oldSchedule.ID,
		Description: fmt.Sprintf("Schedule ID %d updated", schedule.ID),
	})

	helpers.Audit(r).Record(r.Context(), audit.Event{
		Kind:      audit.ResourceScheduleUpdate,
		Target:    audit.ResourceTarget(audit.TargetSchedule, oldSchedule.ID, schedule.Name),
		ProjectID: oldSchedule.ProjectID,
		Metadata:  scheduleMetadata(schedule),
	})

	// A full update can switch the schedule on or off too.
	if oldSchedule.Active != schedule.Active {
		kind := audit.ResourceScheduleDeactivate
		if schedule.Active {
			kind = audit.ResourceScheduleActivate
		}
		helpers.Audit(r).Record(r.Context(), audit.Event{
			Kind:      kind,
			Target:    audit.ResourceTarget(audit.TargetSchedule, oldSchedule.ID, schedule.Name),
			ProjectID: oldSchedule.ProjectID,
			Metadata:  scheduleMetadata(schedule),
		})
	}

	refreshSchedulePool(r)

	w.WriteHeader(http.StatusNoContent)
}

func SetScheduleActive(w http.ResponseWriter, r *http.Request) {
	oldSchedule := helpers.GetFromContext(r, "schedule").(db.Schedule)

	var schedule struct {
		Active bool `json:"active"`
	}

	if !helpers.Bind(w, r, &schedule) {
		return
	}

	err := helpers.Store(r).SetScheduleActive(oldSchedule.ProjectID, oldSchedule.ID, schedule.Active)
	if err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.EventLog(r, helpers.EventLogUpdate, helpers.EventLogItem{
		UserID:      helpers.UserFromContext(r).ID,
		ProjectID:   oldSchedule.ProjectID,
		ObjectType:  db.EventSchedule,
		ObjectID:    oldSchedule.ID,
		Description: fmt.Sprintf("Schedule ID %d updated", oldSchedule.ID),
	})

	if oldSchedule.Active != schedule.Active {
		kind := audit.ResourceScheduleDeactivate
		if schedule.Active {
			kind = audit.ResourceScheduleActivate
		}
		helpers.Audit(r).Record(r.Context(), audit.Event{
			Kind:      kind,
			Target:    audit.ResourceTarget(audit.TargetSchedule, oldSchedule.ID, oldSchedule.Name),
			ProjectID: oldSchedule.ProjectID,
			Metadata:  scheduleMetadata(oldSchedule),
		})
	}

	refreshSchedulePool(r)

	w.WriteHeader(http.StatusNoContent)
}

// RemoveSchedule deletes a schedule from the database
func RemoveSchedule(w http.ResponseWriter, r *http.Request) {
	schedule := helpers.GetFromContext(r, "schedule").(db.Schedule)

	err := helpers.Store(r).DeleteSchedule(schedule.ProjectID, schedule.ID)
	if err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.EventLog(r, helpers.EventLogDelete, helpers.EventLogItem{
		UserID:      helpers.UserFromContext(r).ID,
		ProjectID:   schedule.ProjectID,
		ObjectType:  db.EventSchedule,
		ObjectID:    schedule.ID,
		Description: fmt.Sprintf("Schedule ID %d deleted", schedule.ID),
	})

	helpers.Audit(r).Record(r.Context(), audit.Event{
		Kind:      audit.ResourceScheduleDelete,
		Target:    audit.ResourceTarget(audit.TargetSchedule, schedule.ID, schedule.Name),
		ProjectID: schedule.ProjectID,
	})

	refreshSchedulePool(r)

	w.WriteHeader(http.StatusNoContent)
}
