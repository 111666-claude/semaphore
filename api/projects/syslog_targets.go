package projects

import (
	"net/http"

	"github.com/semaphoreui/semaphore/api/helpers"
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/services/audit"
)

// SyslogTargetTester validates that a receiver is reachable. It is the small
// seam the forwarding service implements; the controller stays free of a
// dependency on services/syslogforward. A nil tester means the test endpoint
// reports 503 rather than guessing.
type SyslogTargetTester interface {
	TestTarget(target db.ProjectSyslogTarget) error
}

// SyslogTargetController serves the per-project syslog destinations.
type SyslogTargetController struct {
	tester SyslogTargetTester
}

func NewSyslogTargetController(tester SyslogTargetTester) *SyslogTargetController {
	return &SyslogTargetController{tester: tester}
}

// SyslogTargetMiddleware ensures a target exists and loads it to the context.
func (c *SyslogTargetController) SyslogTargetMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := helpers.GetFromContext(r, "project").(db.Project)
		targetID, ok := helpers.GetIntParamOrAbort("syslog_target_id", w, r)
		if !ok {
			return
		}

		target, err := helpers.Store(r).GetSyslogTarget(project.ID, targetID)
		if err != nil {
			helpers.WriteError(w, err)
			return
		}

		r = helpers.SetContextValue(r, "syslog_target", target)
		next.ServeHTTP(w, r)
	})
}

// GetSyslogTargets returns one target, or every target of the project.
func (c *SyslogTargetController) GetSyslogTargets(w http.ResponseWriter, r *http.Request) {
	if loaded := helpers.GetFromContext(r, "syslog_target"); loaded != nil {
		helpers.WriteJSON(w, http.StatusOK, loaded.(db.ProjectSyslogTarget))
		return
	}

	project := helpers.GetFromContext(r, "project").(db.Project)
	targets, err := helpers.Store(r).GetSyslogTargets(
		project.ID, helpers.QueryParamsForProps(r.URL, db.SyslogTargetProps))
	if err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.WriteJSON(w, http.StatusOK, targets)
}

// AddSyslogTarget creates a target.
func (c *SyslogTargetController) AddSyslogTarget(w http.ResponseWriter, r *http.Request) {
	project := helpers.GetFromContext(r, "project").(db.Project)

	var target db.ProjectSyslogTarget
	if !helpers.Bind(w, r, &target) {
		return
	}

	if target.ProjectID != project.ID {
		helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": "Project ID in body and URL must be the same",
		})
		return
	}

	if err := target.Validate(); err != nil {
		helpers.WriteError(w, err)
		return
	}

	created, err := helpers.Store(r).CreateSyslogTarget(target)
	if err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.Audit(r).Record(r.Context(), audit.Event{
		Kind:      audit.ResourceSyslogTargetCreate,
		Target:    audit.ResourceTarget(audit.TargetSyslogTarget, created.ID, created.Name),
		ProjectID: created.ProjectID,
		Metadata:  audit.SyslogTargetMetadata{Network: created.Network, Enabled: created.Enabled},
	})

	helpers.WriteJSON(w, http.StatusCreated, created)
}

// UpdateSyslogTarget writes a target.
func (c *SyslogTargetController) UpdateSyslogTarget(w http.ResponseWriter, r *http.Request) {
	oldTarget := helpers.GetFromContext(r, "syslog_target").(db.ProjectSyslogTarget)

	var target db.ProjectSyslogTarget
	if !helpers.Bind(w, r, &target) {
		return
	}

	if target.ID != oldTarget.ID || target.ProjectID != oldTarget.ProjectID {
		helpers.WriteJSON(w, http.StatusBadRequest, map[string]string{
			"error": "Syslog target ID and project in body and URL must be the same",
		})
		return
	}

	if err := target.Validate(); err != nil {
		helpers.WriteError(w, err)
		return
	}

	if err := helpers.Store(r).UpdateSyslogTarget(target); err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.Audit(r).Record(r.Context(), audit.Event{
		Kind:      audit.ResourceSyslogTargetUpdate,
		Target:    audit.ResourceTarget(audit.TargetSyslogTarget, target.ID, target.Name),
		ProjectID: target.ProjectID,
		Metadata:  audit.SyslogTargetMetadata{Network: target.Network, Enabled: target.Enabled},
	})

	w.WriteHeader(http.StatusNoContent)
}

// RemoveSyslogTarget deletes a target.
func (c *SyslogTargetController) RemoveSyslogTarget(w http.ResponseWriter, r *http.Request) {
	target := helpers.GetFromContext(r, "syslog_target").(db.ProjectSyslogTarget)

	if err := helpers.Store(r).DeleteSyslogTarget(target.ProjectID, target.ID); err != nil {
		helpers.WriteError(w, err)
		return
	}

	helpers.Audit(r).Record(r.Context(), audit.Event{
		Kind:      audit.ResourceSyslogTargetDelete,
		Target:    audit.ResourceTarget(audit.TargetSyslogTarget, target.ID, target.Name),
		ProjectID: target.ProjectID,
	})

	w.WriteHeader(http.StatusNoContent)
}

// TestSyslogTarget dials the receiver once so a misconfiguration is visible
// before the first task runs. It never sends task data.
func (c *SyslogTargetController) TestSyslogTarget(w http.ResponseWriter, r *http.Request) {
	if c.tester == nil {
		helpers.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "syslog forwarding is not available on this node",
		})
		return
	}

	var target db.ProjectSyslogTarget
	if loaded := helpers.GetFromContext(r, "syslog_target"); loaded != nil {
		target = loaded.(db.ProjectSyslogTarget)
	} else if !helpers.Bind(w, r, &target) {
		return
	}

	if err := target.Validate(); err != nil {
		helpers.WriteError(w, err)
		return
	}

	if err := c.tester.TestTarget(target); err != nil {
		helpers.WriteJSON(w, http.StatusBadGateway, map[string]string{
			"error": "connection failed: " + err.Error(),
		})
		return
	}

	helpers.WriteJSON(w, http.StatusOK, map[string]string{"status": "reachable"})
}
