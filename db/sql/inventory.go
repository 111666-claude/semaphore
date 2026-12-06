package sql

import (
	"github.com/Masterminds/squirrel"
	"github.com/go-gorp/gorp/v3"
	"github.com/semaphoreui/semaphore/db"
)

func (d *SqlDb) GetInventory(projectID int, inventoryID int) (inventory db.Inventory, err error) {
	err = d.getObject(projectID, db.InventoryProps, inventoryID, &inventory)
	if err != nil {
		return
	}

	inventory.SSHKeyIDs, err = d.getEffectiveSSHKeyIDs(projectID, inventory)

	return
}

// getEffectiveSSHKeyIDs computes the ordered SSH key list of the inventory:
// the primary ssh_key_id first, then the additional keys in their stored
// order. The list is always non-nil so a read-modify-write round trip
// rewrites the same set.
func (d *SqlDb) getEffectiveSSHKeyIDs(projectID int, inventory db.Inventory) (ids []int, err error) {
	ids = make([]int, 0)

	if inventory.SSHKeyID != nil {
		ids = append(ids, *inventory.SSHKeyID)
	}

	var extra []int
	extra, err = d.GetInventorySSHKeyIDs(projectID, inventory.ID)
	if err != nil {
		return
	}

	return append(ids, extra...), nil
}

func (d *SqlDb) GetInventorySSHKeyIDs(projectID int, inventoryID int) (ids []int, err error) {
	ids = make([]int, 0)
	_, err = d.selectAll(&ids,
		"select sk.access_key_id from project__inventory_ssh_key sk "+
			"join project__inventory i on i.id = sk.inventory_id "+
			"where i.project_id=? and sk.inventory_id=? order by sk.sort_order",
		projectID, inventoryID)
	return
}

// splitSSHKeyIDs separates the authoritative ordered list of an inventory
// write: the first element is the primary key of the ssh_key_id column, the
// rest are the additional keys of project__inventory_ssh_key.
func splitSSHKeyIDs(ids []int) (primary *int, extra []int) {
	if len(ids) == 0 {
		return nil, nil
	}
	first := ids[0]
	return &first, ids[1:]
}

// setInventorySSHKeysTx replaces the additional SSH keys of the inventory.
// sort_order is the position in the list, so the offer order of the SSH agent
// of a task is exactly the order the user gave.
func setInventorySSHKeysTx(tx *gorp.Transaction, inventoryID int, keyIDs []int) (err error) {
	if _, err = tx.Exec("delete from project__inventory_ssh_key where inventory_id=?", inventoryID); err != nil {
		return
	}

	for pos, keyID := range keyIDs {
		if _, err = tx.Exec(
			"insert into project__inventory_ssh_key (inventory_id, access_key_id, sort_order) values (?, ?, ?)",
			inventoryID, keyID, pos); err != nil {
			return
		}
	}

	return
}

func (d *SqlDb) GetInventories(projectID int, params db.RetrieveQueryParams, types []db.InventoryType) ([]db.Inventory, error) {
	var inventories []db.Inventory
	err := d.getObjects(projectID, db.InventoryProps, params, func(builder squirrel.SelectBuilder) squirrel.SelectBuilder {
		if len(types) == 0 {
			return builder
		}

		return builder.Where(squirrel.Eq{"type": types})
	}, &inventories)
	return inventories, err
}

func (d *SqlDb) GetInventoryRefs(projectID int, inventoryID int) (db.ObjectReferrers, error) {
	return d.getObjectRefs(projectID, db.InventoryProps, inventoryID)
}

func (d *SqlDb) DeleteInventory(projectID int, inventoryID int) error {
	return d.deleteObject(projectID, db.InventoryProps, inventoryID)
}

// inventoryUpdateQuery and inventoryInsert are shared by the plain and
// the transactional (MCP) writes of an inventory row.
const inventoryUpdateQuery = "update project__inventory set " +
	"name=?, type=?, runner_tag=?, ssh_key_id=?, inventory=?, " +
	"become_key_id=?, template_id=?, repository_id=? " +
	"where id=? and project_id=?"

func inventoryUpdateArgs(inventory db.Inventory) []any {
	return []any{
		inventory.Name,
		inventory.Type,
		inventory.RunnerTag,
		inventory.SSHKeyID,
		inventory.Inventory,
		inventory.BecomeKeyID,
		inventory.TemplateID,
		inventory.RepositoryID,
		inventory.ID,
		inventory.ProjectID,
	}
}

func inventoryInsert(inventory db.Inventory) (string, []any, error) {
	return squirrel.Insert("project__inventory").
		SetMap(map[string]any{
			"project_id":     inventory.ProjectID,
			"name":           inventory.Name,
			"type":           inventory.Type,
			"ssh_key_id":     inventory.SSHKeyID,
			"inventory":      inventory.Inventory,
			"become_key_id":  inventory.BecomeKeyID,
			"template_id":    inventory.TemplateID,
			"repository_id":  inventory.RepositoryID,
			"runner_tag":     inventory.RunnerTag,
			"variables":      inventory.Variables,
			"variable_count": inventory.VariableCount,
		}).
		ToSql()
}

func (d *SqlDb) UpdateInventory(inventory db.Inventory) error {
	// A nil list is a caller that does not know about additional keys: the
	// column keeps its value and the stored set stays untouched.
	if inventory.SSHKeyIDs == nil {
		_, err := d.exec(inventoryUpdateQuery, inventoryUpdateArgs(inventory)...)
		return err
	}

	var extra []int
	inventory.SSHKeyID, extra = splitSSHKeyIDs(inventory.SSHKeyIDs)

	return d.runInTransaction(func(tx *gorp.Transaction) (err error) {
		if _, err = tx.Exec(d.PrepareQuery(inventoryUpdateQuery), inventoryUpdateArgs(inventory)...); err != nil {
			return
		}
		return setInventorySSHKeysTx(tx, inventory.ID, extra)
	})
}

func (d *SqlDb) SetInventoryVariables(projectID, inventoryID int, variables string) error {
	_, err := d.exec("update project__inventory set variables=?, variable_count=? where id=? and project_id=?",
		variables, db.CountInventoryVariables(variables), inventoryID, projectID)
	return err
}

func (d *SqlDb) CreateInventory(inventory db.Inventory) (newInventory db.Inventory, err error) {
	inventory.VariableCount = db.CountInventoryVariables(inventory.VariablesText())

	var extra []int
	if inventory.SSHKeyIDs != nil {
		inventory.SSHKeyID, extra = splitSSHKeyIDs(inventory.SSHKeyIDs)
	}

	query, args, err := inventoryInsert(inventory)
	if err != nil {
		return
	}

	if inventory.SSHKeyIDs == nil {
		var insertID int
		insertID, err = d.insert("id", query, args...)
		if err != nil {
			return
		}
		newInventory = inventory
		newInventory.ID = insertID
		return
	}

	err = d.runInTransaction(func(tx *gorp.Transaction) (txErr error) {
		var id int
		id, txErr = d.connection.InsertTx(tx, "id", query, args...)
		if txErr != nil {
			return
		}
		newInventory = inventory
		newInventory.ID = id
		return setInventorySSHKeysTx(tx, id, extra)
	})

	return
}
