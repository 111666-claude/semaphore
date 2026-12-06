package server

import (
	"github.com/semaphoreui/semaphore/db"
	"github.com/semaphoreui/semaphore/pkg/ssh"
	"github.com/semaphoreui/semaphore/pkg/task_logger"
)

type AccessKeyInstallationService interface {
	Install(key db.AccessKey, usage db.AccessKeyRole, logger task_logger.Logger) (installation ssh.AccessKeyInstallation, err error)
	InstallMany(keys []db.AccessKey, usage db.AccessKeyRole, logger task_logger.Logger) (installation ssh.AccessKeyInstallation, err error)
}

func NewAccessKeyInstallationService(encryptionService AccessKeyEncryptionService) AccessKeyInstallationService {
	return &AccessKeyInstallationServiceImpl{
		encryptionService: encryptionService,
	}
}

type AccessKeyInstallationServiceImpl struct {
	encryptionService AccessKeyEncryptionService
}

func (s *AccessKeyInstallationServiceImpl) Install(key db.AccessKey, usage db.AccessKeyRole, logger task_logger.Logger) (installation ssh.AccessKeyInstallation, err error) {

	if key.Type == db.AccessKeyNone {
		return
	}

	err = s.encryptionService.DeserializeSecret(&key)

	if err != nil {
		return
	}

	installation, err = ssh.KeyInstaller{}.Install(key, usage, logger)

	return
}

// InstallMany decrypts every key of the list and installs them together, so
// the SSH agent of the task holds them all in the given order. A key that
// fails decryption fails the whole installation before any agent starts.
func (s *AccessKeyInstallationServiceImpl) InstallMany(keys []db.AccessKey, usage db.AccessKeyRole, logger task_logger.Logger) (installation ssh.AccessKeyInstallation, err error) {
	decrypted := make([]db.AccessKey, 0, len(keys))

	for _, key := range keys {
		if key.Type == db.AccessKeyNone {
			decrypted = append(decrypted, key)
			continue
		}

		if err = s.encryptionService.DeserializeSecret(&key); err != nil {
			return
		}

		decrypted = append(decrypted, key)
	}

	installation, err = ssh.KeyInstaller{}.InstallMany(decrypted, usage, logger)

	return
}
