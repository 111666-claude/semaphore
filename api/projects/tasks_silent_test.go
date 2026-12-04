package projects

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/semaphoreui/semaphore/api/helpers"
	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewTaskMiddleware_BindsSilentOption guards the API contract of the
// per-run silent-alerts option: the JSON field lands on db.Task and survives
// sanitizeClientTask (unlike workflow/runner fields). The flag is per request,
// so an omitted field stays false — the next run's default is unchanged.
func TestNewTaskMiddleware_BindsSilentOption(t *testing.T) {
	f := newTaskControlFixture(t)
	controller := NewTaskController(f.store, nil)
	templateID := strconv.Itoa(f.template.ID)

	tests := []struct {
		name string
		body string
		want bool
	}{
		{"silent true", `{"template_id":` + templateID + `,"silent":true}`, true},
		{"silent false", `{"template_id":` + templateID + `,"silent":false}`, false},
		{"omitted defaults false", `{"template_id":` + templateID + `}`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/project/1/tasks", strings.NewReader(tt.body))
			r = helpers.SetContextValue(r, "store", f.store)
			r = helpers.SetContextValue(r, "project", f.project)

			var seen db.Task
			w := httptest.NewRecorder()
			controller.NewTaskMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = helpers.GetFromContext(r, "task").(db.Task)
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(w, r)

			require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
			assert.Equal(t, f.template.ID, seen.TemplateID)
			assert.Equal(t, tt.want, seen.Silent)
		})
	}
}
