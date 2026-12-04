package projects

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"github.com/semaphoreui/semaphore/api/helpers"
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/services/audit"
	"github.com/semaphoreui/semaphore/services/audit/audittest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errSentinel = errors.New("dial failed")

type syslogFixture struct {
	resourceFixture
	controller *SyslogTargetController
	tester     *recordingTester
}

type recordingTester struct {
	got   db.ProjectSyslogTarget
	err   error
	calls int
}

func (t *recordingTester) TestTarget(target db.ProjectSyslogTarget) error {
	t.calls++
	t.got = target
	return t.err
}

func newSyslogFixture(t *testing.T) syslogFixture {
	t.Helper()
	tester := &recordingTester{}
	return syslogFixture{
		resourceFixture: newResourceFixture(t),
		controller:      NewSyslogTargetController(tester),
		tester:          tester,
	}
}

func (f syslogFixture) requestWithTarget(method, body, targetID string) (*http.Request, *audittest.Recorder) {
	r, rec := f.request(method, body, nil, nil)
	if targetID != "" {
		r = mux.SetURLVars(r, map[string]string{"syslog_target_id": targetID})
		r = helpers.SetContextValue(r, "syslog_target", mustLoadTarget(f, targetID))
	}
	return r, rec
}

func mustLoadTarget(f syslogFixture, id string) db.ProjectSyslogTarget {
	targetID, err := strconv.Atoi(id)
	if err != nil {
		panic(err)
	}
	target, err := f.store.GetSyslogTarget(f.project.ID, targetID)
	if err != nil {
		panic(err)
	}
	return target
}

func (f syslogFixture) validTargetBody() string {
	return `{"project_id":` + strconv.Itoa(f.project.ID) +
		`,"name":"siem","network":"tls","address":"siem.example:6514","enabled":true}`
}

func TestSyslogTarget_CRUDAndAudit(t *testing.T) {
	f := newSyslogFixture(t)

	t.Run("create", func(t *testing.T) {
		r, rec := f.request(http.MethodPost, f.validTargetBody(), nil, nil)
		w := httptest.NewRecorder()
		f.controller.AddSyslogTarget(w, r)

		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		event := only(t, rec, audit.ResourceSyslogTargetCreate)
		assert.Equal(t, audit.TargetSyslogTarget, event.Event.Target.Type)
		assert.Equal(t, audit.SyslogTargetMetadata{Network: "tls", Enabled: true}, event.Event.Metadata)
	})

	var targetID string
	t.Run("list and get", func(t *testing.T) {
		r, _ := f.request(http.MethodGet, "", nil, nil)
		w := httptest.NewRecorder()
		f.controller.GetSyslogTargets(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "siem.example:6514")

		targets, err := f.store.GetSyslogTargets(f.project.ID, db.RetrieveQueryParams{})
		require.NoError(t, err)
		require.Len(t, targets, 1)
		targetID = strconv.Itoa(targets[0].ID)

		r2, _ := f.requestWithTarget(http.MethodGet, "", targetID)
		w2 := httptest.NewRecorder()
		f.controller.GetSyslogTargets(w2, r2)
		require.Equal(t, http.StatusOK, w2.Code)
		assert.Contains(t, w2.Body.String(), `"name":"siem"`)
	})

	t.Run("update", func(t *testing.T) {
		body := `{"id":` + targetID + `,"project_id":` + strconv.Itoa(f.project.ID) +
			`,"name":"siem2","network":"tcp","address":"new.example:514","enabled":false}`
		r, rec := f.requestWithTarget(http.MethodPut, body, targetID)
		w := httptest.NewRecorder()
		f.controller.UpdateSyslogTarget(w, r)

		require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
		event := only(t, rec, audit.ResourceSyslogTargetUpdate)
		assert.Equal(t, audit.SyslogTargetMetadata{Network: "tcp", Enabled: false}, event.Event.Metadata)
	})

	t.Run("delete", func(t *testing.T) {
		r, rec := f.requestWithTarget(http.MethodDelete, "", targetID)
		w := httptest.NewRecorder()
		f.controller.RemoveSyslogTarget(w, r)

		require.Equal(t, http.StatusNoContent, w.Code)
		only(t, rec, audit.ResourceSyslogTargetDelete)
		_, err := f.store.GetSyslogTarget(f.project.ID, mustAtoi(t, targetID))
		assert.Error(t, err)
	})
}

func TestSyslogTarget_RejectsBadInputAndProjectMismatch(t *testing.T) {
	f := newSyslogFixture(t)

	t.Run("invalid address", func(t *testing.T) {
		r, rec := f.request(http.MethodPost,
			`{"project_id":`+strconv.Itoa(f.project.ID)+`,"name":"siem","address":"no-port"}`, nil, nil)
		w := httptest.NewRecorder()
		f.controller.AddSyslogTarget(w, r)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Empty(t, rec.All())
	})

	t.Run("embedded credential rejected", func(t *testing.T) {
		r, _ := f.request(http.MethodPost,
			`{"project_id":`+strconv.Itoa(f.project.ID)+`,"name":"siem","address":"user:pw@host:514"}`, nil, nil)
		w := httptest.NewRecorder()
		f.controller.AddSyslogTarget(w, r)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "credential")
	})

	t.Run("project id mismatch", func(t *testing.T) {
		body := `{"name":"siem","address":"h:514","project_id":999999}`
		r, _ := f.request(http.MethodPost, body, nil, nil)
		w := httptest.NewRecorder()
		f.controller.AddSyslogTarget(w, r)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

func TestSyslogTarget_TestConnection(t *testing.T) {
	f := newSyslogFixture(t)

	t.Run("success dials the tester", func(t *testing.T) {
		r, _ := f.request(http.MethodPost, f.validTargetBody(), nil, nil)
		w := httptest.NewRecorder()
		f.controller.TestSyslogTarget(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, 1, f.tester.calls)
		assert.Equal(t, "siem.example:6514", f.tester.got.Address)
	})

	t.Run("dial failure becomes 502", func(t *testing.T) {
		f.tester.err = errSentinel
		r, _ := f.request(http.MethodPost, f.validTargetBody(), nil, nil)
		w := httptest.NewRecorder()
		f.controller.TestSyslogTarget(w, r)
		assert.Equal(t, http.StatusBadGateway, w.Code)
		assert.True(t, strings.Contains(w.Body.String(), "connection failed"))
	})

	t.Run("nil tester reports 503", func(t *testing.T) {
		controller := NewSyslogTargetController(nil)
		r, _ := f.request(http.MethodPost, f.validTargetBody(), nil, nil)
		w := httptest.NewRecorder()
		controller.TestSyslogTarget(w, r)
		assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	})
}
