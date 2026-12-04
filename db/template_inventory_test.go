package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeAllowedInventoryIDs(t *testing.T) {
	tests := []struct {
		name string
		ids  []int
		want []int
	}{
		{"nil stays nil", nil, nil},
		{"empty list clears to nil", []int{}, nil},
		{"duplicates are removed", []int{3, 3, 1}, []int{1, 3}},
		{"sorted for a stable representation", []int{9, 2, 5}, []int{2, 5, 9}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeAllowedInventoryIDs(tt.ids))
		})
	}
}

func TestTemplate_IsInventoryAllowed(t *testing.T) {
	restricted := &Template{AllowedInventoryIDs: []int{1, 2}}
	legacy := &Template{}

	t.Run("legacy template without a set allows everything", func(t *testing.T) {
		id := 99
		assert.True(t, legacy.IsInventoryAllowed(&id))
		assert.True(t, legacy.IsInventoryAllowed(nil), "a task without override always passes")
	})

	t.Run("restricted template", func(t *testing.T) {
		allowed := 2
		denied := 3
		assert.True(t, restricted.IsInventoryAllowed(&allowed))
		assert.False(t, restricted.IsInventoryAllowed(&denied))
		assert.True(t, restricted.IsInventoryAllowed(nil), "no override means the template default")
	})
}

// A minimal store is enough for the domain validation: only GetInventories is
// called.
type allowedInventoryStoreStub struct {
	Store
	inventories []Inventory
}

func (s *allowedInventoryStoreStub) GetInventories(projectID int, _ RetrieveQueryParams, _ []InventoryType) ([]Inventory, error) {
	return s.inventories, nil
}

func TestValidateAllowedInventories(t *testing.T) {
	store := &allowedInventoryStoreStub{
		inventories: []Inventory{
			{ID: 1, ProjectID: 7},
			{ID: 2, ProjectID: 7},
			{ID: 3, ProjectID: 7},
		},
	}

	t.Run("nil list means no restriction and always passes", func(t *testing.T) {
		assert.NoError(t, ValidateAllowedInventories(store, Template{ProjectID: 7, AllowedInventoryIDs: nil}))
	})

	t.Run("project inventories are accepted", func(t *testing.T) {
		defaultID := 1
		tmpl := Template{ProjectID: 7, InventoryID: &defaultID, AllowedInventoryIDs: []int{1, 2}}
		assert.NoError(t, ValidateAllowedInventories(store, tmpl))
	})

	t.Run("an id from outside the project is rejected", func(t *testing.T) {
		tmpl := Template{ProjectID: 7, AllowedInventoryIDs: []int{1, 404}}
		err := ValidateAllowedInventories(store, tmpl)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not exist in this project")
	})

	t.Run("the default inventory must stay in the set", func(t *testing.T) {
		defaultID := 3
		tmpl := Template{ProjectID: 7, InventoryID: &defaultID, AllowedInventoryIDs: []int{1, 2}}
		err := ValidateAllowedInventories(store, tmpl)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "default inventory must be in the allowed inventory set")
	})

	t.Run("a default inventory missing from the project does not produce a false rejection", func(t *testing.T) {
		// A template row can transiently point at an inventory id the project no
		// longer has; the set validation concerns only ids the project knows.
		missingDefault := 55
		tmpl := Template{ProjectID: 7, InventoryID: &missingDefault, AllowedInventoryIDs: []int{1, 2}}
		assert.NoError(t, ValidateAllowedInventories(store, tmpl))
	})
}
