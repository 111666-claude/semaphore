package db

import (
	"path"
	"strings"

	"github.com/semaphoreui/semaphore/pkg/common_errors"
)

const (
	repoPathNotRelativeMsg = "must be a relative path inside the repository"
	repoPathOutsideRepoMsg = "must not point outside the repository"
)

// ValidateRepositoryRelativePath checks that a repository-relative path can not
// escape the repository it is interpreted against. It runs before the checkout
// exists, so it is purely lexical and never touches the filesystem: a runner on
// another operating system must apply the same verdict, and a later check
// against the real checkout (including symbolic links) is the second line of
// defence.
//
// Rejected: absolute paths (POSIX and Windows drive paths), backslash paths
// that are absolute or escape under Windows semantics, and any ".." component
// that reaches outside the root after cleaning. A path like "a/../b" is fine:
// it stays inside the root.
func ValidateRepositoryRelativePath(repoPath string, objectName string) error {
	if strings.TrimSpace(repoPath) == "" {
		return common_errors.NewValidationError(objectName + " " + repoPathNotRelativeMsg)
	}

	// POSIX semantics first.
	cleaned := path.Clean(repoPath)
	if path.IsAbs(cleaned) {
		return common_errors.NewValidationError(objectName + " " + repoPathNotRelativeMsg)
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return common_errors.NewValidationError(objectName + " " + repoPathOutsideRepoMsg)
	}

	// Windows semantics: backslashes are separators there and a drive letter or
	// a leading separator makes the path absolute. A colon is rejected outright,
	// the way filepath.IsLocal on Windows does.
	windowsPath := path.Clean(strings.ReplaceAll(repoPath, "\\", "/"))
	if path.IsAbs(windowsPath) || strings.Contains(windowsPath, ":") {
		return common_errors.NewValidationError(objectName + " " + repoPathNotRelativeMsg)
	}
	if windowsPath == ".." || strings.HasPrefix(windowsPath, "../") {
		return common_errors.NewValidationError(objectName + " " + repoPathOutsideRepoMsg)
	}

	return nil
}
