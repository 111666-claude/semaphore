package db_lib

import (
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
)

func CreateApp(template db.Template, repository db.Repository, inventory db.Inventory, logger task_logger.Logger) LocalApp {
	switch template.App {
	case db.AppAnsible:
		var params db.AnsibleTemplateParams
		// A template that reached the database without a valid task_params
		// (backup restore, older clients) simply runs without an explicit config.
		_ = template.FillParams(&params)

		return &AnsibleApp{
			Template:   template,
			Repository: repository,
			Logger:     logger,
			Playbook: &AnsiblePlaybook{
				TemplateID:       template.ID,
				WorkingDirectory: template.WorkingDirectory,
				AnsibleConfig:    params.AnsibleConfig,
				Repository:       repository,
				Logger:           logger,
			},
		}
	case db.AppTerraform, db.AppTofu, db.AppTerragrunt:
		return &TerraformApp{
			Template:   template,
			Repository: repository,
			Logger:     logger,
			Name:       string(template.App),
			Inventory:  inventory,
		}
	case db.AppCodex, db.AppClaude:
		return newAgentApp(template, repository, inventory, logger)
	default:
		return &ShellApp{
			Template:   template,
			Repository: repository,
			Logger:     logger,
			App:        template.App,
		}
	}
}
