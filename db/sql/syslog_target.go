package sql

import "github.com/semaphoreui/semaphore/db"

func (d *SqlDb) GetSyslogTarget(projectID int, targetID int) (target db.ProjectSyslogTarget, err error) {
	err = d.getObject(projectID, db.SyslogTargetProps, targetID, &target)
	return
}

func (d *SqlDb) GetSyslogTargets(projectID int, params db.RetrieveQueryParams) (targets []db.ProjectSyslogTarget, err error) {
	err = d.getObjects(projectID, db.SyslogTargetProps, params, nil, &targets)
	return
}

// GetEnabledSyslogTargets loads only the enabled targets of one project. The
// forwarding service polls this on a fixed interval, so the query stays a
// single indexed lookup.
func (d *SqlDb) GetEnabledSyslogTargets(projectID int) (targets []db.ProjectSyslogTarget, err error) {
	query := d.PrepareQuery(
		"select * from `project__syslog_target` where project_id=? and enabled=1 order by id")

	_, err = d.selectAll(&targets, query, projectID)
	return
}

// GetAllEnabledSyslogTargets loads every enabled target across all projects.
func (d *SqlDb) GetAllEnabledSyslogTargets() (targets []db.ProjectSyslogTarget, err error) {
	query := d.PrepareQuery(
		"select * from `project__syslog_target` where enabled=1 order by project_id, id")

	_, err = d.selectAll(&targets, query)
	return
}

func (d *SqlDb) CreateSyslogTarget(target db.ProjectSyslogTarget) (newTarget db.ProjectSyslogTarget, err error) {
	insertID, err := d.insert(
		"id",
		`insert into project__syslog_target
			(project_id, name, enabled, network, address, tag, ca_file, server_name,
			 max_line_bytes, max_queue_events, timeout, retry_attempts)
		 values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		target.ProjectID,
		target.Name,
		target.Enabled,
		target.Network,
		target.Address,
		nullableString(target.Tag),
		nullableString(target.CAFile),
		nullableString(target.ServerName),
		target.MaxLineBytes,
		target.MaxQueueEvents,
		target.Timeout,
		target.RetryAttempts)

	if err != nil {
		return
	}

	newTarget = target
	newTarget.ID = insertID
	return
}

func (d *SqlDb) UpdateSyslogTarget(target db.ProjectSyslogTarget) error {
	_, err := d.exec(
		`update project__syslog_target set
			name=?, enabled=?, network=?, address=?, tag=?, ca_file=?, server_name=?,
			max_line_bytes=?, max_queue_events=?, timeout=?, retry_attempts=?
		 where id=? and project_id=?`,
		target.Name,
		target.Enabled,
		target.Network,
		target.Address,
		nullableString(target.Tag),
		nullableString(target.CAFile),
		nullableString(target.ServerName),
		target.MaxLineBytes,
		target.MaxQueueEvents,
		target.Timeout,
		target.RetryAttempts,
		target.ID,
		target.ProjectID)

	return err
}

func (d *SqlDb) DeleteSyslogTarget(projectID int, targetID int) error {
	return d.deleteObject(projectID, db.SyslogTargetProps, targetID)
}

// nullableString stores an unset optional string as NULL, matching the
// columns that accept an absent value.
func nullableString(v *string) any {
	if v == nil || *v == "" {
		return nil
	}
	return *v
}
