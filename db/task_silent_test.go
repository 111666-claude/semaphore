package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTaskParamsCreateTask_CopiesSilentOption(t *testing.T) {
	t.Run("default is not silent", func(t *testing.T) {
		task := (TaskParams{ProjectID: 3}).CreateTask(11)

		assert.Equal(t, 11, task.TemplateID)
		assert.Equal(t, 3, task.ProjectID)
		assert.False(t, task.Silent)
	})

	t.Run("silent start option is copied onto the run", func(t *testing.T) {
		params := TaskParams{
			ProjectID: 3,
			Message:   "troubleshooting the cron",
			Silent:    true,
		}

		task := params.CreateTask(11)

		assert.True(t, task.Silent)
		assert.Equal(t, "troubleshooting the cron", task.Message)
	})

	t.Run("the copy is independent of the params row", func(t *testing.T) {
		params := TaskParams{ProjectID: 3, Silent: true}
		task := params.CreateTask(11)

		params.Silent = false
		assert.True(t, task.Silent, "the task keeps its own per-run snapshot")
	})
}
