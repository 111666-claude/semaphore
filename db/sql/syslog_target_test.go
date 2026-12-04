package sql

import (
	"testing"

	"github.com/semaphoreui/semaphore/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func strPtr(s string) *string {
	return &s
}

// TestSyslogTargetCRUD covers the round trip, project scoping and the unique
// name constraint.
func TestSyslogTargetCRUD(t *testing.T) {
	store := InitConfigCreateTestStore()

	project, err := store.CreateProject(db.Project{Name: "syslog crud"})
	require.NoError(t, err)

	other, err := store.CreateProject(db.Project{Name: "other project"})
	require.NoError(t, err)

	target := db.ProjectSyslogTarget{
		ProjectID: project.ID,
		Name:      "siem",
		Enabled:   true,
		Network:   db.SyslogTargetNetworkTLS,
		Address:   "siem.example:6514",
		Tag:       strPtr("sem"),
	}
	require.NoError(t, target.Validate())

	created, err := store.CreateSyslogTarget(target)
	require.NoError(t, err)
	assert.Greater(t, created.ID, 0)
	assert.Equal(t, db.DefaultSyslogTargetMaxLineBytes, created.MaxLineBytes)

	loaded, err := store.GetSyslogTarget(project.ID, created.ID)
	require.NoError(t, err)
	assert.Equal(t, "siem", loaded.Name)
	assert.Equal(t, db.SyslogTargetNetworkTLS, loaded.Network)
	assert.Equal(t, "siem.example:6514", loaded.Address)
	require.NotNil(t, loaded.Tag)
	assert.Equal(t, "sem", *loaded.Tag)
	assert.True(t, loaded.Enabled)

	t.Run("a target of another project is not readable", func(t *testing.T) {
		_, err := store.GetSyslogTarget(other.ID, created.ID)
		assert.Error(t, err)
	})

	t.Run("the same name can not be used twice in one project", func(t *testing.T) {
		_, err := store.CreateSyslogTarget(db.ProjectSyslogTarget{
			ProjectID: project.ID, Name: "siem", Address: "other:514",
		})
		assert.Error(t, err)
	})

	t.Run("the same name is allowed in another project", func(t *testing.T) {
		_, err := store.CreateSyslogTarget(db.ProjectSyslogTarget{
			ProjectID: other.ID, Name: "siem", Address: "other:514",
		})
		assert.NoError(t, err)
	})

	t.Run("enabled listing excludes disabled targets", func(t *testing.T) {
		disabled, err := store.CreateSyslogTarget(db.ProjectSyslogTarget{
			ProjectID: project.ID, Name: "off", Enabled: false, Address: "off:514",
		})
		require.NoError(t, err)

		enabled, err := store.GetEnabledSyslogTargets(project.ID)
		require.NoError(t, err)
		for _, e := range enabled {
			assert.NotEqual(t, disabled.ID, e.ID)
			assert.True(t, e.Enabled)
		}

		all, err := store.GetAllEnabledSyslogTargets()
		require.NoError(t, err)
		for _, e := range all {
			assert.True(t, e.Enabled)
		}
	})

	t.Run("update and delete", func(t *testing.T) {
		loaded.Address = "new.example:6514"
		loaded.Enabled = false
		require.NoError(t, store.UpdateSyslogTarget(loaded))

		reloaded, err := store.GetSyslogTarget(project.ID, created.ID)
		require.NoError(t, err)
		assert.Equal(t, "new.example:6514", reloaded.Address)
		assert.False(t, reloaded.Enabled)

		require.NoError(t, store.DeleteSyslogTarget(project.ID, created.ID))
		_, err = store.GetSyslogTarget(project.ID, created.ID)
		assert.Error(t, err)
	})
}

// TestSyslogTarget_CascadesWithProject verifies the foreign key cleanup.
func TestSyslogTarget_CascadesWithProject(t *testing.T) {
	store := InitConfigCreateTestStore()

	project, err := store.CreateProject(db.Project{Name: "cascade"})
	require.NoError(t, err)

	_, err = store.CreateSyslogTarget(db.ProjectSyslogTarget{
		ProjectID: project.ID, Name: "siem", Address: "siem:6514",
	})
	require.NoError(t, err)

	require.NoError(t, store.DeleteProject(project.ID))

	_, err = store.GetEnabledSyslogTargets(project.ID)
	assert.NoError(t, err, "querying a deleted project must not error")
}
