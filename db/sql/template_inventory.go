package sql

import (
	"slices"

	sq "github.com/Masterminds/squirrel"
)

// tableExists reports whether a table is present in the connected database. It
// lets reads of the allowed-inventory junction tolerate a database that has not
// reached migration 2.22.0 yet — during an upgrade a template row can be read
// while the junction table is still missing, and migration tests seed templates
// on older schemas on purpose.
func (d *SqlDb) tableExists(name string) (bool, error) {
	switch d.GetDialect() {
	case "mysql":
		var count int
		err := d.selectOne(&count,
			"select count(*) from information_schema.tables where table_schema = database() and table_name = ?",
			name)
		return count > 0, err
	case "postgres":
		var count int
		err := d.selectOne(&count,
			"select count(*) from information_schema.tables where table_schema = 'public' and table_name = ?",
			name)
		return count > 0, err
	default:
		var count int
		err := d.selectOne(&count,
			"select count(*) from sqlite_master where type='table' and name=?",
			name)
		return count > 0, err
	}
}

// GetTemplateAllowedInventories returns the sorted inventory ids a template's
// tasks may run with. An empty (non-nil) slice means no restriction is
// configured, which callers treat as "every inventory allowed".
func (d *SqlDb) GetTemplateAllowedInventories(projectID int, templateID int) (inventoryIDs []int, err error) {
	inventoryIDs = make([]int, 0)

	// A database migrated before 2.22.0 has no junction table; every template of
	// such a database is unrestricted.
	if exists, existsErr := d.tableExists("project__template_inventory"); existsErr != nil {
		return nil, existsErr
	} else if !exists {
		return inventoryIDs, nil
	}

	var rows []struct {
		InventoryID int `db:"inventory_id"`
	}

	_, err = d.selectAll(
		&rows,
		"select inventory_id from project__template_inventory "+
			"where project_id=? and template_id=? order by inventory_id",
		projectID,
		templateID,
	)
	if err != nil {
		return
	}

	for _, r := range rows {
		inventoryIDs = append(inventoryIDs, r.InventoryID)
	}

	return
}

// UpdateTemplateAllowedInventories replaces the allowed inventory set of a
// template. A nil or empty list removes every row, clearing the restriction.
// The rows are rewritten in one transaction so a concurrent reader never sees
// a half-written set.
func (d *SqlDb) UpdateTemplateAllowedInventories(projectID int, templateID int, inventoryIDs []int) (err error) {
	// On a database that predates the junction table there is nothing to write
	// and no client could have supplied a set yet; skip instead of failing the
	// template write in the middle of an upgrade.
	exists, err := d.tableExists("project__template_inventory")
	if err != nil || !exists {
		return err
	}

	tx, err := d.Sql().Begin()
	if err != nil {
		return
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	_, err = d.execTx(tx,
		"delete from project__template_inventory where project_id=? and template_id=?",
		projectID,
		templateID,
	)
	if err != nil {
		return
	}

	for chunk := range slices.Chunk(inventoryIDs, 500) {
		insert := sq.Insert("project__template_inventory").
			Columns("project_id", "template_id", "inventory_id")
		for _, invID := range chunk {
			insert = insert.Values(projectID, templateID, invID)
		}

		var query string
		var args []any
		query, args, err = insert.ToSql()
		if err != nil {
			return
		}

		if _, err = d.execTx(tx, query, args...); err != nil {
			return
		}
	}

	return tx.Commit()
}
