package db

import (
	"slices"
	"strconv"

	"github.com/semaphoreui/semaphore/pkg/common_errors"
)

// NormalizeAllowedInventoryIDs returns the allowed-inventory list in the shape
// that is persisted: duplicates removed, sorted for a stable representation, and
// an empty list normalised to nil. A nil list is the "restriction not
// configured" state: every inventory of the project stays selectable, which is
// the behaviour of templates created before this feature existed.
func NormalizeAllowedInventoryIDs(ids []int) []int {
	if len(ids) == 0 {
		return nil
	}

	seen := make(map[int]struct{}, len(ids))
	unique := make([]int, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}

	slices.Sort(unique)
	return unique
}

// ValidateAllowedInventories checks an allowed-inventory set before it is
// stored on a template. Every id must reference an inventory of the template's
// own project: the project scoping is what makes a copied id harmless across
// projects and keeps the junction's foreign keys valid. The template's default
// inventory must stay in the set, otherwise the template could no longer run
// itself. The check runs in the store, so every write path — the web API, a
// backup restore and any future caller — goes through it.
//
// A nil or empty list means the restriction is not configured and is accepted:
// old templates keep all inventories selectable.
func ValidateAllowedInventories(store Store, tmpl Template) error {
	allowed := NormalizeAllowedInventoryIDs(tmpl.AllowedInventoryIDs)
	if len(allowed) == 0 {
		return nil
	}

	projectInventories, err := store.GetInventories(tmpl.ProjectID, RetrieveQueryParams{}, nil)
	if err != nil {
		return err
	}

	projectIDs := make(map[int]struct{}, len(projectInventories))
	for _, inv := range projectInventories {
		projectIDs[inv.ID] = struct{}{}
	}

	for _, id := range allowed {
		if _, ok := projectIDs[id]; !ok {
			return common_errors.NewValidationError(
				"allowed inventory " + strconv.Itoa(id) + " does not exist in this project")
		}
	}

	if tmpl.InventoryID != nil {
		if _, ok := projectIDs[*tmpl.InventoryID]; ok && !slices.Contains(allowed, *tmpl.InventoryID) {
			return common_errors.NewValidationError(
				"the template's default inventory must be in the allowed inventory set")
		}
	}

	return nil
}

// IsInventoryAllowed reports whether a task of the template may run with the
// given inventory. A template without a configured set (nil) allows every
// inventory, preserving the behaviour of templates created before the feature.
// A task that does not override the inventory passes a nil id and is always
// allowed: it runs with the template's default inventory, which the set must
// contain when a set exists.
func (tpl *Template) IsInventoryAllowed(inventoryID *int) bool {
	if inventoryID == nil {
		return true
	}

	if len(tpl.AllowedInventoryIDs) == 0 {
		return true
	}

	return slices.Contains(tpl.AllowedInventoryIDs, *inventoryID)
}
